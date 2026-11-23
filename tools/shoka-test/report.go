//go:build devtool

package main

// The three figures, and the attribution of the difference between two of them.
//
//	total     this orchestrator's own wall clock, start to finish
//	real      the sum of the asserted-block times the tests recorded
//	overhead  total - real
//
// The overhead is the figure that matters. It is compilation, process launch, server start,
// teardown, the five-second shutdown wait this project put in, the deadline a killed unit
// spent, and whatever else is not the work — and it is the measure of how much of a test run
// is not testing. It is attributed from what the tests recorded SEPARATELY, and whatever is
// left over is reported as UNACCOUNTED rather than distributed into the named parts.
//
// A unit whose tests record no spans at all therefore contributes its whole wall clock to
// unaccounted. That is the correct reading and not a defect of the arithmetic: an
// uninstrumented package has not said what part of its time was the work, so nothing here
// may say it for it.

import (
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

type UnitRecord struct {
	Name         string   `json:"name"`
	Short        string   `json:"short"`
	Argv         []string `json:"argv,omitempty"`
	Outcome      string   `json:"outcome"`
	Detail       string   `json:"detail,omitempty"`
	ExitCode     int      `json:"exit_code"`
	WallNS       int64    `json:"wall_ns"`
	RealNS       int64    `json:"real_ns"`
	AssertNS     int64    `json:"assert_ns"`
	NestedNS     int64    `json:"nested_in_assert_ns"`
	LaunchNS     int64    `json:"launch_ns"`
	TeardownNS   int64    `json:"teardown_ns"`
	FixtureNS    int64    `json:"fixture_ns"`
	TripNS       int64    `json:"roundtrip_ns"`
	TripCount    int      `json:"roundtrip_count"`
	DeadlineNS   int64    `json:"deadline_ns"`
	DeadlineFrom string   `json:"deadline_from"`

	// Repetition. RepeatKind says WHICH of the two a unit got, because "repeated thirty
	// times" means two different things: a process-repeated unit ran thirty processes and a
	// core-repeated unit ran one process that repeated the blocks its tests declared. Failed
	// is how many of Iterations did not pass, and it is the field the whole directive turns
	// on — failed 1 of 30 and failed 30 of 30 are different facts.
	Repeat     int       `json:"repeat,omitempty"`
	RepeatKind string    `json:"repeat_kind,omitempty"`
	Iterations int       `json:"iterations,omitempty"`
	Failed     int       `json:"iterations_failed,omitempty"`
	CoreTests  []string  `json:"declared_cores,omitempty"`
	Attempts   []Attempt `json:"attempts,omitempty"`
	// Cores is the same fact for a core-repeated unit, per declared block, read back out of
	// the spans the tests wrote.
	Cores []CoreRecord `json:"cores,omitempty"`

	Cached          bool `json:"cached,omitempty"`
	Pgid            int  `json:"pgid"`
	GroupEmptyAfter bool `json:"group_empty_after"`
	OuterKill       bool `json:"outer_kill,omitempty"`

	Tests []TestRecord    `json:"tests,omitempty"`
	Spans []testspan.Span `json:"spans,omitempty"`

	// testIndex is how a unit's iterations merge into one row per test. It is not written to
	// the record: it is bookkeeping, and a record field nobody reads is a field that rots.
	testIndex map[string]int
}

// Attempt is ONE run of a process-repeated unit's argv. A unit that was not repeated has one.
type Attempt struct {
	Iter            int      `json:"iter"`
	Outcome         string   `json:"outcome"`
	Detail          string   `json:"detail,omitempty"`
	ExitCode        int      `json:"exit_code"`
	WallNS          int64    `json:"wall_ns"`
	Cached          bool     `json:"cached,omitempty"`
	Pgid            int      `json:"pgid,omitempty"`
	GroupEmptyAfter bool     `json:"group_empty_after,omitempty"`
	OuterKill       bool     `json:"outer_kill,omitempty"`
	FailedTests     []string `json:"failed_tests,omitempty"`
	// PeakBytes is the unit's cgroup memory.peak; 0 is NOT MEASURED. OOMKills is the
	// cgroup's own count of kills at its MemoryMax.
	PeakBytes uint64 `json:"peak_bytes,omitempty"`
	OOMKills  int    `json:"oom_kills,omitempty"`
}

// classify turns one attempt's exit code into its own outcome, by the same rules a whole unit
// is classified by. It is separate so that a unit can say WHICH iteration was the deadline
// and which was merely red.
func (a *Attempt) classify(deadline time.Duration) {
	switch a.ExitCode {
	case 0:
		a.Outcome = "pass"
	case exitDeadline:
		a.Outcome, a.Detail = "deadline", "killed at its deadline of "+deadline.String()
	case exitGuard:
		a.Outcome, a.Detail = "killed", "the orchestrator went away and this iteration's process group was killed"
	case exitUnreaped:
		a.Outcome, a.Detail = "unreaped", fmt.Sprintf("process group %d survived SIGKILL", a.Pgid)
	case exitLaunch:
		a.Outcome, a.Detail = "error", "the iteration could not be started"
	default:
		if a.Outcome == "" {
			a.Outcome = "fail"
		}
	}
	if a.Cached {
		a.Outcome, a.Detail = "cached", "go test answered this iteration from its build cache and ran nothing"
	}
	if a.Pgid > 0 && !a.GroupEmptyAfter && a.Outcome != "unreaped" {
		a.Outcome = "unreaped"
		a.Detail = fmt.Sprintf("process group %d is still there after the iteration ended", a.Pgid)
	}
}

// CoreRecord is one declared core's repetition, as the test itself reported it.
type CoreRecord struct {
	Test   string `json:"test"`
	Name   string `json:"name"`
	Iters  int    `json:"iters"`
	Ran    int    `json:"ran"`
	Failed int    `json:"failed"`
	// FirstFailedAt is the iteration a passing core first went red on. A core that passed
	// its first iteration and failed a later one did not find a flake: it found a WRONG
	// DECLARATION — the block leaves state behind and the second iteration ran against the
	// first one's leavings. The two are distinguished here rather than left to a reader.
	FirstFailedAt int `json:"first_failed_at,omitempty"`
}

// tally turns a unit's spans into the figures. It is NOT a sum by kind, and the reason is
// the one §0 of the instrumentation directive names: a test's assert span is the whole block
// its claim lives in, and inside that block may sit a fixture, a launch or a teardown that
// the same test has already named as such. Summing by kind would then count those twice —
// once inside `real` and once in the attribution — and `real` would grow by exactly the part
// of the run that is not the work. That is the shape of flattering a figure, so it is done
// this way instead:
//
//   - Spans are nested by CONTAINMENT IN TIME, restricted to spans of the same test or of a
//     subtest of it. The name relation matters: two parallel tests' spans can overlap in
//     wall-clock time without one being inside the other, and a Go test's name already
//     carries the tree (TestX/sub), so it is the tree that decides parentage.
//   - A span counts toward its kind's total only if no ANCESTOR has the same kind. So the
//     mechanical top-of-function assert span of a test that also names asserts inside its
//     subtests contributes once, not twice.
//   - `real` is then the counted assert time MINUS the counted fixture, launch and teardown
//     time that lies inside it. What a test named as setup or teardown is not its work, no
//     matter where in the function it sits.
//
// Round trips are recorded and never subtracted: a trip is time inside the asserted block,
// and it is reported beside the figures because the distinction it draws — the endpoint took
// N against we waited N — is the one this branch spent four days unable to make.
func (u *UnitRecord) tally() {
	n := len(u.Spans)
	if n == 0 {
		return
	}
	type iv struct {
		i          int
		start, end int64
	}
	order := make([]iv, 0, n)
	for i, s := range u.Spans {
		order = append(order, iv{i: i, start: s.UnixNS - s.NS, end: s.UnixNS})
	}
	sort.Slice(order, func(a, b int) bool {
		if order[a].start != order[b].start {
			return order[a].start < order[b].start
		}
		return order[a].end > order[b].end
	})
	// ancestorKinds[i] is the set of kinds enclosing span i.
	ancestor := make([]map[testspan.Kind]bool, n)
	var stack []iv
	for _, cur := range order {
		for len(stack) > 0 && stack[len(stack)-1].end < cur.start {
			stack = stack[:len(stack)-1]
		}
		kinds := map[testspan.Kind]bool{}
		for _, up := range stack {
			if up.end < cur.end || !related(u.Spans[up.i].Test, u.Spans[cur.i].Test) {
				continue
			}
			kinds[u.Spans[up.i].Kind] = true
			for k := range ancestor[up.i] {
				kinds[k] = true
			}
		}
		ancestor[cur.i] = kinds
		stack = append(stack, cur)
	}
	for i, s := range u.Spans {
		// Trip is the exception to the suppression below, and it is not an oversight. Two
		// round trips of the same test overlap whenever one of them is a stream held open
		// while another request goes out — which is exactly what an MCP session does — and
		// neither is "inside" the other in any sense that makes the inner one a repeat of
		// the outer one's time. Measured here: the hermetic scope emitted 139 trip spans and
		// the suppression counted 93 of them, dropping 46 real round trips.
		if s.Kind != testspan.Trip && ancestor[i][s.Kind] {
			continue // an inner span of a kind its own ancestor already counted
		}
		switch s.Kind {
		case testspan.Assert:
			u.RealNS += s.NS
		case testspan.Launch:
			u.LaunchNS += s.NS
			if ancestor[i][testspan.Assert] {
				u.NestedNS += s.NS
			}
		case testspan.Teardown:
			u.TeardownNS += s.NS
			if ancestor[i][testspan.Assert] {
				u.NestedNS += s.NS
			}
		case testspan.Fixture:
			u.FixtureNS += s.NS
			if ancestor[i][testspan.Assert] {
				u.NestedNS += s.NS
			}
		case testspan.Trip:
			u.TripNS += s.NS
			u.TripCount++
		}
	}
	u.AssertNS = u.RealNS
	u.RealNS -= u.NestedNS
	if u.RealNS < 0 {
		u.RealNS = 0
	}
	u.tallyCores()
}

// tallyCores reads the declared cores' repetition back out of the spans the tests wrote. It
// is the tests' own account and not the orchestrator's inference: a core span carries which
// iteration it was, how many were asked for, and a note when that iteration failed.
//
// WHAT `real` MEANS FOR A UNIT RUN THIRTY TIMES, decided here and argued: it is all thirty
// iterations' asserted time, not one. `real` is defined as the time spent inside the blocks
// the tests named as their claims, and a process that ran thirty of them spent thirty. Naming
// one would move twenty-nine blocks of genuine work into `unaccounted` — the exact
// dishonesty the arithmetic exists to prevent — and the divisor is in the record beside it.
// In practice the outer mechanical span of a repeated test already encloses its iterations,
// so the containment rule counts it once and that one span IS the thirty.
func (u *UnitRecord) tallyCores() {
	idx := map[string]int{}
	for _, s := range u.Spans {
		if s.Iters == 0 {
			continue
		}
		key := s.Test + "\x00" + s.Name
		i, ok := idx[key]
		if !ok {
			u.Cores = append(u.Cores, CoreRecord{Test: s.Test, Name: s.Name, Iters: s.Iters})
			i = len(u.Cores) - 1
			idx[key] = i
		}
		c := &u.Cores[i]
		c.Ran++
		if s.Note != "" {
			c.Failed++
			if c.FirstFailedAt == 0 {
				c.FirstFailedAt = s.Iter
			}
		}
	}
	sort.Slice(u.Cores, func(a, b int) bool {
		if u.Cores[a].Test != u.Cores[b].Test {
			return u.Cores[a].Test < u.Cores[b].Test
		}
		return u.Cores[a].Name < u.Cores[b].Name
	})
}

// related reports whether b is a's own test or a subtest of it. It is the Go test tree's own
// relation, spelled out, and it is what stops one parallel test's block being read as the
// parent of another's because the two happened to overlap.
func related(a, b string) bool {
	return a == b || strings.HasPrefix(b, a+"/")
}

// classify turns an exit code into the outcome a reader compares. A killed unit is a FAILED
// unit and is reported as one: a hang is not made impossible by making a failure invisible.
func (u *UnitRecord) classify() {
	switch u.ExitCode {
	case 0:
		u.Outcome = "pass"
	case exitDeadline:
		u.Outcome = "deadline"
		u.Detail = "killed at its deadline of " + dur(u.DeadlineNS) + "; the run went on to the next unit"
	case exitGuard:
		u.Outcome = "killed"
		u.Detail = "the orchestrator went away and the unit's process group was killed"
	case exitUnreaped:
		u.Outcome = "unreaped"
		u.Detail = fmt.Sprintf("process group %d survived SIGKILL. This orchestrator does not go looking for "+
			"processes that resemble it: this is reported as a defect and the group id is here.", u.Pgid)
	case exitLaunch:
		u.Outcome = "error"
		u.Detail = "the unit could not be started"
	default:
		u.Outcome = "fail"
	}
	if u.OuterKill {
		u.Detail += " (the supervisor did not return; the orchestrator killed the recorded group itself)"
	}
	if u.Cached {
		u.Outcome = "cached"
		u.Detail = "go test answered this unit from its build cache and ran nothing. Every unit here " +
			"carries -count=1, so this means the argv was built somewhere that does not; a wall clock " +
			"that is a cache lookup is not a measurement and is not reported as a pass."
	}
	if u.Pgid > 0 && !u.GroupEmptyAfter && u.Outcome != "unreaped" {
		u.Outcome = "unreaped"
		u.Detail = fmt.Sprintf("process group %d is still there after the unit ended", u.Pgid)
	}
	u.describeRepetition()
}

// describeRepetition puts HOW MANY OF HOW MANY into the unit's own detail. The record could
// express it as numbers alone, but the line a person reads at the end of a run is where the
// difference between a flake and a break has to be legible, and "fail" is where it was lost.
func (u *UnitRecord) describeRepetition() {
	if u.Repeat <= 1 {
		return
	}
	var say []string
	if u.RepeatKind == "process" {
		say = append(say, fmt.Sprintf("%d of %d whole-process iterations failed", u.Failed, u.Iterations))
		var flaky []string
		for _, t := range u.Tests {
			if t.FailedIn > 0 && t.FailedIn < t.Ran {
				flaky = append(flaky, fmt.Sprintf("%s failed %d of %d (first at %d)", t.Name, t.FailedIn, t.Ran, t.FirstFailedAt))
			}
		}
		if len(flaky) > 0 {
			sort.Strings(flaky)
			say = append(say, "NOT EVERY ITERATION: "+strings.Join(flaky, "; "))
		}
	}
	var failedCores, suspect []string
	for _, c := range u.Cores {
		if c.Failed == 0 {
			continue
		}
		failedCores = append(failedCores, fmt.Sprintf("%s failed %d of %d", c.Test, c.Failed, c.Ran))
		if c.FirstFailedAt > 1 {
			suspect = append(suspect, fmt.Sprintf("%s passed iteration 1 and first failed at %d", c.Test, c.FirstFailedAt))
		}
	}
	if len(failedCores) > 0 {
		say = append(say, "declared cores: "+strings.Join(failedCores, "; "))
	}
	if len(suspect) > 0 {
		// The declaration, not the code, is what this points at. A core that passes once and
		// then fails leaves state behind: it is not repeatable in place and saying so is the
		// defect to fix.
		say = append(say, "THE DECLARATION IS SUSPECT — "+strings.Join(suspect, "; ")+
			": a core that passes its first iteration and fails a later one is a block that leaves state behind, "+
			"which is a wrong declaration rather than a flake")
	}
	if len(say) == 0 {
		say = append(say, fmt.Sprintf("%d iterations, all passed (%s)", u.Iterations, u.RepeatKind))
		if u.RepeatKind == "core" {
			say[0] = fmt.Sprintf("%d x the declared core in one process, all passed", u.Repeat)
		}
	}
	if u.Detail != "" {
		u.Detail += "; "
	}
	u.Detail += strings.Join(say, "; ")
}

type Record struct {
	Scope      string `json:"scope"`
	Only       string `json:"only,omitempty"`
	Race       bool   `json:"race,omitempty"`
	Count      int    `json:"count,omitempty"`
	Commit     string `json:"commit,omitempty"`
	Machine    string `json:"machine"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at"`

	TotalNS       int64 `json:"total_ns"`
	RealNS        int64 `json:"real_ns"`
	AssertNS      int64 `json:"assert_ns"`
	NestedNS      int64 `json:"nested_in_assert_ns"`
	OverheadNS    int64 `json:"overhead_ns"`
	CompileNS     int64 `json:"compile_ns"`
	LaunchNS      int64 `json:"launch_ns"`
	TeardownNS    int64 `json:"teardown_ns"`
	FixtureNS     int64 `json:"fixture_ns"`
	DeadlineNS    int64 `json:"deadline_ns"`
	UnaccountedNS int64 `json:"unaccounted_ns"`

	TripNS    int64 `json:"roundtrip_ns"`
	TripCount int   `json:"roundtrip_count"`

	TotalDeadlineReached bool         `json:"total_deadline_reached"`
	Bound                Bound        `json:"bound"`
	Notes                []string     `json:"notes,omitempty"`
	Units                []UnitRecord `json:"units"`
}

func (r *Record) summarise() {
	for _, u := range r.Units {
		r.RealNS += u.RealNS
		r.AssertNS += u.AssertNS
		r.NestedNS += u.NestedNS
		r.LaunchNS += u.LaunchNS
		r.TeardownNS += u.TeardownNS
		r.FixtureNS += u.FixtureNS
		r.TripNS += u.TripNS
		r.TripCount += u.TripCount
		if u.Outcome == "deadline" {
			r.DeadlineNS += u.WallNS
		}
	}
	r.OverheadNS = r.TotalNS - r.RealNS
	r.UnaccountedNS = r.OverheadNS - r.CompileNS - r.LaunchNS - r.TeardownNS - r.FixtureNS - r.DeadlineNS
}

func pct(part, whole int64) string {
	if whole <= 0 {
		return "  n/a"
	}
	return fmt.Sprintf("%5.1f%%", 100*float64(part)/float64(whole))
}

func (r *Record) report(w io.Writer) {
	only := ""
	if r.Only != "" {
		only = fmt.Sprintf(" (narrowed by -only %q)", r.Only)
	}
	fmt.Fprintf(w, "\nscope %s%s — %d units\n", r.Scope, only, len(r.Units))
	fmt.Fprintf(w, "  total       %10s\n", dur(r.TotalNS))
	fmt.Fprintf(w, "  real        %10s  %s   the asserted-block time the tests recorded\n", dur(r.RealNS), pct(r.RealNS, r.TotalNS))
	if r.NestedNS > 0 {
		fmt.Fprintf(w, "              %10s        of asserted-block time was fixture, launch or teardown the tests named inside it, and is attributed below instead\n", dur(r.NestedNS))
	}
	fmt.Fprintf(w, "  overhead    %10s  %s   total - real\n", dur(r.OverheadNS), pct(r.OverheadNS, r.TotalNS))
	fmt.Fprintf(w, "    compile   %10s  %s\n", dur(r.CompileNS), pct(r.CompileNS, r.TotalNS))
	fmt.Fprintf(w, "    launch    %10s  %s\n", dur(r.LaunchNS), pct(r.LaunchNS, r.TotalNS))
	fmt.Fprintf(w, "    fixture   %10s  %s\n", dur(r.FixtureNS), pct(r.FixtureNS, r.TotalNS))
	fmt.Fprintf(w, "    teardown  %10s  %s\n", dur(r.TeardownNS), pct(r.TeardownNS, r.TotalNS))
	fmt.Fprintf(w, "    deadline  %10s  %s\n", dur(r.DeadlineNS), pct(r.DeadlineNS, r.TotalNS))
	fmt.Fprintf(w, "    unaccounted %8s  %s   not distributed into the above\n", dur(r.UnaccountedNS), pct(r.UnaccountedNS, r.TotalNS))
	if r.TripCount > 0 {
		fmt.Fprintf(w, "  round trips %10s over %d\n", dur(r.TripNS), r.TripCount)
	}
	if r.Count > 1 {
		cores, procs, iters, failedIters := 0, 0, 0, 0
		coreRuns, coreFails := 0, 0
		for _, u := range r.Units {
			switch u.RepeatKind {
			case "core":
				cores++
			case "process":
				procs++
			}
			iters += u.Iterations
			failedIters += u.Failed
			for _, c := range u.Cores {
				coreRuns += c.Ran
				coreFails += c.Failed
			}
		}
		fmt.Fprintf(w, "\n  repetition: -count %d — %d unit(s) repeated a DECLARED CORE in one process, %d repeated "+
			"the whole PROCESS\n", r.Count, cores, procs)
		fmt.Fprintf(w, "    %d process iterations ran, %d of them failed\n", iters, failedIters)
		if coreRuns > 0 {
			fmt.Fprintf(w, "    %d declared-core iterations ran, %d of them failed\n", coreRuns, coreFails)
		}
		fmt.Fprintln(w, "    every process still carried -count=1: the cache defence is untouched by this")
	}
	var bad []UnitRecord
	for _, u := range r.Units {
		if u.Outcome != "pass" {
			bad = append(bad, u)
		}
	}
	sort.SliceStable(bad, func(i, j int) bool { return bad[i].Outcome < bad[j].Outcome })
	if len(bad) > 0 {
		fmt.Fprintf(w, "\n  %d units did not pass:\n", len(bad))
		for _, u := range bad {
			fmt.Fprintf(w, "    %-9s %-52s %s\n", u.Outcome, u.Short, u.Detail)
		}
	}
	if r.TotalDeadlineReached {
		fmt.Fprintln(w, "\n  THE RUN'S OWN TOTAL DEADLINE WAS REACHED. The units after it are recorded as not-run.")
	}
	if !r.Bound.Cgroup {
		fmt.Fprintf(w, "\n  memory was not bounded: %s\n", r.Bound.Why)
	}
}

func (r *Record) exitCode() int {
	worst := 0
	for _, u := range r.Units {
		switch u.Outcome {
		case "pass":
		case "unreaped":
			return 4 // a child this orchestrator cannot account for outranks a red test
		case "cached":
			return 5 // nothing ran, and a figure was about to be quoted for it
		case "not-run":
			if worst < 1 {
				worst = 1
			}
		default:
			worst = 1
		}
	}
	if r.TotalDeadlineReached && worst == 0 {
		worst = 1
	}
	return worst
}

// memorySummary says what a unit held across its iterations, or "" when nothing was
// measured. For a process-repeated unit every iteration is its own scope, so the peaks are
// independent samples and a trend across them is real: the maximum over the first third of
// the iterations beside the maximum over the last third is reported, and a reader decides
// whether the second is larger. It does not call a trend a leak; it reports the two figures.
func memorySummary(at []Attempt) string {
	var peaks []uint64
	kills := 0
	for _, a := range at {
		kills += a.OOMKills
		if a.PeakBytes > 0 {
			peaks = append(peaks, a.PeakBytes)
		}
	}
	if len(peaks) == 0 {
		return ""
	}
	maxOf := func(p []uint64) uint64 {
		var m uint64
		for _, v := range p {
			if v > m {
				m = v
			}
		}
		return m
	}
	mib := func(v uint64) string { return fmt.Sprintf("%d MiB", v>>20) }
	s := fmt.Sprintf("peak %s over %d scopes", mib(maxOf(peaks)), len(peaks))
	if n := len(peaks) / 3; n > 0 {
		s += fmt.Sprintf(" (first %d max %s, last %d max %s)", n, mib(maxOf(peaks[:n])), n, mib(maxOf(peaks[len(peaks)-n:])))
	}
	if kills > 0 {
		s += fmt.Sprintf("; %d OOM kills at the bound", kills)
	}
	return s
}
