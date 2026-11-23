//go:build devtool

package main

// The run: state the plan, prepare, then one unit at a time under a deadline the
// orchestrator enforces, then the three figures.

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"context"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func execute(o options, stdout, stderr *os.File) int {
	if !superviseAvailable() {
		fmt.Fprintln(stderr, "shoka-test: refusing: this orchestrator's guarantees are Linux's")
		return 3
	}
	root, err := repoRoot()
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
		return 3
	}
	sc, ok := scopeByName(o.scope)
	if !ok {
		fmt.Fprintf(stderr, "shoka-test: refusing: no scope named %q. What is missing is a scope name; "+
			"`shoka-test scopes` lists them.\n", o.scope)
		return 3
	}
	if sc.Ack != "" {
		given := (sc.Ack == "i-understand-this-reaches-a-backend" && o.ackBackend) ||
			(sc.Ack == "i-understand-this-runs-docker" && o.ackDocker) ||
			(sc.Ack == "i-understand-this-fetches" && o.ackFetch) ||
			(sc.Ack == "i-understand-this-runs-the-agent-trial" && o.ackAgent)
		if !given {
			fmt.Fprintf(stderr, "shoka-test: refusing scope %q: it is asked for by name and by -%s, and that flag "+
				"was not given. What is missing is the acknowledgement.\n", sc.Name, sc.Ack)
			return 3
		}
	}
	if o.diag != "" && sc.Name != "diag" {
		fmt.Fprintf(stderr, "shoka-test: refusing: -diag names the diag scope's diagnostics and this is scope %q. "+
			"What is missing is -scope diag.\n", sc.Name)
		return 3
	}
	if sc.Name == "diag" && o.count != 1 {
		fmt.Fprintf(stderr, "shoka-test: refusing: -count %d on the diag scope. A diagnostic is a measurement taken once "+
			"and its repeats are its own setting; repeating the process would ask the endpoint again for the same record.\n", o.count)
		return 3
	}
	e, err := newEnv(root)
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
		return 3
	}
	e.Race = o.race
	if o.race {
		e.Notes = append(e.Notes, "-race: every go test unit in this scope carries it, and the record says so")
	}
	units, err := sc.Build(e, o)
	if err == nil && scopeIsHermetic(sc.Name) {
		units = markHermetic(units)
	}
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing scope %q: %v\n", sc.Name, err)
		return 3
	}
	if len(units) == 0 {
		fmt.Fprintf(stderr, "shoka-test: refusing scope %q: it resolved to no unit. A scope that ran nothing is a "+
			"refusal, not a pass.\n", sc.Name)
		return 3
	}
	if o.only != "" {
		var kept []Unit
		for _, u := range units {
			if strings.Contains(u.Name, o.only) {
				kept = append(kept, u)
			}
		}
		if len(kept) == 0 {
			fmt.Fprintf(stderr, "shoka-test: refusing: -only %q left nothing of scope %q's %d units. "+
				"A run that ran nothing is a refusal, not a pass.\n", o.only, sc.Name, len(units))
			return 3
		}
		fmt.Fprintf(stderr, "shoka-test: -only %q keeps %d of scope %q's %d units, and the record says so\n",
			o.only, len(kept), sc.Name, len(units))
		units = kept
	}
	if o.run != "" {
		if sc.Name != "hermetic" {
			fmt.Fprintf(stderr, "shoka-test: refusing: -run narrows the hermetic scope only (this is %q). A test that reaches a "+
				"backend is a ladder row and is selected by name in -scope live\n", sc.Name)
			return 3
		}
		if o.only == "" {
			fmt.Fprintf(stderr, "shoka-test: refusing: -run needs -only, so the packages that hold the named tests are named too; "+
				"over 75 units a pattern would run nothing in most of them\n")
			return 3
		}
		var rnotes []string
		if units, rnotes, err = narrowByRun(units, o.run); err != nil {
			fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
			return 3
		}
		e.Notes = append(e.Notes, rnotes...)
	}
	if o.count < 1 {
		fmt.Fprintf(stderr, "shoka-test: refusing: -count %d. A run that runs a claim less than once is a "+
			"refusal, not a pass.\n", o.count)
		return 3
	}
	if o.repeatFailed != "" {
		prev, rerr := loadRecord(o.repeatFailed)
		if rerr != nil {
			fmt.Fprintf(stderr, "shoka-test: refusing: -repeat-failed %s: %v\n", o.repeatFailed, rerr)
			return 3
		}
		kept, notes, nerr := narrowToFailed(units, prev)
		if nerr != nil {
			fmt.Fprintf(stderr, "shoka-test: refusing: -repeat-failed %s: %v\n", o.repeatFailed, nerr)
			return 3
		}
		fmt.Fprintf(stderr, "shoka-test: -repeat-failed %s keeps %d of scope %q's %d units\n",
			o.repeatFailed, len(kept), sc.Name, len(units))
		e.Notes = append(e.Notes, notes...)
		units = kept
	}
	if units, err = assignRepetition(e, units, o); err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
		return 3
	}
	base, err := loadBaseline(o.baseline)
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing: -baseline %s: %v\n", o.baseline, err)
		return 3
	}
	for i := range units {
		units[i].Deadline, units[i].DeadlineFrom = deadlineFor(units[i], base, o)
	}

	spanDir := o.spanDir
	if spanDir == "" {
		spanDir, err = os.MkdirTemp("", "shoka-test-spans-")
		if err != nil {
			fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
			return 3
		}
	} else if err := os.MkdirAll(spanDir, 0o755); err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
		return 3
	}

	bound, err := resolveBound(o, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: refusing: %v\n", err)
		return 3
	}
	statePlan(stderr, sc, units, o, bound, spanDir, e.Notes)
	if o.dryRun {
		return 0
	}

	rec := Record{
		Scope:     sc.Name,
		Only:      o.only,
		Race:      o.race,
		Count:     o.count,
		Commit:    gitDescribe(root),
		StartedAt: time.Now().UTC().Format(time.RFC3339Nano),
		Bound:     bound,
		Notes:     e.Notes,
		Machine:   fmt.Sprintf("linux/%s cpus=%d go=%s", runtime.GOARCH, runtime.NumCPU(), runtime.Version()),
	}
	runStart := time.Now()

	// PREPARE. `-exec=/bin/true` compiles and links every test binary and runs none of
	// them, so the compile is timed on its own and the units that follow are warm. This is
	// the one figure in the overhead that can be separated without asking the tests for it.
	rec.CompileNS = prepare(units, spanDir, stderr, o, bound).Nanoseconds()

	totalDeadline := runStart.Add(o.totalDeadline)
	for i, u := range units {
		if time.Now().After(totalDeadline) {
			for _, rest := range units[i:] {
				rec.Units = append(rec.Units, UnitRecord{
					Name: rest.Name, Short: rest.Short(), Outcome: "not-run",
					Detail:     "the run's own total deadline of " + o.totalDeadline.String() + " was reached first",
					DeadlineNS: rest.Deadline.Nanoseconds(), DeadlineFrom: rest.DeadlineFrom,
				})
			}
			rec.TotalDeadlineReached = true
			break
		}
		ur := runUnit(u, spanDir, o, bound, stderr)
		if o.run != "" && ur.Outcome == "pass" && len(ur.Tests) == 0 {
			ur.Outcome = "empty"
			ur.Detail = fmt.Sprintf("-run %q selected no test in this package. A run that ran nothing is not a pass", o.run)
		}
		rec.Units = append(rec.Units, ur)
		fmt.Fprintf(stderr, "  %-9s %-52s wall %8s  real %8s  %s\n",
			ur.Outcome, u.Short(), dur(ur.WallNS), dur(ur.RealNS), ur.Detail)
		if m := memorySummary(ur.Attempts); m != "" {
			fmt.Fprintf(stderr, "            memory: %s\n", m)
		}
	}
	rec.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	rec.TotalNS = time.Since(runStart).Nanoseconds()
	rec.summarise()

	writeRecord(rec, o.out, stdout, stderr)
	rec.report(stderr)
	return rec.exitCode()
}

// The orchestrator's OWN launches, and their bounds.
//
// This program's first guarantee is that it cannot be hung, and every guarantee it gives a
// unit it has to hold itself. Before these, `git rev-parse`, `go list`, `go env` and the
// systemd-run probe were run with a bare exec.Command: a git that waits on a lock or a
// credential prompt, or a `go list` that waits on the module cache lock, would have hung the
// orchestrator BEFORE the plan was stated — with no unit started, no deadline armed and
// nothing to report.
//
// DERIVED where a measurement of the same shape exists, DECLARED where it does not, and each
// constant says which.
const (
	// gitProbeDeadline: `git grep` over this repository's whole tracked and untracked
	// source set measured 0.07 s three times on 2026-09-11, and rev-parse is far less than
	// that. Four times it is 0.28 s, below the thirty-second floor deadlineFor puts under
	// every derived deadline, so the floor is what this takes.
	gitProbeDeadline = 30 * time.Second
	// listDeadline: `go list ./...` over a module is a load and not a build. Thirty seconds
	// for the same reason, with the same floor.
	listDeadline = 30 * time.Second
	// probeDeadline: the cgroup probe runs /bin/true inside a transient scope. It answers in
	// milliseconds or it does not answer; thirty seconds is the floor again, and a probe that
	// reaches it is answered "no cgroup here", which is a bound and not an error.
	probeDeadline = 30 * time.Second
	// compileDeadline: the prepare step compiles and links every test binary in the scope.
	// It measured 3.928 s for this repository's seventy-five hermetic packages on 2026-09-11
	// with a warm build cache. The cold case is what a bound is for, and the ratio measured
	// on a single command that same day was 16.38 s cold against 1.37 s warm — a factor of
	// twelve, which puts the cold prepare near 47 s. Four times that is 3.1 minutes, and the
	// constant is the next whole minute above it.
	compileDeadline = 5 * time.Minute
)

func repoRoot() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), gitProbeDeadline)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("this orchestrator derives its scopes from the repository and `git rev-parse` refused; " +
			"what is missing is a git working tree")
	}
	return strings.TrimSpace(string(out)), nil
}

func gitDescribe(root string) string {
	ctx, cancel := context.WithTimeout(context.Background(), gitProbeDeadline)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--short", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// --- the plan ----------------------------------------------------------------

// statePlan is §2.1: it states what is about to run BEFORE running it. An empty plan is
// visible, every unit's deadline is here rather than buried in a helper, and the bound the
// units will run under is named with the mechanism that gives it.
func statePlan(w io.Writer, sc Scope, units []Unit, o options, b Bound, spanDir string, notes []string) {
	fmt.Fprintf(w, "shoka-test: scope %q — %s\n", sc.Name, sc.Doc)
	if sc.Ack != "" {
		fmt.Fprintf(w, "  acknowledged: -%s\n", sc.Ack)
	}
	fmt.Fprintf(w, "  %d units, one per package; each in its own process group under this orchestrator\n", len(units))
	fmt.Fprintf(w, "  bound per unit: %s\n", b.Describe())
	fmt.Fprintf(w, "  total deadline: %s (reaching it is a reported outcome; the units not reached are recorded as not-run)\n", o.totalDeadline)
	fmt.Fprintf(w, "  spans: %s (SHOKA_SPAN_FILE per unit; the sink that survives a killed unit)\n", spanDir)
	for _, n := range notes {
		fmt.Fprintf(w, "  note: %s\n", n)
	}
	fmt.Fprintln(w, "  plan:")
	legend := map[string]string{}
	for _, u := range units {
		fmt.Fprintf(w, "    %-52s deadline %-7s (%s)\n      %s\n", u.Short(), u.Deadline, u.DeadlineFrom, elide(u.Argv, legend))
		if u.Repeat > 1 {
			switch u.RepeatKind {
			case "core":
				fmt.Fprintf(w, "      repeat: %d x the CORE, in one process, %d declared test(s): %s\n",
					u.Repeat, len(u.CoreTests), strings.Join(u.CoreTests, ", "))
			default:
				fmt.Fprintf(w, "      repeat: %d x the PROCESS; nothing here declared a repeatable core\n", u.Repeat)
			}
		}
	}
	if len(legend) > 0 {
		var keys []string
		for k := range legend {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintln(w, "  patterns, written out so nothing in the plan is hidden:")
		for _, k := range keys {
			fmt.Fprintf(w, "    %s = %s\n", k, legend[k])
		}
	}
	fmt.Fprintln(w)
}

// elide keeps the plan readable without hiding anything: a -run or -skip pattern longer than
// a line is replaced by a name, and every name is written out below the plan.
//
// One argument is longer than a legend entry can usefully hold — the format gate's file list,
// which on a working tree that has touched five hundred files is five hundred paths. That one
// is elided to its count and the legend says where the whole of it is: in the argv field of
// this run's machine-readable record, which is written every time. Elided is not hidden.
func elide(argv []string, legend map[string]string) string {
	out := make([]string, 0, len(argv))
	for i, a := range argv {
		if len(a) > 72 && i > 0 && (argv[i-1] == "-run" || argv[i-1] == "-skip") {
			n := fmt.Sprintf("<%s:%d names>", strings.TrimPrefix(argv[i-1], "-"), strings.Count(a, "|")+1)
			legend[n] = a
			out = append(out, n)
			continue
		}
		if len(a) > 2000 {
			n := fmt.Sprintf("<%d arguments, %d bytes>", len(strings.Fields(a)), len(a))
			legend[n] = "written out in full in this run's record, under this unit's \"argv\"; " +
				"it begins: " + strings.Join(strings.Fields(a)[:3], " ") + " …"
			out = append(out, n)
			continue
		}
		out = append(out, a)
	}
	return strings.Join(out, " ")
}

// --- deadlines ---------------------------------------------------------------

// deadlineFor says where a unit's number came from, every time.
//
// Where a previous record exists the deadline is DERIVED from it: the unit's own wall clock
// there times -deadline-factor. The argument for four is that a unit taking four times what
// it took last time is not slow, it is stuck, and the orchestrator's job at that point is to
// kill it and go on rather than to be right about how slow slow is.
//
// Where no previous record exists there is nothing to derive from, so the deadline is
// DECLARED: -unit-deadline, defaulting to ten minutes. That default is not a measurement and
// is not presented as one. It is the point past which a hermetic package is not slow but
// stuck, and it is in the plan where a caller can disagree with it before the run.
func deadlineFor(u Unit, base map[string]int64, o options) (time.Duration, string) {
	d, from := oneRunDeadline(u, base, o)
	switch {
	case u.Repeat <= 1:
		return d, from
	case u.RepeatKind == "core":
		// The deadline is PER UNIT here, because a core-repeated unit is one process — and
		// the process now does Repeat times the work the figure was derived from. Leaving
		// the deadline where it was would be killing a unit FOR SUCCEEDING, so it is scaled
		// by the repetition. That is still a derivation: the factor is the caller's own
		// -count, and the plan prints both halves.
		return d * time.Duration(u.Repeat), fmt.Sprintf("%s, x %d: this process runs the declared core that many times", from, u.Repeat)
	default:
		// PER ITERATION, and deliberately. A process-repeated unit is Repeat separate
		// processes, each its own process group under its own supervisor, and each does
		// exactly the work the deadline was derived from. Multiplying it by thirty would
		// make the bound thirty times looser than the measurement it came from and would
		// take thirty times as long to catch a hang; the run's own -total-deadline is what
		// bounds the whole thing.
		return d, from + fmt.Sprintf(" (PER ITERATION: %d iterations, each its own process under this)", u.Repeat)
	}
}

func oneRunDeadline(u Unit, base map[string]int64, o options) (time.Duration, string) {
	if ns, ok := base[u.Name]; ok && ns > 0 {
		d := time.Duration(float64(ns) * o.factor)
		if d < 30*time.Second {
			d = 30 * time.Second
		}
		return d, fmt.Sprintf("derived: %s in the baseline x %g", dur(ns), o.factor)
	}
	return o.unitDeadline, "declared: -unit-deadline, no baseline for this unit"
}

func loadBaseline(path string) (map[string]int64, error) {
	if path == "" {
		return nil, nil
	}
	r, err := loadRecord(path)
	if err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, u := range r.Units {
		out[u.Name] = u.WallNS
	}
	return out, nil
}

// loadRecord reads a previous run's machine-readable record. Two things read one: -baseline,
// which derives a deadline from what a unit took, and -repeat-failed, which takes the units
// and the tests to repeat from what did not pass. Both are the record feeding the next run
// rather than a person retyping what they saw.
func loadRecord(path string) (*Record, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var r Record
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if len(r.Units) == 0 {
		return nil, fmt.Errorf("that record holds no unit")
	}
	return &r, nil
}

// --- the bound ---------------------------------------------------------------

// Bound is what a launched unit may hold, and by what mechanism. It is recorded, because
// "the machine cannot be eaten" is a claim about a mechanism and not an intention.
type Bound struct {
	Cgroup    bool   `json:"cgroup"`
	MemoryMax string `json:"memory_max,omitempty"`
	TasksMax  string `json:"tasks_max,omitempty"`
	CPUSecs   uint64 `json:"rlimit_cpu_seconds"`
	NoFile    uint64 `json:"rlimit_nofile"`
	FileSize  uint64 `json:"rlimit_fsize"`
	Why       string `json:"why,omitempty"`
	// Derived says where MemoryMax came from when it was not given: the machine's own
	// figures, read at the start of this run.
	Derived string `json:"derived,omitempty"`
}

func (b Bound) Describe() string {
	s := fmt.Sprintf("RLIMIT_CPU %ds/process (SIGKILL at the limit), RLIMIT_NOFILE %d, RLIMIT_FSIZE %dGiB, RLIMIT_CORE 0",
		b.CPUSecs, b.NoFile, b.FileSize>>30)
	if b.Cgroup {
		s += fmt.Sprintf("; cgroup MemoryMax=%s MemorySwapMax=0 TasksMax=%s (the process is killed and its unit fails; the machine does not stall)", b.MemoryMax, b.TasksMax)
		if b.Derived != "" {
			s += "; MemoryMax " + b.Derived
		}
		return s + "; units run one scope at a time, so the total held is this one bound and not a sum"
	}
	return s + "; NO MEMORY BOUND: " + b.Why
}

// resolveBound decides what a launched unit may hold, and REFUSES when the bound cannot be
// applied: this orchestrator exists so that a launched test cannot eat the machine, and a
// run that quietly carries no bound is the one that did. The only way to run without one is
// to say so, with -cgroup=off and the acknowledgement that names what it is.
func resolveBound(o options, w io.Writer) (Bound, error) {
	cpuFactor := o.cpuFactor
	if cpuFactor == 0 {
		cpuFactor = float64(runtime.NumCPU())
	}
	b := Bound{
		CPUSecs:  uint64(o.unitDeadline.Seconds() * cpuFactor),
		NoFile:   o.noFile,
		FileSize: o.fileSize,
	}
	switch o.cgroup {
	case "off":
		if !o.ackUnbounded {
			return b, fmt.Errorf("-cgroup=off runs with no memory bound at all, and needs -i-understand-this-is-unbounded")
		}
		b.Why = "-cgroup=off with -i-understand-this-is-unbounded"
		return b, nil
	case "on", "auto":
	default:
		return b, fmt.Errorf("-cgroup must be auto, on or off")
	}
	if err := probeCgroup(); err != nil {
		return b, fmt.Errorf("no memory bound can be applied here (%v); not running unbounded", err)
	}
	mem := o.memMax
	if mem == "" {
		bytes, why, err := deriveMemMax(readMeminfo())
		if err != nil {
			return b, err
		}
		mem, b.Derived = strconv.FormatUint(bytes, 10), why
	}
	b.Cgroup, b.MemoryMax, b.TasksMax = true, mem, o.tasksMax
	return b, nil
}

// deriveMemMax is the default memory bound, and it is derived from the machine and not
// chosen: the kernel's own estimate of what can be allocated without swapping
// (MemAvailable, which already excludes what every other process holds right now) LESS a
// quarter of the machine's memory kept back for what else runs on it and grows after this
// reading — a model server loading, another session, the page cache's own floor. An
// operator can give -mem-max to raise or lower it; nothing can forget it.
//
// The quarter is a declared headroom, not a measurement: nothing in the tree says how much
// the rest of a machine will want, and it is argued only as the share at which a unit
// holding all of its bound still leaves three quarters of the machine to everything else
// that was already there plus what has been set aside. A reading that leaves nothing is a
// refusal.
func deriveMemMax(m meminfo) (uint64, string, error) {
	if m.totalKiB == 0 || m.availKiB == 0 {
		return 0, "", fmt.Errorf("the machine's memory could not be read from /proc/meminfo; pass -mem-max")
	}
	reserve := m.totalKiB / 4
	if m.availKiB <= reserve {
		return 0, "", fmt.Errorf("MemAvailable %d MiB is not above the %d MiB held back for what else runs; "+
			"nothing is left to bound a unit to. Free memory or pass -mem-max", m.availKiB>>10, reserve>>10)
	}
	bytes := (m.availKiB - reserve) << 10
	return bytes, fmt.Sprintf("= MemAvailable %d MiB - %d MiB (a quarter of MemTotal %d MiB held back), read at start", m.availKiB>>10, reserve>>10, m.totalKiB>>10), nil
}

type meminfo struct{ totalKiB, availKiB uint64 }

func readMeminfo() meminfo {
	b, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return meminfo{}
	}
	return parseMeminfo(string(b))
}

func parseMeminfo(s string) meminfo {
	var m meminfo
	for _, l := range strings.Split(s, "\n") {
		f := strings.Fields(l)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseUint(f[1], 10, 64)
		switch f[0] {
		case "MemTotal:":
			m.totalKiB = v
		case "MemAvailable:":
			m.availKiB = v
		}
	}
	return m
}

// probeCgroup is a variable only so the refusal below can be tested without breaking
// systemd; nothing else replaces it.
var probeCgroup = probeCgroupNow

// probeCgroupNow asks whether a transient scope can be created for this user. It creates one
// around /bin/true and lets it go; nothing of the deployment is touched, no unit of anyone
// else's is read, and a failure is an answer rather than an error.
func probeCgroupNow() error {
	ctx, cancel := context.WithTimeout(context.Background(), probeDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, "systemd-run", "--user", "--scope", "-q", "--collect",
		"-p", "MemoryMax=64M", "-p", "TasksMax=16", "--", "/bin/true")
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// --- prepare -----------------------------------------------------------------

func prepare(units []Unit, spanDir string, w io.Writer, o options, b Bound) time.Duration {
	byDir := map[string][]string{}
	cmds := 0
	for _, u := range units {
		// A command unit has no package to compile, and asking `go test` to build one from
		// its argv would compile whatever the last word happened to be.
		if u.IsCommand() {
			cmds++
			continue
		}
		byDir[u.Dir] = append(byDir[u.Dir], u.Package)
	}
	if len(byDir) == 0 {
		fmt.Fprintf(w, "  prepare: nothing to compile — all %d units are commands\n\n", cmds)
		return 0
	}
	var dirs []string
	for d := range byDir {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	start := time.Now()
	for _, d := range dirs {
		args := []string{"test", "-count=1", "-exec=/bin/true"}
		if filepath.Base(d) != "pkg" {
			args = append(args, "-tags", devtoolTag) // the compile timed is the compile the unit uses
		}
		if o.race {
			// The compile that is timed has to be the compile the units will use, or the
			// figure below belongs to a different binary than the one that runs.
			args = append(args, "-race")
		}
		args = append(args, byDir[d]...)
		ctx, cancel := context.WithTimeout(context.Background(), compileDeadline)
		// The compile is a launch like any other. Linking a race binary of a large package is
		// the heaviest thing this run does before a test starts, so it is held to the same
		// scope bound; outside it, the bound was a promise about the tests only.
		argv := append([]string{"go"}, args...)
		if b.Cgroup {
			argv = append([]string{"systemd-run", "--user", "--scope", "-q", "--collect",
				"-p", "MemoryMax=" + b.MemoryMax, "-p", "MemorySwapMax=0", "-p", "TasksMax=" + b.TasksMax, "--"}, argv...)
		}
		cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
		cmd.Dir = d
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			fmt.Fprintf(w, "shoka-test: prepare (compile) in %s reported:\n%s\n", d, out)
		}
	}
	d := time.Since(start)
	fmt.Fprintf(w, "  prepare: %s to compile and link every test binary (nothing ran: -exec=/bin/true)\n\n", dur(d.Nanoseconds()))
	return d
}

// --- one unit ----------------------------------------------------------------

// runUnit runs one unit and returns its record.
//
// A unit repeated as a PROCESS runs its argv Repeat times, and this is where that happens:
// each iteration is a separate process, in its own process group, under its own supervisor,
// under its own deadline, with its own span file. A unit repeated as a CORE runs once with
// SHOKA_SPAN_REPEAT set and the repetition happens inside the test binary.
//
// AN ITERATION THAT FAILS DOES NOT STOP THE OTHERS. That is not leniency: the fact being
// collected is how many of how many, and a loop that stopped at the first red could report
// "failed" and never "failed 1 of 30" — which is the difference between a flake and a break
// and is the whole reason this exists.
func runUnit(u Unit, spanDir string, o options, b Bound, w io.Writer) UnitRecord {
	ur := UnitRecord{
		Name: u.Name, Short: u.Short(), Argv: u.Argv,
		DeadlineNS: u.Deadline.Nanoseconds(), DeadlineFrom: u.DeadlineFrom,
		Repeat: u.Repeat, RepeatKind: u.RepeatKind, CoreTests: u.CoreTests,
	}
	iters := u.Iterations()
	start := time.Now()
	for i := 1; i <= iters; i++ {
		at := runAttempt(u, i, iters, spanDir, o, b, w, &ur)
		ur.Attempts = append(ur.Attempts, at)
		if at.Outcome != "pass" {
			ur.Failed++
		}
		if i == 1 || worseThan(at.ExitCode, ur.ExitCode) {
			ur.ExitCode = at.ExitCode
		}
	}
	ur.Iterations = iters
	ur.WallNS = time.Since(start).Nanoseconds()
	ur.tally()
	ur.classify()
	return ur
}

// worseThan ranks two exit codes for the unit's own outcome. A unit repeated thirty times is
// as bad as its worst iteration, and the ORDER matters: an unreaped process group outranks a
// red test, because a child this orchestrator cannot account for is a defect in the
// orchestrator and a red test is a result.
func worseThan(a, b int) bool {
	rank := func(c int) int {
		switch c {
		case 0:
			return 0
		case exitUnreaped:
			return 3
		case exitDeadline, exitGuard, exitLaunch:
			return 2
		default:
			return 1
		}
	}
	return rank(a) > rank(b)
}

func runAttempt(u Unit, iter, iters int, spanDir string, o options, b Bound, w io.Writer, ur *UnitRecord) Attempt {
	at := Attempt{Iter: iter}
	self, err := os.Executable()
	if err != nil {
		at.Outcome, at.Detail = "error", "this orchestrator cannot find its own binary: "+err.Error()
		return at
	}
	safe := strings.NewReplacer("/", "_", ":", "_", ".", "_").Replace(u.Name)
	if iters > 1 {
		safe = fmt.Sprintf("%s.iter%d", safe, iter)
	}
	spanFile := filepath.Join(spanDir, safe+".spans")
	pgidFile := filepath.Join(spanDir, safe+".pgid")
	memFile := filepath.Join(spanDir, safe+".mem")

	sup := []string{"supervise",
		"--deadline", u.Deadline.String(),
		"--grace", o.grace.String(),
		"--pgid-file", pgidFile,
		"--mem-file", memFile,
		"--rlimit-cpu", strconv.FormatUint(b.CPUSecs, 10),
		"--rlimit-nofile", strconv.FormatUint(b.NoFile, 10),
		"--rlimit-fsize", strconv.FormatUint(b.FileSize, 10),
		"--"}
	sup = append(sup, u.Argv...)
	// `go test -timeout` is REQUESTED of the child, so the child prints its own goroutine
	// dump before it dies; the deadline that is ENFORCED is the supervisor's, and then this
	// orchestrator's outside it. The three are deliberately layered, longest outermost.
	sup = insertTimeout(sup, u.Deadline)

	var argv []string
	if b.Cgroup {
		// MemorySwapMax=0 is not decoration. With swap available, MemoryMax alone is not a
		// bound: the kernel reclaims to swap instead of killing, and a unit asked for 500
		// MiB under a 64 MiB MemoryMax gets all 500 (measured while building this). A
		// bound that throttles is not a bound.
		argv = append([]string{"systemd-run", "--user", "--scope", "-q", "--collect",
			"-p", "MemoryMax=" + b.MemoryMax, "-p", "MemorySwapMax=0", "-p", "TasksMax=" + b.TasksMax,
			"--", self}, sup...)
	} else {
		argv = append([]string{self}, sup...)
	}

	guardR, guardW, err := os.Pipe()
	if err != nil {
		at.Outcome, at.Detail = "error", err.Error()
		return at
	}
	// NO CONTEXT HERE, and it is deliberate. What this launches is the supervisor, which
	// enforces the unit's deadline itself and kills the whole process group when it fires;
	// outside it sits this function's own `outer` timer, which kills the RECORDED GROUP by
	// its pgid if the supervisor does not come back. A context would add a third clock that
	// signals only the direct child, which is the one case already covered twice.
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir = u.Dir
	env := unitEnviron(os.Environ(), u)
	env = append(env, testspan.FileEnv+"="+spanFile)
	if u.RepeatKind == "core" && u.Repeat > 1 {
		// THE ONLY PLACE THE REPETITION IS ASKED FOR. It goes to the test binary, never to
		// `go test` as -count=N: the argv keeps -count=1 and the cache defence with it.
		env = append(env, testspan.RepeatEnv+"="+strconv.Itoa(u.Repeat))
	}
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{guardR} // fd 3 in the supervisor: the orchestrator's own life
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		at.Outcome, at.Detail = "error", err.Error()
		return at
	}
	cmd.Stderr = w

	col := newCollector(nil)
	if o.verbose {
		col = newCollector(w)
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		at.Outcome, at.Detail = "error", "start: "+err.Error()
		return at
	}
	guardR.Close()

	done := make(chan struct{})
	go func() { col.consume(stdoutPipe); close(done) }()

	// The orchestrator's own enforcement, outside the supervisor's: if the supervisor
	// itself does not come back, the group it recorded is signalled from here. The identity
	// is the pgid the launch wrote down, never a search of the machine.
	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	// DERIVED from the two bounds it sits outside. The supervisor gets the unit's deadline
	// and then spends at most two graces on it — one for sweep's SIGINT-then-SIGKILL, one
	// for the wait that follows — so a supervisor still running after deadline + 2*grace is
	// not late, it is gone. Both terms are the caller's own already-derived numbers
	// (deadlineFor and -kill-grace); this adds no third figure.
	outer := time.NewTimer(u.Deadline + 2*o.grace)
	defer outer.Stop()

	var err2 error
	select {
	case err2 = <-waitErr:
	case <-outer.C:
		at.OuterKill = true
		if pgid := readPgid(pgidFile); pgid > 0 {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		_ = cmd.Process.Kill()
		err2 = <-waitErr
	}
	<-done
	guardW.Close()

	at.WallNS = time.Since(start).Nanoseconds()
	at.ExitCode = exitCodeOf(err2)
	at.Pgid = readPgid(pgidFile)
	at.PeakBytes, at.OOMKills = readMemory(memFile)
	col.drainSpanFile(spanFile)
	for _, t := range col.records() {
		if t.Action == "fail" {
			at.FailedTests = append(at.FailedTests, t.Name)
		}
	}
	mergeTests(ur, col.records(), iter)
	ur.Spans = append(ur.Spans, col.spans...)
	if col.cached {
		at.Cached = true
		ur.Cached = true
	}
	if at.Pgid > 0 {
		at.GroupEmptyAfter = !groupStillThere(at.Pgid)
		ur.Pgid = at.Pgid
		ur.GroupEmptyAfter = at.GroupEmptyAfter
	}
	if at.OuterKill {
		ur.OuterKill = true
	}
	at.classify(u.Deadline)
	return at
}

// mergeTests keeps one row per test across a unit's iterations, and the row is the WORST
// outcome any iteration gave it plus how many iterations failed it. A test that passed
// twenty-nine times and failed once is a fail here — and the count beside it is what says
// which of the two kinds of red it is.
func mergeTests(ur *UnitRecord, in []TestRecord, iter int) {
	if ur.testIndex == nil {
		ur.testIndex = map[string]int{}
	}
	for _, t := range in {
		key := t.Package + "." + t.Name
		i, ok := ur.testIndex[key]
		if !ok {
			t.Ran, t.FailedIn = 0, 0
			ur.Tests = append(ur.Tests, t)
			i = len(ur.Tests) - 1
			ur.testIndex[key] = i
		}
		row := &ur.Tests[i]
		row.Ran++
		if t.Action == "fail" {
			row.FailedIn++
			row.Action = "fail"
			if row.FirstFailedAt == 0 {
				row.FirstFailedAt = iter
			}
		} else if row.Action != "fail" {
			row.Action = t.Action
		}
		row.WallNS += t.WallNS
	}
}

func insertTimeout(sup []string, d time.Duration) []string {
	out := make([]string, 0, len(sup)+1)
	for i, a := range sup {
		out = append(out, a)
		if a == "-json" && i > 0 && sup[i-1] == "test" {
			out = append(out, "-timeout", d.String())
		}
	}
	return out
}

// readMemory returns what the supervisor measured of the unit's cgroup. PeakBytes 0 means
// NOT MEASURED (no scope, or the file was not written), never "used nothing".
func readMemory(path string) (peak uint64, kills int) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0
	}
	f := strings.Fields(string(b))
	if len(f) != 2 {
		return 0, 0
	}
	peak, _ = strconv.ParseUint(f[0], 10, 64)
	kills, _ = strconv.Atoi(f[1])
	return peak, kills
}

func readPgid(path string) int {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil {
		return 0
	}
	return n
}

func exitCodeOf(err error) int {
	if err == nil {
		return 0
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	return -1
}

func dur(ns int64) string {
	return time.Duration(ns).Round(time.Millisecond).String()
}

func writeRecord(r Record, out string, stdout, stderr *os.File) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		fmt.Fprintf(stderr, "shoka-test: the record could not be marshalled: %v\n", err)
		return
	}
	b = append(b, '\n')
	if out == "-" {
		_, _ = stdout.Write(b)
		return
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		fmt.Fprintf(stderr, "shoka-test: writing %s: %v\n", out, err)
	}
}

// scopeIsHermetic says which scopes promise to reach no backend: the two that deselect the
// ladder rows. Every other scope either reaches one by design or is not a test run.
func scopeIsHermetic(name string) bool { return name == "hermetic" || name == "changed" }

// markHermetic marks the units a scope that reaches no backend runs.
func markHermetic(units []Unit) []Unit {
	out := append([]Unit(nil), units...)
	for i := range out {
		out[i].Hermetic = true
	}
	return out
}

// unitEnviron is the environment a unit starts with. livegate.ScopeEnv is removed from what the
// operator exported and set again only for a hermetic unit, so the marker is a fact of the unit
// the orchestrator planned: an exported value cannot make a live row refuse, and nothing but
// this function can make a unit hermetic.
func unitEnviron(base []string, u Unit) []string {
	out := make([]string, 0, len(base)+1)
	for _, kv := range base {
		if !strings.HasPrefix(kv, livegate.ScopeEnv+"=") {
			out = append(out, kv)
		}
	}
	if u.Hermetic {
		out = append(out, livegate.ScopeEnv+"="+livegate.HermeticScope)
	}
	return out
}
