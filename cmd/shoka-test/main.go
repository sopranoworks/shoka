// Command shoka-test runs the tests, bounds what it launches, and collects what the tests
// assert rather than how long a process lived.
//
// # WHY IT EXISTS
//
// `ok  github.com/sopranoworks/shoka/tests  35.514s` is a compile, a binary start, every
// server that package launches, every wait it performs, and the work — added together, with
// nothing separating them. A figure like that cannot be compared with another taken under a
// different invocation, and when it moves it does not say what moved. The record this branch
// keeps is full of exactly that comparison. Two of the waits inside it are this project's
// own: tests/live_http_interop_test.go's stop() gives a launched server five seconds before
// it kills it, and cmd/shoka/main.go gives srv.Shutdown five of its own; they meet, so a
// subtest costs its work PLUS five seconds whenever a connection does not go idle, and the
// test still passes, so nothing reports it.
//
// So this program reports three figures and never one:
//
//	total       its own wall clock, start to finish
//	real        the sum of the asserted-block times the tests themselves record
//	overhead    total - real, attributed into compile, launch, teardown, deadline, and
//	            what is left over, which is reported as unaccounted rather than distributed
//
// The overhead is the figure that matters: it is the part of a test run that is not the
// work. It is not to be reduced by measuring less — moving a wait inside an asserted block
// hides it, and which block is the asserted one is the test's to say (pkg/testspan).
//
// AND IT CANNOT BE HUNG, AND NOTHING IT LAUNCHES CAN SURVIVE IT. See supervise.go, which
// carries the incident those guarantees are designed against.
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(argv []string, stdout, stderr *os.File) int {
	if len(argv) > 0 && argv[0] == "supervise" {
		return runSupervise(argv[1:])
	}
	if len(argv) > 0 && argv[0] == "scopes" {
		printScopes(stderr)
		return 0
	}
	if len(argv) > 0 && argv[0] == "repeat-coverage" {
		return runRepeatCoverage(argv[1:], stdout, stderr)
	}
	if len(argv) > 0 && argv[0] == "census" {
		return runCensus(argv[1:], stdout, stderr)
	}
	if len(argv) > 0 && argv[0] == "run" {
		argv = argv[1:]
	}

	var o options
	fs := flag.NewFlagSet("shoka-test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	o.bind(fs)
	if err := fs.Parse(argv); err != nil {
		return 2
	}
	if len(fs.Args()) > 0 {
		fmt.Fprintf(stderr, "shoka-test: unexpected argument %q\n", fs.Args()[0])
		return 2
	}
	return execute(o, stdout, stderr)
}

// options are the orchestrator's knobs. Every one of them has a default that is argued in
// its usage string or in the comment beside it, because a number nobody argued is the
// thing this program exists to stop reporting.
type options struct {
	scope string
	// only narrows a scope to the units whose name contains this. It is a FILTER on a
	// named scope and never a scope of its own: the scope's name and this filter both go
	// into the record, so a narrowed run can never be compared with a whole one by
	// accident. A filter that leaves nothing is a refusal, like an empty scope.
	only string
	// run narrows the hermetic scope to the tests whose name matches, and only that scope: it
	// is what a person iterating on three tests uses INSTEAD OF a bare `go test`, which
	// cannot be told from the one that reaches the backend. See narrowByRun.
	run string
	// diag names the diagnostics the diag scope runs, and that scope only.
	diag string

	// unitDeadline is DECLARED, not derived: nothing in the tree says what a package
	// ought to cost, and inventing a per-package budget from a measurement would put a
	// measured number in the tree. Ten minutes is argued as the point past which a
	// hermetic package is not slow but stuck. Where a previous run's record exists it IS
	// derived — see baseline/factor — and the plan says which of the two each unit got.
	unitDeadline  time.Duration
	totalDeadline time.Duration
	grace         time.Duration

	baseline string
	factor   float64

	cpuFactor float64
	noFile    uint64
	fileSize  uint64
	memMax    string
	tasksMax  string
	cgroup    string

	// race adds -race to every go test unit in the scope, which is what
	// manifest/always-run.md §2 asks for over the packages a change touched. It is a flag
	// and not a scope because it is orthogonal to which packages run — `-scope changed
	// -race` is the shape §2 describes — and it goes into the record beside the scope so a
	// raced run is never compared with an unraced one by accident.
	race bool

	// count is how many times each unit's CLAIM is run — manifest/always-run.md §2's
	// `-count=30`, which nothing in this orchestrator could express until now. It is NOT
	// passed to `go test` as -count=N: every go test invocation keeps -count=1, because the
	// cache defence the previous directive measured is not weakened by this one. What it
	// does instead is decided per package, from what the tests declared (repeatcov.go): a
	// package whose tests declared a repeatable core runs ONCE and repeats the core in
	// process; a package that declared nothing has its PROCESS run count times, which is the
	// only repetition that can reach TestMain, init() and the state a first run leaves
	// behind.
	count int

	// repeatFailed is §4: repetition is aimed, not sprayed. A previous run's record already
	// names every unit that did not pass and every test inside it that failed, so the way to
	// repeat what failed is to read that, not to repeat the scope and not to guess which
	// tests look flaky.
	repeatFailed string

	out     string
	spanDir string
	dryRun  bool
	verbose bool

	ackBackend bool
	ackDocker  bool
	ackFetch   bool
	ackBench   bool
	// benchConfigs, benchCases, benchTrials and benchOut are the bench scope's arguments to
	// cmd/librarian-bench (--configs, --cases, --trials, --out), and that scope's only.
	benchConfigs string
	benchCases   string
	benchTrials  int
	benchOut     string

	// The agent scope's arguments to cmd/agent-trial, and that scope's only.
	ackAgent        bool
	agentConfigs    string
	agentConfigName string
	agentModel      string
	agentBin        string
	agentWork       string
	agentOut        string
	agentSets       string
	agentTasks      string
	agentTrials     int
	agentReuse      bool
	// ackUnbounded is the only way to run with no memory bound: -cgroup=off says the bound is
	// not wanted, and this says the operator knows what that is.
	ackUnbounded bool
}

func (o *options) bind(fs *flag.FlagSet) {
	fs.StringVar(&o.scope, "scope", "changed", "which named scope to run; `shoka-test scopes` lists them")
	fs.StringVar(&o.only, "only", "", "narrow the chosen scope to the units whose name contains this; recorded beside the scope")
	fs.StringVar(&o.run, "run", "", "narrow the hermetic scope to the tests whose name matches (a top-level test regexp); needs -only, "+
		"can only narrow, and the ladder rows stay deselected whatever it names")
	fs.StringVar(&o.diag, "diag", "", "the diag scope's diagnostics, by Test function name, comma separated; no other scope reads it")
	fs.DurationVar(&o.unitDeadline, "unit-deadline", 10*time.Minute, "declared per-unit deadline where no baseline supplies one")
	fs.DurationVar(&o.totalDeadline, "total-deadline", 60*time.Minute, "the run's own bound; reaching it is a reported outcome, not a silent stop")
	fs.DurationVar(&o.grace, "grace", 10*time.Second, "what a unit's process group gets between SIGINT and SIGKILL")
	fs.StringVar(&o.baseline, "baseline", "", "a previous run's JSON record; a unit's deadline is derived from its wall clock there")
	fs.Float64Var(&o.factor, "deadline-factor", 4, "multiplier on a baseline wall clock: four times what it took is not slow, it is stuck")
	fs.Float64Var(&o.cpuFactor, "cpu-factor", 0, "RLIMIT_CPU = deadline x this, per process (0 = the machine's CPU count)")
	fs.Uint64Var(&o.noFile, "rlimit-nofile", 8192, "RLIMIT_NOFILE for a unit")
	fs.Uint64Var(&o.fileSize, "rlimit-fsize", 8<<30, "RLIMIT_FSIZE for a unit, in bytes")
	fs.StringVar(&o.memMax, "mem-max", "", "cgroup MemoryMax for a unit; default DERIVED at start: MemAvailable less a quarter of MemTotal held back. "+
		"Raise or lower it here; it cannot be left off")
	fs.StringVar(&o.tasksMax, "tasks-max", "4096", "cgroup TasksMax for a unit, when a cgroup can be obtained")
	fs.StringVar(&o.cgroup, "cgroup", "auto", "auto|on: each unit runs in its own cgroup scope for the memory bound, and the run REFUSES if none can be obtained; "+
		"off runs unbounded and needs -i-understand-this-is-unbounded")
	fs.BoolVar(&o.ackUnbounded, "i-understand-this-is-unbounded", false, "required by -cgroup=off")
	fs.BoolVar(&o.race, "race", false, "add -race to every go test unit; manifest/always-run.md §2 asks for it over the packages a change touched")
	fs.IntVar(&o.count, "count", 1, "how many times each unit's claim is run; a declared core repeats in process, "+
		"a package that declared nothing has its whole process repeated. NEVER passed to go test as -count=N")
	fs.StringVar(&o.repeatFailed, "repeat-failed", "", "a previous run's JSON record; the scope is narrowed to the "+
		"units that did not pass there, and each to the tests that failed. Repetition is aimed, not sprayed")
	fs.StringVar(&o.out, "out", "-", "where the machine-readable record goes; - is stdout")
	fs.StringVar(&o.spanDir, "span-dir", "", "directory for the per-unit span files (default: a new directory under TMPDIR)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "state the plan and stop")
	fs.BoolVar(&o.verbose, "v", false, "echo each unit's own output")
	fs.BoolVar(&o.ackBackend, "i-understand-this-reaches-a-backend", false, "required by the scopes that ask a real endpoint")
	fs.BoolVar(&o.ackDocker, "i-understand-this-runs-docker", false, "required by the browser scope")
	fs.BoolVar(&o.ackFetch, "i-understand-this-fetches", false, "required by the haystack scope, whose corpora are downloaded datasets")
	fs.BoolVar(&o.ackBench, "i-understand-this-runs-the-bench", false, "required by the bench scope: real inference, at the matrix's backends, for as long as the matrix takes")
	fs.StringVar(&o.benchConfigs, "bench-configs", "", "the bench scope's --configs: a YAML matrix, or \"default\"")
	fs.StringVar(&o.benchCases, "bench-cases", "", "the bench scope's --cases, comma separated")
	fs.IntVar(&o.benchTrials, "bench-trials", 0, "the bench scope's --trials")
	fs.BoolVar(&o.ackAgent, "i-understand-this-runs-the-agent-trial", false, "required by the agent scope: a real client agent against a commercial API and the local backend, for as long as the tasks take")
	fs.StringVar(&o.agentConfigs, "agent-configs", "", "the agent scope's -configs: the arm file naming Shoka's side")
	fs.StringVar(&o.agentConfigName, "agent-config-name", "", "the agent scope's -config-name")
	fs.StringVar(&o.agentModel, "agent-model", "", "the agent scope's -client-model: the client agent's model id")
	fs.StringVar(&o.agentBin, "agent-bin", "", "the agent scope's -shoka-bin: the server binary to start")
	fs.StringVar(&o.agentWork, "agent-work", "", "the agent scope's -work: a directory that does not exist yet")
	fs.StringVar(&o.agentOut, "agent-out", "", "the agent scope's -out: where traces and tables are written")
	fs.StringVar(&o.agentSets, "agent-sets", "", "the agent scope's -sets, comma separated")
	fs.StringVar(&o.agentTasks, "agent-tasks", "", "the agent scope's -tasks: task ids to run")
	fs.IntVar(&o.agentTrials, "agent-trials", 0, "the agent scope's -trials (default 1)")
	fs.BoolVar(&o.agentReuse, "agent-reuse-work", false, "the agent scope's -reuse-work")
	fs.StringVar(&o.benchOut, "bench-out", "", "the bench scope's --out: where the bench writes its full JSON report")
}

func printScopes(w *os.File) {
	fmt.Fprintln(w, "shoka-test scopes — the caller picks one, and nothing runs everything by default:")
	fmt.Fprintln(w)
	for _, s := range scopes {
		ack := ""
		if s.Ack != "" {
			ack = "   [requires -" + s.Ack + "]"
		}
		fmt.Fprintf(w, "  %-12s %s%s\n", s.Name, s.Doc, ack)
		for _, l := range strings.Split(strings.TrimRight(s.Long, "\n"), "\n") {
			if l != "" {
				fmt.Fprintf(w, "               %s\n", l)
			}
		}
		fmt.Fprintln(w)
	}
	fmt.Fprintln(w, "  The default is `changed`: the cheapest scope that is useful, never everything.")
}
