package main

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the twenty- and sixty-second `time.After` are HANG bounds on a real process tree
// being killed by the kernel. What is underneath them is measured in this very file: the
// orchestrator kills a group with SIGINT then SIGKILL after -kill-grace, and a SIGKILLed
// runnable process is reaped by the kernel at once. Twenty seconds is two orders of
// magnitude above any kill this suite has recorded; the sixty-second one covers a child
// that IGNORES signals and so has to be waited out by the cgroup rather than the signal.
// Neither has fired in a recorded run.
//
// DERIVED — the 10ms and 20ms poll sleeps are the RESOLUTION of those ceilings, 123 and 247
// times testspan.InProcessLatency (81µs, the worst goroutine start-to-run measured in this
// repository under -race). They bound nothing; they are how often the kernel is asked.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// --- §2.2a: it kills only what it started, by identity and never by name ------

// TestNothingInThisProgramKillsByName is the structural half of the guarantee. A pattern
// match has killed processes that did not belong to a run before, under this project's own
// work (reports/2026-08-11-same-score-at-any-slot-count-complete.md §4: the kills issued
// named the pattern `llama-server --model /home/takahashi/.cache`, and the report then had
// to ARGUE that it did not match the operator's judge). Being careful with a pattern is not
// the fix; having no pattern is.
//
// What may be signalled here is a process group this program created. The identity comes
// from the launch. This test fails if any way of finding a process by name, command line or
// port appears in the program's own source.
func TestNothingInThisProgramKillsByName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingInThisProgramKillsByName")()
	forbidden := []string{"pkill", "pgrep", "killall", "ps -", "ps aux", "/proc/net/tcp", "lsof", "fuser"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		// The CODE, without its comments: the comments have to be able to name what the
		// code may not do, and a check that cannot tell those apart would force the reason
		// for the rule out of the file the rule lives in.
		src := codeWithoutComments(t, f)
		for _, bad := range forbidden {
			if strings.Contains(src, bad) {
				t.Errorf("%s names %q. This orchestrator never looks outside its own children: "+
					"what it may kill is the process group it created, and the identity comes from "+
					"the launch, not from a search of the machine afterwards", f, bad)
			}
		}
	}
	// And the only kill in the program is a group kill by a pgid it created.
	code := codeWithoutComments(t, "supervise.go")
	for _, m := range regexp.MustCompile(`syscall\.Kill\(([^,]+),`).FindAllStringSubmatch(code, -1) {
		if !strings.HasPrefix(strings.TrimSpace(m[1]), "-pgid") {
			t.Errorf("supervise.go signals %q; every kill here must be kill(-pgid, …) on a group "+
				"this program created", m[1])
		}
	}
}

// codeWithoutComments renders a source file's declarations with every comment dropped.
func codeWithoutComments(t *testing.T, path string) string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, 0)
	if err != nil {
		t.Fatalf("parsing %s: %v", path, err)
	}
	var b strings.Builder
	if err := printer.Fprint(&b, fset, f); err != nil {
		t.Fatalf("printing %s: %v", path, err)
	}
	return b.String()
}

// --- the binary, built once --------------------------------------------------

var (
	binOnce sync.Once
	binPath string
	binErr  error
)

func orchestrator(t *testing.T) string {
	t.Helper()
	binOnce.Do(func() {
		dir, err := os.MkdirTemp("", "shoka-test-bin-")
		if err != nil {
			binErr = err
			return
		}
		binPath = filepath.Join(dir, "shoka-test")
		// BOUNDED, and it has to be: this is the test suite of the program whose first
		// guarantee is that it cannot be hung. DERIVED as everywhere else in this tree:
		// 16.38 s measured against an empty GOCACHE on 2026-09-11, four times that is 65.5 s,
		// and the constant is the next whole minute above it.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		out, err := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".").CombinedOutput()
		if err != nil {
			binErr = fmt.Errorf("%v\n%s", err, out)
		}
	})
	if binErr != nil {
		t.Fatalf("building this orchestrator: %v", binErr)
	}
	return binPath
}

// groupGone asks the kernel, which is the only thing entitled to answer.
func groupGone(pgid int) bool {
	err := syscall.Kill(-pgid, 0)
	return errors.Is(err, syscall.ESRCH)
}

func waitGroupGone(t *testing.T, pgid int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if groupGone(pgid) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("process group %d is still there %s after it should have been reaped. "+
		"A run that asserts a teardown it did not observe is what this orchestrator exists to stop.", pgid, within)
}

// superviseCmd starts the supervisor as the orchestrator does: a guard pipe on fd 3 whose
// write end this test holds, a pgid file, and a new process group.
func superviseCmd(t *testing.T, deadline, grace time.Duration, shell string) (*exec.Cmd, *os.File, string) {
	t.Helper()
	pgidFile := filepath.Join(t.TempDir(), "pgid")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// NOT given a context, deliberately: what this launches IS the supervisor, whose own
	// --deadline is the subject of the tests that call this. A context here would be a second
	// clock racing the one under test, and the first of these tests to fail would be the one
	// asserting that the supervisor's clock is what kills.
	cmd := exec.Command(orchestrator(t), "supervise",
		"--deadline", deadline.String(), "--grace", grace.String(), "--pgid-file", pgidFile,
		"--", "sh", "-c", shell)
	cmd.ExtraFiles = []*os.File{r}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.Close()
	return cmd, w, pgidFile
}

func awaitPgid(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			if n, cerr := strconv.Atoi(strings.TrimSpace(string(b))); cerr == nil && n > 0 {
				return n
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the supervisor never wrote the process group it created. A child this orchestrator " +
		"cannot account for is a defect to report, not a thing to hunt: it has no other way to name one.")
	return 0
}

// --- §2.2: nothing it launches can survive it --------------------------------

// TestTheGroupIsKilledIncludingAGrandchildAPidKillWouldMiss. A server that forks, or a
// `go test` binary that launches a server, leaves children a PID kill does not reach. The
// child here is a shell that forks a grandchild and exits, so killing the shell's pid would
// reach nothing.
func TestTheGroupIsKilledIncludingAGrandchildAPidKillWouldMiss(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheGroupIsKilledIncludingAGrandchildAPidKillWouldMiss")()
	marker := filepath.Join(t.TempDir(), "grandchild-alive")
	// The shell forks a sleeper and waits; the sleeper touches a file so the test can see
	// it actually started.
	cmd, guard, pgidFile := superviseCmd(t, 30*time.Second, time.Second,
		"sh -c 'touch "+marker+"; sleep 300' & sleep 300")
	defer guard.Close()
	pgid := awaitPgid(t, pgidFile)

	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the grandchild never started, so this test would prove nothing: %v", err)
	}

	// Signal the supervisor the way the orchestrator does on a stop.
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	waitGroupGone(t, pgid, 15*time.Second)
}

// TestTheOrchestratorsDeathKillsTheTree. The orchestrator holds the write end of a pipe the
// supervisor reads as fd 3. The orchestrator going away — cleanly, by crash, or by SIGKILL —
// closes that end, and the read returns EOF. Here the write end is closed directly, which is
// what every one of those looks like from the supervisor's side.
func TestTheOrchestratorsDeathKillsTheTree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOrchestratorsDeathKillsTheTree")()
	cmd, guard, pgidFile := superviseCmd(t, 5*time.Minute, time.Second, "sleep 300")
	pgid := awaitPgid(t, pgidFile)
	if groupGone(pgid) {
		t.Fatal("the unit was never running, so this test would prove nothing")
	}

	guard.Close() // the orchestrator goes away

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if code := exitCodeOf(err); code != exitGuard {
			t.Fatalf("exit %d, want %d (killed because the orchestrator went away)", code, exitGuard)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the supervisor did not notice its orchestrator going away")
	}
	waitGroupGone(t, pgid, 15*time.Second)
}

// TestTheBoundIsTheKernelsAndAChildThatIgnoresSignalsIsStillBounded. RLIMIT_CPU is
// CPU-seconds: at the limit the kernel kills, whatever the process thinks. This is what
// makes "it ate the machine" structurally impossible rather than avoided by care. The
// child here traps every signal it can and spins.
func TestTheBoundIsTheKernelsAndAChildThatIgnoresSignalsIsStillBounded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundIsTheKernelsAndAChildThatIgnoresSignalsIsStillBounded")()
	pgidFile := filepath.Join(t.TempDir(), "pgid")
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	// NOT given a context, deliberately: the subject here is RLIMIT_CPU, a bound the KERNEL
	// applies to a child that traps INT, TERM and HUP and spins. A context would kill that
	// child by signal — the exact thing this test exists to show is not what stops it — and
	// the supervisor's own --deadline is deliberately five minutes so that the two seconds of
	// CPU are what ends it.
	cmd := exec.Command(orchestrator(t), "supervise",
		"--deadline", "5m", "--grace", "1s", "--pgid-file", pgidFile,
		"--rlimit-cpu", "2",
		"--", "sh", "-c", "trap '' INT TERM HUP; while :; do :; done")
	cmd.ExtraFiles = []*os.File{r}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	r.Close()
	pgid := awaitPgid(t, pgidFile)

	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
		t.Fatal("a child that ignores every signal and spins was not stopped by the CPU bound")
	}
	waitGroupGone(t, pgid, 15*time.Second)
}

// --- §2.3: it cannot be hung by what it launched -----------------------------

// TestADeadlineKillsTheUnitAndSaysSo. A killed unit is a FAILED unit: a hang is not made
// impossible by making a failure invisible.
func TestADeadlineKillsTheUnitAndSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADeadlineKillsTheUnitAndSaysSo")()
	cmd, guard, pgidFile := superviseCmd(t, time.Second, 500*time.Millisecond, "sleep 300")
	defer guard.Close()
	pgid := awaitPgid(t, pgidFile)

	err := cmd.Wait()
	if code := exitCodeOf(err); code != exitDeadline {
		t.Fatalf("exit %d, want %d (killed at its deadline)", code, exitDeadline)
	}
	waitGroupGone(t, pgid, 15*time.Second)

	ur := UnitRecord{ExitCode: exitDeadline, DeadlineNS: int64(time.Second), Pgid: pgid, GroupEmptyAfter: true}
	ur.classify()
	if ur.Outcome != "deadline" {
		t.Fatalf("outcome %q, want %q", ur.Outcome, "deadline")
	}
	if !strings.Contains(ur.Detail, "went on to the next unit") {
		t.Fatalf("the record must say the run continued; got %q", ur.Detail)
	}
}

// TestAChildThatCannotBeAccountedForIsReportedAndNotHunted.
func TestAChildThatCannotBeAccountedForIsReportedAndNotHunted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAChildThatCannotBeAccountedForIsReportedAndNotHunted")()
	ur := UnitRecord{ExitCode: 0, Pgid: 4242, GroupEmptyAfter: false}
	ur.classify()
	if ur.Outcome != "unreaped" {
		t.Fatalf("a unit whose group is still there must be %q, got %q", "unreaped", ur.Outcome)
	}
	if !strings.Contains(ur.Detail, "4242") {
		t.Fatalf("the record must name the group it cannot account for; got %q", ur.Detail)
	}
	r := Record{Units: []UnitRecord{ur}}
	if got := r.exitCode(); got != 4 {
		t.Fatalf("a child this orchestrator cannot account for must outrank a red test in the exit "+
			"status; got %d", got)
	}
}

// --- §2.5: the three figures -------------------------------------------------

// TestTheOverheadIsAttributedAndTheRemainderIsNotDistributed.
func TestTheOverheadIsAttributedAndTheRemainderIsNotDistributed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOverheadIsAttributedAndTheRemainderIsNotDistributed")()
	sec := func(n int64) int64 { return n * int64(time.Second) }
	r := Record{
		TotalNS:   sec(100),
		CompileNS: sec(10),
		Units: []UnitRecord{
			{RealNS: sec(20), LaunchNS: sec(5), TeardownNS: sec(5), FixtureNS: sec(3)},
			{RealNS: sec(10), WallNS: sec(30), Outcome: "deadline"},
		},
	}
	r.summarise()
	if r.RealNS != sec(30) {
		t.Fatalf("real = %s, want 30s: only asserted blocks are summed into it", dur(r.RealNS))
	}
	if r.OverheadNS != sec(70) {
		t.Fatalf("overhead = %s, want 70s (total - real)", dur(r.OverheadNS))
	}
	if r.DeadlineNS != sec(30) {
		t.Fatalf("the deadline a killed unit spent = %s, want 30s", dur(r.DeadlineNS))
	}
	want := sec(70) - sec(10) - sec(5) - sec(5) - sec(3) - sec(30)
	if r.UnaccountedNS != want {
		t.Fatalf("unaccounted = %s, want %s. Whatever total - real - the named parts leaves is "+
			"reported as unaccounted, never distributed into the others", dur(r.UnaccountedNS), dur(want))
	}
}

// TestAnUninstrumentedUnitContributesItsWholeTimeToUnaccounted. This is the correct reading
// and not a defect of the arithmetic: a package that has not said which block its claim
// lives in has not said what part of its time was the work, and nothing here may say it for
// it.
func TestAnUninstrumentedUnitContributesItsWholeTimeToUnaccounted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnUninstrumentedUnitContributesItsWholeTimeToUnaccounted")()
	r := Record{TotalNS: int64(10 * time.Second), Units: []UnitRecord{{WallNS: int64(9 * time.Second)}}}
	r.summarise()
	if r.RealNS != 0 || r.UnaccountedNS != int64(10*time.Second) {
		t.Fatalf("real=%s unaccounted=%s; want 0 and 10s", dur(r.RealNS), dur(r.UnaccountedNS))
	}
}

// --- §2.6: scopes ------------------------------------------------------------

func testEnv(t *testing.T) *Env {
	t.Helper()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no repository here: %v", err)
	}
	e, err := newEnv(root)
	if err != nil {
		t.Fatalf("building the scope environment: %v", err)
	}
	return e
}

// TestTheHermeticScopeDeselectsEveryLadderRow: the whole of the difference between
// `hermetic` and `always-run` is that the thirteen are taken out by name, and the names come
// from the registry so a row added tomorrow is deselected tomorrow.
func TestTheHermeticScopeDeselectsEveryLadderRow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHermeticScopeDeselectsEveryLadderRow")()
	e := testEnv(t)
	units, err := buildHermetic(e, options{})
	if err != nil {
		t.Fatal(err)
	}
	byPkg := map[string][]string{}
	for _, u := range units {
		byPkg[u.Argv[len(u.Argv)-1]] = u.Argv
	}
	for _, row := range e.LadderRow {
		imp := "github.com/sopranoworks/shoka/" + row.Package
		argv, ok := byPkg[imp]
		if !ok {
			t.Errorf("ladder row %s lives in %s, which the hermetic scope does not run at all; "+
				"a scope that silently does less is the failure mode to avoid", row.Row, row.Package)
			continue
		}
		line := strings.Join(argv, " ")
		if !strings.Contains(line, "-skip") || !strings.Contains(line, row.Row) {
			t.Errorf("the hermetic run of %s does not deselect ladder row %s:\n  %s", row.Package, row.Row, line)
		}
	}
	// And a package that holds no row carries no pattern: a plan a reader cannot read is a
	// plan nobody checks before the run.
	for _, u := range units {
		if strings.Contains(strings.Join(u.Argv, " "), "-skip") {
			imp := u.Argv[len(u.Argv)-1]
			holds := false
			for _, row := range e.LadderRow {
				if "github.com/sopranoworks/shoka/"+row.Package == imp {
					holds = true
				}
			}
			if !holds {
				t.Errorf("%s carries a -skip and holds no ladder row", u.Short())
			}
		}
	}
}

// TestAlwaysRunReachesTheThirteenAndSaysSo. The orchestrator is how manifest/always-run.md
// is run, not a change to what it requires.
func TestAlwaysRunReachesTheThirteen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAlwaysRunReachesTheThirteen")()
	e := testEnv(t)
	units, err := buildAlwaysRun(e, options{})
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range e.LadderRow {
		imp := "github.com/sopranoworks/shoka/" + row.Package
		found := false
		for _, u := range units {
			if u.Argv[len(u.Argv)-1] != imp {
				continue
			}
			line := strings.Join(u.Argv, " ")
			if strings.Contains(line, "-skip") {
				t.Errorf("the always-run scope deselects something in %s; it must reach all thirteen", row.Package)
			}
			if strings.Contains(line, "-run") && !strings.Contains(line, row.Row) {
				t.Errorf("the always-run scope's pattern for %s does not select ladder row %s", row.Package, row.Row)
			}
			found = true
		}
		if !found {
			t.Errorf("no unit runs %s, which holds ladder row %s", row.Package, row.Row)
		}
	}
}

// TestInternalLibrariansrcIsNeverABarePackageRun. Its live gates hit the endpoint and four
// of its diagnostics FETCH; manifest/never.md requires a -run, with the pattern quoted.
func TestInternalLibrariansrcIsNeverABarePackageRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInternalLibrariansrcIsNeverABarePackageRun")()
	e := testEnv(t)
	for _, b := range []func(*Env, options) ([]Unit, error){buildHermetic, buildAlwaysRun} {
		units, err := b(e, options{})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range units {
			if u.Argv[len(u.Argv)-1] != "github.com/sopranoworks/shoka/internal/librariansrc" {
				continue
			}
			if !strings.Contains(strings.Join(u.Argv, " "), "-run") {
				t.Fatalf("internal/librariansrc is run bare: %s", strings.Join(u.Argv, " "))
			}
		}
	}
}

// TestTheLadderScopesAreNotReachableWithoutSayingSo.
func TestTheLadderScopesAreNotReachableWithoutSayingSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLadderScopesAreNotReachableWithoutSayingSo")()
	for _, name := range []string{"always-run", "live"} {
		s, ok := scopeByName(name)
		if !ok {
			t.Fatalf("no scope %q", name)
		}
		if s.Ack != "i-understand-this-reaches-a-backend" {
			t.Errorf("scope %q must be asked for by name AND by an acknowledgement flag; got %q", name, s.Ack)
		}
	}
	s, _ := scopeByName("browser")
	if s.Ack != "i-understand-this-runs-docker" {
		t.Errorf("the browser scope must be asked for explicitly; got %q", s.Ack)
	}
	for _, n := range []string{"changed", "hermetic", "libbench"} {
		if s, _ := scopeByName(n); s.Ack != "" {
			t.Errorf("scope %q should not need an acknowledgement", n)
		}
	}
}

// TestTheDerivationsComeFromTheCIScriptsOwnText, so the two cannot drift apart. The script
// is not replaced by this orchestrator: TestTheOrdinarySuiteSelectsEveryLadderRow reads the
// same text, and both would have to be rewritten together.
func TestTheDerivationsComeFromTheCIScriptsOwnText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDerivationsComeFromTheCIScriptsOwnText")()
	root, err := repoRoot()
	if err != nil {
		t.Skip(err)
	}
	ex, err := ciExcluded(root)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"internal/librariansrc": true, "internal/e2e": true}
	for _, e := range ex {
		delete(want, e)
	}
	if len(want) != 0 {
		t.Fatalf("the exclusions read out of the CI script were %v; %v were not among them", ex, want)
	}
	pat, err := libsrcPattern(root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(pat, "^(") || !strings.HasSuffix(pat, ")$") {
		t.Fatalf("the derived pattern is not anchored: %q", pat)
	}
	if strings.Contains(pat, "TestReproSynthesisFiller") {
		t.Fatal("the derivation must honour the script's own LIBSRC_SKIP")
	}
}

// --- §4: the census ----------------------------------------------------------

// TestTheCensusStillFindsTheTwoCeilingsThatMet, and says where their numbers now come from.
//
// WHAT THIS TEST USED TO ASSERT, AND WHY IT CHANGED. It was written on 2026-09-11 as
// TestTheCensusFindsTheTwoFiveSecondCeilings, and it asserted that both sites held FIVE
// SECONDS: tests/live_http_interop_test.go's stop() gave a launched server five before
// killing it, and cmd/shoka/main.go gave srv.Shutdown five of its own. They met, so a subtest
// cost its work plus five seconds whenever a connection did not go idle, and the test still
// passed, so nothing reported it.
//
// Later the same day the pair was root-caused and fixed: net/http will not close a connection
// that has been accepted and has sent no byte until it is more than five seconds old (Issue
// 22682), and the client's own http.Transport routinely leaves exactly one such connection in
// its idle pool. Shoka's five and net/http's five were two different fives that happened to be
// equal, so the shutdown lost the race by the age of that connection — six milliseconds, in
// the run that was captured. The server now closes those connections itself, its budget is
// `server.shutdown_grace` (derived on internal/config's defaultShutdownGrace), and the
// harness's grace is four times the server's rather than equal to it.
//
// So the five seconds are gone and asserting them would pin the defect in place. What
// SURVIVES is the property the test was really for: the census can still FIND that pair, and
// can now say where each number comes from — which is what makes the next one auditable.
func TestTheCensusStillFindsTheTwoCeilingsThatMet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCensusStillFindsTheTwoCeilingsThatMet")()
	root, err := repoRoot()
	if err != nil {
		t.Skip(err)
	}
	rows, err := census(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ file, fn string }{
		{"tests/live_http_interop_test.go", "liveProc.stop"},
		{"cmd/shoka/main.go", "stopGracefully"},
	}
	for _, w := range want {
		var found *censusRow
		for i, r := range rows {
			if r.File == w.file && r.Func == w.fn {
				found = &rows[i]
			}
		}
		if found == nil {
			t.Errorf("the census did not find the wait in %s (%s). If it moved, the census is what "+
				"has to be able to find the next one.", w.file, w.fn)
			continue
		}
		if found.Verdict == classUnclassified {
			t.Errorf("%s:%d (%s) is the pair that cost this tree three directives and it carries no "+
				"derivation", found.File, found.Line, found.Func)
		}
		if found.Source == "literal" {
			t.Errorf("%s:%d (%s) states its own number again. Both halves of this pair are now "+
				"derived from ONE constant — a promise and the check on it must not be the same "+
				"literal written twice, which is what made the original defect invisible",
				found.File, found.Line, found.Func)
		}
	}
	var waits, launches int
	for _, r := range rows {
		switch r.Class {
		case "wait":
			waits++
		case "launch":
			launches++
		}
	}
	if waits == 0 || launches == 0 {
		t.Fatalf("the census found %d waits and %d launches; it is meant to find both", waits, launches)
	}
}

// TestTheCensusReadsOnlyDurationsTheSourceStates: a duration computed at run time is not a
// number this can attribute, and it must say so rather than guess.
func TestTheCensusReadsOnlyDurationsTheSourceStates(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCensusReadsOnlyDurationsTheSourceStates")()
	root, err := repoRoot()
	if err != nil {
		t.Skip(err)
	}
	rows, err := census(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.HasDur && r.Duration <= 0 {
			t.Errorf("%s:%d claims a duration of %s", r.File, r.Line, r.Duration)
		}
	}
}

// --- §4: every launch in the tree is bounded, or says why it is not ----------

// TestEveryLaunchInTheTreeIsBoundedOrSaysWhyNot is the pin under the change that gave every
// launch site in this repository a deadline.
//
// Before it, fourteen sites reaped a child with cmd.Wait() or CombinedOutput() and no
// context at all. A child that hung hung the test, and the only thing that ever ended the run
// was `go test -timeout` — thirty minutes later, reported as a timeout of the whole package
// with no line naming which launch was waiting. tests/startup_failfast_test.go was the worst
// of them: its whole subject is that the server EXITS, and it waited for that exit with
// nothing bounding the wait.
//
// The rule is not "no exec.Command" — four launches in this tree are deliberately
// context-free, because what bounds them is something else (a supervisor's own deadline, a
// kernel rlimit, a stop() with a ceiling). The rule is that a launch without a context SAYS
// SO, in the lines above it, in words. An unbounded launch nobody argued for is what this
// fails on.
func TestEveryLaunchInTheTreeIsBoundedOrSaysWhyNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryLaunchInTheTreeIsBoundedOrSaysWhyNot")()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no git worktree here: %v", err)
	}
	rows, err := census(root)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	launches, bare := 0, 0
	for _, r := range rows {
		if r.Class != "launch" {
			continue
		}
		launches++
		if r.Call != "exec.Command" {
			continue
		}
		bare++
		src, rerr := os.ReadFile(filepath.Join(root, r.File))
		if rerr != nil {
			t.Fatalf("%s: %v", r.File, rerr)
		}
		lines := strings.Split(string(src), "\n")
		from := r.Line - 12
		if from < 0 {
			from = 0
		}
		if r.Line > len(lines) {
			t.Fatalf("%s:%d is past the end of the file; the census and the tree disagree", r.File, r.Line)
		}
		above := strings.Join(lines[from:r.Line-1], "\n")
		if !strings.Contains(above, "NO CONTEXT") && !strings.Contains(above, "NOT given a context") {
			t.Errorf("%s:%d (%s) launches a process with exec.Command and no context, and the twelve "+
				"lines above it do not say what bounds it instead. Either give it a deadline or write "+
				"down what already ends it — an unargued unbounded launch is how a test became a "+
				"thirty-minute timeout with nothing named.", r.File, r.Line, r.Func)
		}
	}
	if launches < 20 {
		t.Fatalf("the census found only %d launch sites in this tree; it found thirty-six when this "+
			"test was written, so a count this low means the walker broke rather than that the tree "+
			"shrank", launches)
	}
	t.Logf("launch sites: %d, of which %d carry no context and each says why", launches, bare)
}

// --- §3: a module file selects both modules ----------------------------------

// TestAModuleFileSelectsBothModulesWholeScopes pins the rule that replaced "a go.mod change
// resolves to no unit". The plan used to say that honestly, and it was wrong: a dependency
// change touches every package that compiles against the dependency.
func TestAModuleFileSelectsBothModulesWholeScopes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAModuleFileSelectsBothModulesWholeScopes")()
	for _, f := range []string{"go.mod", "go.sum", "pkg/go.mod", "pkg/go.sum", "go.work", "go.work.sum"} {
		mods, why := modulesSelectedBy([]string{f})
		if !mods["root"] || !mods["pkg"] {
			t.Errorf("%s selected %v; under go.work the two modules share one build list, so a "+
				"module file selects both", f, mods)
		}
		if !strings.Contains(why, f) {
			t.Errorf("the note for %s does not name the file that caused the selection: %q", f, why)
		}
	}
	// And a path that is not a module file selects nothing, so the ordinary derivation stands.
	if mods, _ := modulesSelectedBy([]string{"internal/storage/store.go", "pkg/README.md"}); len(mods) != 0 {
		t.Errorf("ordinary paths selected whole modules: %v", mods)
	}
}

// --- §2: a scope whose units are commands ------------------------------------

// TestTheGatesScopeIsAlwaysRunSectionOne pins that manifest/always-run.md §1 is orchestrated
// rather than run by hand beside the orchestrated part.
func TestTheGatesScopeIsAlwaysRunSectionOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheGatesScopeIsAlwaysRunSectionOne")()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no git worktree here: %v", err)
	}
	e, err := newEnv(root)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}
	units, err := buildGates(e, options{})
	if err != nil {
		t.Fatalf("buildGates: %v", err)
	}
	want := []string{"go build ./...", "go build -C pkg ./...", "go vet ./...", "go vet -C pkg ./..."}
	got := map[string]bool{}
	for _, u := range units {
		got[strings.Join(u.Argv, " ")] = true
		if !u.IsCommand() {
			t.Errorf("%s is not a command unit; the gates scope runs commands and compiles nothing", u.Name)
		}
	}
	for _, w := range want {
		if !got[w] {
			t.Errorf("the gates scope does not run %q, which manifest/always-run.md §1 requires", w)
		}
	}
	// The format gate is here whenever the tree has a changed .go file, and it must turn
	// gofmt's OUTPUT into a status: `gofmt -l` exits zero while listing files.
	var fmtUnit *Unit
	for i := range units {
		if strings.Contains(units[i].Name, "gofmt") {
			fmtUnit = &units[i]
		}
	}
	if fmtUnit == nil {
		t.Skip("this working tree changes no .go file, so there is no format unit to check")
	}
	if !strings.Contains(strings.Join(fmtUnit.Argv, " "), "exit 1") {
		t.Errorf("the format unit does not turn gofmt's output into a non-zero status; `gofmt -l` "+
			"exits zero while listing files, so without that this unit would pass over a dirty tree.\n%v",
			fmtUnit.Argv)
	}
}

// TestACommandUnitIsNotHandedToTheCompiler pins that prepare() does not try to pre-build a
// unit whose argv is a command: `go test -exec=/bin/true <last word of the argv>` would
// compile whatever that word happened to be.
func TestACommandUnitIsNotHandedToTheCompiler(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestACommandUnitIsNotHandedToTheCompiler")()
	u := cmdUnit("gates:go vet ./...", t.TempDir(), []string{"go", "vet", "./..."})
	if !u.IsCommand() || u.Package != "" {
		t.Fatalf("a command unit must carry no package: %+v", u)
	}
	var out strings.Builder
	if d := prepare([]Unit{u}, t.TempDir(), &out, options{}, Bound{}); d != 0 {
		t.Errorf("prepare spent %s on a scope with nothing to compile", d)
	}
	if !strings.Contains(out.String(), "nothing to compile") {
		t.Errorf("prepare did not say that it compiled nothing: %q", out.String())
	}
}

// --- §4b: the haystack scope is the manifest's four --------------------------

func TestTheHaystackScopeIsTheManifestsFourAndRefusesIfOneIsGone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHaystackScopeIsTheManifestsFourAndRefusesIfOneIsGone")()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no git worktree here: %v", err)
	}
	e, err := newEnv(root)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}
	units, err := buildHaystack(e, options{})
	if err != nil {
		t.Fatalf("buildHaystack: %v", err)
	}
	if len(units) != 1 {
		t.Fatalf("want one unit, got %d", len(units))
	}
	argv := strings.Join(units[0].Argv, " ")
	for _, n := range haystackDiags {
		if !strings.Contains(argv, n) {
			t.Errorf("the haystack unit does not select %s, which manifest/always-run.md §4b names", n)
		}
	}
	// It is behind an acknowledgement of its own, and that is the point of it existing.
	sc, ok := scopeByName("haystack")
	if !ok || sc.Ack != "i-understand-this-fetches" {
		t.Errorf("the haystack scope must be behind -i-understand-this-fetches; it is %q", sc.Ack)
	}
}

// --- the diag scope: a diagnostic is named, and only a diagnostic ------------

func TestTheDiagScopeRunsTheNamedDiagnosticsAndRefusesWhatItCannotVouchFor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDiagScopeRunsTheNamedDiagnosticsAndRefusesWhatItCannotVouchFor")()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no git worktree here: %v", err)
	}
	e, err := newEnv(root)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}
	sc, ok := scopeByName("diag")
	if !ok || sc.Ack != "i-understand-this-reaches-a-backend" {
		t.Fatalf("the diag scope must exist and sit behind the backend acknowledgement; it is %q", sc.Ack)
	}
	if scopeIsHermetic("diag") {
		t.Errorf("the diag scope reaches a backend; it must not be marked hermetic")
	}

	units, err := buildDiag(e, options{diag: "TestDiagRankersOnDatasets, TestDiagDScatter"})
	if err != nil {
		t.Fatalf("buildDiag: %v", err)
	}
	if len(units) != 1 {
		t.Fatalf("want one unit, got %d", len(units))
	}
	argv := strings.Join(units[0].Argv, " ")
	if !strings.Contains(argv, "-run ^(TestDiagDScatter|TestDiagRankersOnDatasets)$") || !strings.Contains(argv, "-count=1") {
		t.Errorf("the unit does not run exactly the two named diagnostics once: %s", argv)
	}

	for name, diag := range map[string]string{
		"none named":                 "",
		"not a diagnostic by name":   "TestTheHaystackScopeIsTheManifestsFourAndRefusesIfOneIsGone",
		"does not exist":             "TestDiagThereIsNoSuchThing",
		"one good, one that is not":  "TestDiagDScatter,TestDiagThereIsNoSuchThing",
		"a ladder row, not a diag":   "TestLibrarianGate_ProductionPath",
		"a pattern, not a name":      "TestDiag.*",
		"a name with an alternation": "TestDiagDScatter|TestDiagQwenWire",
	} {
		if _, err := buildDiag(e, options{diag: diag}); err == nil {
			t.Errorf("%s: buildDiag(%q) did not refuse", name, diag)
		}
	}
}

// --- the tally: a fixture inside an asserted block is not the work -----------

// TestAFixtureInsideAnAssertedBlockIsNotCountedAsWork is the arithmetic §0 of the
// instrumentation directive forces. Every test now opens an assert span at the top of its
// function, so a fixture the same test names sits INSIDE that span. Summing by kind would
// count it twice — once as `real` and once in the attribution — and `real` would grow by the
// part of the run that is not the work.
func TestAFixtureInsideAnAssertedBlockIsNotCountedAsWork(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFixtureInsideAnAssertedBlockIsNotCountedAsWork")()
	const ms = int64(time.Millisecond)
	u := UnitRecord{Spans: []testspan.Span{
		// assert [0,100ms]
		{Test: "TestX", Kind: testspan.Assert, Name: "the claim", NS: 100 * ms, UnixNS: 100 * ms},
		// fixture [10,40ms] and teardown [80,95ms], both inside it
		{Test: "TestX", Kind: testspan.Fixture, Name: "corpus", NS: 30 * ms, UnixNS: 40 * ms},
		{Test: "TestX", Kind: testspan.Teardown, Name: "server stop", NS: 15 * ms, UnixNS: 95 * ms},
	}}
	u.tally()
	if want := 100 * ms; u.AssertNS != want {
		t.Errorf("assert = %d, want %d", u.AssertNS, want)
	}
	if want := 55 * ms; u.RealNS != want {
		t.Errorf("real = %d, want %d (the asserted block less the fixture and the teardown it holds)",
			u.RealNS, want)
	}
	if u.FixtureNS != 30*ms || u.TeardownNS != 15*ms {
		t.Errorf("the attribution lost the parts: fixture=%d teardown=%d", u.FixtureNS, u.TeardownNS)
	}
}

// TestASubtestsAssertedBlockIsNotCountedTwice: the mechanical span at the top of a function
// contains the hand-written spans inside its subtests. The outer one counts; the inner ones
// are the same time seen again.
func TestASubtestsAssertedBlockIsNotCountedTwice(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASubtestsAssertedBlockIsNotCountedTwice")()
	const ms = int64(time.Millisecond)
	u := UnitRecord{Spans: []testspan.Span{
		{Test: "TestX", Kind: testspan.Assert, Name: "whole function", NS: 100 * ms, UnixNS: 100 * ms},
		{Test: "TestX/cell_one", Kind: testspan.Assert, Name: "a cell", NS: 30 * ms, UnixNS: 40 * ms},
		{Test: "TestX/cell_two", Kind: testspan.Assert, Name: "another cell", NS: 20 * ms, UnixNS: 90 * ms},
	}}
	u.tally()
	if want := 100 * ms; u.RealNS != want {
		t.Errorf("real = %d, want %d — the outer block already holds both cells", u.RealNS, want)
	}
}

// TestTwoParallelTestsDoNotNestInEachOther: containment in time is not enough, because
// parallel tests overlap. The Go test tree's own naming decides parentage.
func TestTwoParallelTestsDoNotNestInEachOther(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTwoParallelTestsDoNotNestInEachOther")()
	const ms = int64(time.Millisecond)
	u := UnitRecord{Spans: []testspan.Span{
		// TestB's fixture sits entirely inside TestA's assert span, in wall-clock time.
		{Test: "TestA", Kind: testspan.Assert, Name: "a", NS: 100 * ms, UnixNS: 100 * ms},
		{Test: "TestB", Kind: testspan.Fixture, Name: "b's corpus", NS: 20 * ms, UnixNS: 50 * ms},
	}}
	u.tally()
	if want := 100 * ms; u.RealNS != want {
		t.Errorf("real = %d, want %d — TestB's fixture is not inside TestA's claim, it merely "+
			"overlapped it", u.RealNS, want)
	}
	if u.NestedNS != 0 {
		t.Errorf("nested = %d, want 0", u.NestedNS)
	}
}

// --- a cached unit is not a measurement --------------------------------------

// TestAUnitAnsweredFromTheBuildCacheIsNotAPass is the pin under the -count=1 that every go
// test unit now carries.
//
// The hermetic scope's first run on 2026-09-11 reported `pkg/mcpserve  wall 211ms`. That
// package's tests take 15.5 s; what took 211 ms was `go test` reading its own cache and
// replaying the stored output, which includes the `ok … (cached)` line and every one of the
// package's test results. It passed, it contributed a figure, and nothing said it had not
// run. Measured the same day: 15.89 s uncached, 0.06 s cached, 15.75 s with -count=1.
func TestAUnitAnsweredFromTheBuildCacheIsNotAPass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAUnitAnsweredFromTheBuildCacheIsNotAPass")()
	e := &Env{Root: t.TempDir()}
	u := goTestUnit(e, "root", "example.com/x", nil, "")
	if !strings.Contains(strings.Join(u.Argv, " "), "-count=1") {
		t.Errorf("a go test unit must carry -count=1 or its wall clock can be a cache lookup: %v", u.Argv)
	}
	// And if one ever arrives cached anyway, it is an outcome of its own and not a pass.
	c := newCollector(nil)
	c.event(testEvent{Action: "output", Package: "x", Output: "ok  \tx\t(cached)\n"})
	if !c.cached {
		t.Fatal("the collector did not notice `(cached)` in the unit's own output")
	}
	ur := UnitRecord{ExitCode: 0, Cached: true}
	ur.classify()
	if ur.Outcome != "cached" {
		t.Errorf("a cached unit classified as %q; it must not be a pass", ur.Outcome)
	}
	r := Record{Units: []UnitRecord{ur}}
	if code := r.exitCode(); code == 0 {
		t.Errorf("a run holding a cached unit exited %d; nothing ran and a figure was about to be "+
			"quoted for it", code)
	}
}

// --- repetition ---------------------------------------------------------------

// TestADeclaredCoreRepeatsInProcessAndAnUndeclaredOneRepeatsTheProcess is the whole of §3's
// first claim: -count N means two different things and which one a package gets is decided
// by what its tests declared, not by the orchestrator.
func TestADeclaredCoreRepeatsInProcessAndAnUndeclaredOneRepeatsTheProcess(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADeclaredCoreRepeatsInProcessAndAnUndeclaredOneRepeatsTheProcess")()
	e := testEnv(t)
	const declared = "github.com/sopranoworks/shoka/internal/storage/filelock"
	const silent = "github.com/sopranoworks/shoka/internal/version"
	units := []Unit{
		goTestUnit(e, "root", declared, nil, ""),
		goTestUnit(e, "root", silent, nil, ""),
		cmdUnit("gates:go vet ./...", e.Root, []string{"go", "vet", "./..."}),
	}
	out, err := assignRepetition(e, units, options{count: 30})
	if err != nil {
		t.Fatalf("assigning repetition: %v", err)
	}
	if out[0].RepeatKind != "core" || len(out[0].CoreTests) == 0 {
		t.Fatalf("%s declares repeatable cores and got kind %q with %d names: a declaration the planner "+
			"does not read is not a declaration", declared, out[0].RepeatKind, len(out[0].CoreTests))
	}
	if out[1].RepeatKind != "process" {
		t.Errorf("%s declares nothing and got kind %q: the default is that nothing was promised, and a "+
			"package that promised nothing has its PROCESS repeated", silent, out[1].RepeatKind)
	}
	if out[2].RepeatKind != "process" {
		t.Errorf("a command unit got kind %q: there is no test in it to declare anything", out[2].RepeatKind)
	}
	if out[0].Iterations() != 1 {
		t.Errorf("a core-repeated unit runs its argv %d times, want exactly 1: the repetition is inside the "+
			"process and paying for the preparation thirty times is the thing this avoids", out[0].Iterations())
	}
	if out[1].Iterations() != 30 {
		t.Errorf("a process-repeated unit runs its argv %d times, want 30", out[1].Iterations())
	}
	// And -count=1 is still on every one of them, whichever kind they got.
	for _, u := range out[:2] {
		if !strings.Contains(strings.Join(u.Argv, " "), "-count=1") {
			t.Errorf("%s lost -count=1: the cache defence is not weakened by repetition and never was the "+
				"same thing as it", u.Short())
		}
		if strings.Contains(strings.Join(u.Argv, " "), "-count=30") {
			t.Errorf("%s was handed -count=30. Repetition never goes to go test that way: that is the "+
				"repetition manifest/always-run.md §2 asks for, spent on repeating preparation", u.Short())
		}
	}
}

// TestCountOneChangesNothing: the facility must be invisible to a run that did not ask for it.
func TestCountOneChangesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCountOneChangesNothing")()
	e := testEnv(t)
	units := []Unit{goTestUnit(e, "root", "github.com/sopranoworks/shoka/internal/storage/filelock", nil, "")}
	out, err := assignRepetition(e, units, options{count: 1})
	if err != nil {
		t.Fatal(err)
	}
	if out[0].Repeat != 0 || out[0].RepeatKind != "" || out[0].Iterations() != 1 {
		t.Errorf("-count 1 gave repeat=%d kind=%q iterations=%d, want an untouched unit",
			out[0].Repeat, out[0].RepeatKind, out[0].Iterations())
	}
}

// TestAProcessRepeatedUnitsDeadlineIsPerIterationAndACoresIsScaled is §3's deadline question,
// decided and pinned. A unit repeated thirty times under a deadline derived from ONE run is a
// unit killed for succeeding — unless the thirty are thirty separate processes, in which case
// the deadline is per iteration and means exactly what it was derived to mean.
func TestAProcessRepeatedUnitsDeadlineIsPerIterationAndACoresIsScaled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAProcessRepeatedUnitsDeadlineIsPerIterationAndACoresIsScaled")()
	base := map[string]int64{"root:x": int64(time.Minute)}
	o := options{count: 30, factor: 4, unitDeadline: 10 * time.Minute}
	proc := Unit{Name: "root:x", Package: "x", Repeat: 30, RepeatKind: "process"}
	core := Unit{Name: "root:x", Package: "x", Repeat: 30, RepeatKind: "core"}
	once := Unit{Name: "root:x", Package: "x"}

	d1, from1 := deadlineFor(once, base, o)
	d2, from2 := deadlineFor(proc, base, o)
	d3, from3 := deadlineFor(core, base, o)
	if d2 != d1 {
		t.Errorf("a process-repeated unit's deadline is %s against %s for one run: it is PER ITERATION, "+
			"and each iteration does exactly the work the figure was derived from", d2, d1)
	}
	if !strings.Contains(from2, "PER ITERATION") {
		t.Errorf("the plan does not say the deadline is per iteration: %q", from2)
	}
	if d3 != d1*30 {
		t.Errorf("a core-repeated unit's deadline is %s against %s: it is ONE process doing thirty times the "+
			"work, so leaving the deadline where it was would kill a unit for succeeding", d3, d1*30)
	}
	if !strings.Contains(from3, "x 30") || !strings.Contains(from1, "derived") {
		t.Errorf("the scaling is not traceable in the plan: %q / %q", from3, from1)
	}
}

// TestTheRecordSaysHowManyOfHowManyFailed. "Failed 1 of 30" and "failed 30 of 30" are
// different facts — a flake and a break — and the record could express neither before this.
func TestTheRecordSaysHowManyOfHowManyFailed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRecordSaysHowManyOfHowManyFailed")()
	u := UnitRecord{
		Name: "root:x", Short: "x", Repeat: 30, RepeatKind: "process", Iterations: 30, Failed: 1,
		ExitCode: 1,
		Tests: []TestRecord{
			{Name: "TestFlaky", Action: "fail", Ran: 30, FailedIn: 1, FirstFailedAt: 17},
			{Name: "TestSolid", Action: "pass", Ran: 30},
		},
	}
	u.classify()
	if u.Outcome != "fail" {
		t.Fatalf("outcome = %q, want fail: one red iteration makes the unit red", u.Outcome)
	}
	for _, want := range []string{"1 of 30", "TestFlaky failed 1 of 30", "first at 17"} {
		if !strings.Contains(u.Detail, want) {
			t.Errorf("the detail does not carry %q: %q", want, u.Detail)
		}
	}
	if strings.Contains(u.Detail, "TestSolid") {
		t.Errorf("a test that passed every iteration is named in the failure detail: %q", u.Detail)
	}
}

// TestACoreThatPassesOnceAndThenFailsIsReportedAsAWrongDeclaration is §2's last item. A
// declaration the orchestrator believes can be WRONG, and the signal is exact: a block that
// leaves state behind passes its first iteration and fails a later one. That is not a flake
// and must not be reported as one.
func TestACoreThatPassesOnceAndThenFailsIsReportedAsAWrongDeclaration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestACoreThatPassesOnceAndThenFailsIsReportedAsAWrongDeclaration")()
	const ms = int64(time.Millisecond)
	u := UnitRecord{Repeat: 3, RepeatKind: "core", Iterations: 1, Spans: []testspan.Span{
		{Test: "TestLeaky", Kind: testspan.Assert, Name: "a core", NS: ms, UnixNS: 10 * ms, Iter: 1, Iters: 3},
		{Test: "TestLeaky", Kind: testspan.Assert, Name: "a core", NS: ms, UnixNS: 20 * ms, Iter: 2, Iters: 3,
			Note: "failed on iteration 2 of 3"},
		{Test: "TestLeaky", Kind: testspan.Assert, Name: "a core", NS: ms, UnixNS: 30 * ms, Iter: 3, Iters: 3,
			Note: "failed on iteration 3 of 3"},
	}}
	u.tally()
	if len(u.Cores) != 1 {
		t.Fatalf("the record holds %d declared cores, want 1", len(u.Cores))
	}
	c := u.Cores[0]
	if c.Ran != 3 || c.Failed != 2 || c.FirstFailedAt != 2 {
		t.Fatalf("core = ran %d, failed %d, first at %d; want 3, 2 and 2", c.Ran, c.Failed, c.FirstFailedAt)
	}
	u.ExitCode = 1
	u.classify()
	if !strings.Contains(u.Detail, "DECLARATION IS SUSPECT") {
		t.Errorf("a core that passed once and then failed is reported as %q. It is a block that leaves state "+
			"behind — a wrong declaration, not a flake — and the two must not read the same", u.Detail)
	}
}

// TestRepetitionIsAimedFromThePreviousRecord is §4: the record already names what failed, so
// repeating what failed reads that. No heuristic decides which tests look flaky.
func TestRepetitionIsAimedFromThePreviousRecord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRepetitionIsAimedFromThePreviousRecord")()
	e := testEnv(t)
	a := goTestUnit(e, "root", "github.com/sopranoworks/shoka/internal/notify", nil, "")
	b := goTestUnit(e, "root", "github.com/sopranoworks/shoka/internal/version", nil, "")
	prev := &Record{Units: []UnitRecord{
		{Name: a.Name, Outcome: "fail", Tests: []TestRecord{
			{Name: "TestOne", Action: "fail"}, {Name: "TestTwo/sub", Action: "fail"}, {Name: "TestThree", Action: "pass"},
		}},
		{Name: b.Name, Outcome: "pass"},
	}}
	kept, notes, err := narrowToFailed([]Unit{a, b}, prev)
	if err != nil {
		t.Fatalf("narrowing to what failed: %v", err)
	}
	if len(kept) != 1 || kept[0].Name != a.Name {
		t.Fatalf("kept %d units, want only the one that did not pass", len(kept))
	}
	argv := strings.Join(kept[0].Argv, " ")
	if !strings.Contains(argv, "-run ^(TestOne|TestTwo)$") {
		t.Errorf("argv = %q; want it narrowed to the tests that failed, with a subtest selected by its "+
			"parent's name because that is what go test -run takes", argv)
	}
	if len(notes) == 0 || !strings.Contains(notes[0], "TestOne") {
		t.Errorf("the plan does not say what it narrowed to: %v", notes)
	}
	// And a record in which everything passed is a refusal, not an empty run.
	if _, _, err := narrowToFailed([]Unit{a, b}, &Record{Units: []UnitRecord{{Name: a.Name, Outcome: "pass"}}}); err == nil {
		t.Error("a record with nothing failing was accepted; a run that would run nothing is a refusal")
	}
}

// TestEveryTestOfEveryConcurrentPackageIsDeclaredOrNamed is §2's coverage, as a test rather
// than as a paragraph. The set is derived from the code — a package whose non-test sources
// hold a goroutine, a channel, a mutex or an atomic — and a test of one of those packages
// that nobody classified is the failure mode this exists to catch.
func TestEveryTestOfEveryConcurrentPackageIsDeclaredOrNamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryTestOfEveryConcurrentPackageIsDeclaredOrNamed")()
	e := testEnv(t)
	cov, err := repeatCoverage(e)
	if err != nil {
		t.Fatalf("classifying the concurrent set: %v", err)
	}
	counts := map[string]int{}
	total, declaredPkgs := 0, 0
	var open []string
	for _, p := range cov {
		hasDeclared := false
		for _, tc := range p.Tests {
			counts[tc.Class]++
			total++
			if tc.Class == classOpen {
				open = append(open, tc.Package+"."+tc.Test)
			}
			if tc.Class == classDeclared {
				hasDeclared = true
			}
			if tc.Class != classDeclared && tc.Reason == "" {
				t.Errorf("%s.%s is classified %q with no reason. Every test in this set is declared or is "+
					"NAMED AS NOT REPEATABLE WITH ITS REASON", tc.Package, tc.Test, tc.Class)
			}
		}
		if hasDeclared {
			declaredPkgs++
		}
	}
	if len(open) > 0 {
		t.Errorf("%d test(s) in the concurrent set were left unexamined: %s. A package in this set that "+
			"nobody looked at is the failure mode, which is why this is a test and not a paragraph",
			len(open), strings.Join(open, ", "))
	}
	if counts[classDeclared] == 0 {
		t.Error("nothing in either module declares a repeatable core. A mechanism nothing uses has not been shown to work")
	}
	if len(cov) < 20 || total < 1000 {
		t.Errorf("the concurrent set is %d packages and %d tests, which is too small to be this repository's: "+
			"the derivation is broken and would pass a tree it never looked at", len(cov), total)
	}
	t.Logf("concurrent set: %d packages, %d tests — %d declared (in %d packages), %d not repeatable on the "+
		"evidence, %d reaching no concurrent code, %d named by hand, %d unexamined",
		len(cov), total, counts[classDeclared], declaredPkgs, counts[classState], counts[classNoReach],
		counts[classNamed], counts[classOpen])
}

// TestADeclarationIsWhatTheTestSaysAndNothingElse: the classifier must not promote a test to
// repeatable because it looks harmless, and must not demote one that said so.
func TestADeclarationIsWhatTheTestSaysAndNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADeclarationIsWhatTheTestSaysAndNothingElse")()
	bodies := map[string]string{}
	conc := map[string]bool{"exercise": true}
	pure := "\n\tif add(1, 2) != 3 {\n\t\tt.Fatal(\"no\")\n\t}\n"
	if class, _ := classifyTest(pure, bodies, conc); class == classDeclared {
		t.Error("a test that said nothing was classified as declared. The default is NOT repeatable: a test " +
			"that has said nothing has promised nothing, and repeating it on a guess is how a flake becomes " +
			"a false red")
	}
	said := "\n\ttestspan.Repeatable(t, \"x\", func() {\n\t\tdefer close(ch)\n\t})\n"
	if class, _ := classifyTest(said, bodies, conc); class != classDeclared {
		t.Errorf("a test that declared its core was classified %q. The test says and the orchestrator "+
			"believes it — including over evidence the classifier would otherwise read as state", class)
	}
}

// TestTheRepeatableScopeOpensNoPathToTheLadderOrTheBrowser: a new scope must not become a
// way to reach what the acknowledgements guard. The ladder rows are deselected here as they
// are in `hermetic`, and internal/e2e is refused outright whatever it declares.
func TestTheRepeatableScopeOpensNoPathToTheLadderOrTheBrowser(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRepeatableScopeOpensNoPathToTheLadderOrTheBrowser")()
	e := testEnv(t)
	units, err := buildRepeatable(e, options{})
	if err != nil {
		t.Fatalf("the repeatable scope refused: %v", err)
	}
	rows := ladderNames(e)
	for _, u := range units {
		if strings.Contains(u.Name, "internal/e2e") {
			t.Errorf("%s is in the repeatable scope. The browser suite is behind "+
				"-i-understand-this-runs-docker and no other scope may reach it", u.Name)
		}
		argv := strings.Join(u.Argv, " ")
		for _, row := range rows {
			if strings.Contains(argv, "-run") && strings.Contains(argv, row) &&
				!strings.Contains(argvAfter(u.Argv, "-skip"), row) {
				t.Errorf("%s selects the ladder row %s. The thirteen reach a real endpoint and are asked "+
					"for by name, never reached by a scope that asks for no acknowledgement", u.Short(), row)
			}
		}
	}
	sc, ok := scopeByName("repeatable")
	if !ok || sc.Ack != "" {
		t.Errorf("the repeatable scope's acknowledgement is %q: it runs no endpoint and needs none, and it "+
			"must not be given one by accident either", sc.Ack)
	}
}

func argvAfter(argv []string, flag string) string {
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

// EVERY WAIT IN THE TREE IS DERIVED OR CONFIGURED, AND THE ZERO IS THE DELIVERABLE.
//
// The 2026-09-11 census counted 450 non-diagnostic wait sites and ZERO carrying a
// derivation. Two of them were reached routinely and cost a named test five seconds every
// time a connection did not go idle, and three directives attributed the resulting ten-second
// swings to competing load, a CPU governor, -count, -race and a cold cache. A number nobody
// can audit is a number nobody notices when it fires.
//
// So the question is asked of the SET and not of an example: every site the census reports
// carries a classification, and UNCLASSIFIED is a failing state rather than a default. The
// classification is a word in a comment beside the number — because the only thing guaranteed
// to be next to a number is a comment, and because the reader who needs the derivation is the
// one reading the number.
func TestEveryWaitInTheTreeIsDerivedOrConfigured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryWaitInTheTreeIsDerivedOrConfigured")()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	rows, err := census(root)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	counts := map[string]int{}
	var open []string
	waits := 0
	for _, r := range rows {
		if r.Class == "launch" {
			continue
		}
		waits++
		counts[r.Verdict]++
		if r.Verdict == classUnclassified {
			open = append(open, fmt.Sprintf("%s:%d %s(%s)", r.File, r.Line, r.Call, r.Source))
		}
	}
	if waits == 0 {
		t.Fatalf("the census found no wait sites at all, which means it stopped reading the tree")
	}
	if len(open) > 0 {
		if len(open) > 20 {
			open = append(open[:20], fmt.Sprintf("… and %d more", len(open)-20))
		}
		t.Errorf("%d of %d wait sites carry no derivation:\n  %s\n\n"+
			"Every wait gets one of three outcomes: DERIVED (the number follows from something "+
			"measurable, said beside it), CONFIGURED (an operator's choice, with a key and an "+
			"argued default), or REMOVED (nothing derives it and nothing needs it, so it goes). "+
			"Write the marker in a comment at the site, on the constant the duration resolves "+
			"to, in the enclosing function's doc comment, or in the file's leading comment — "+
			"`shoka-test census -unclassified` lists what is left.",
			len(open), waits, strings.Join(open, "\n  "))
	}
	t.Logf("%d wait sites: %d DERIVED, %d CONFIGURED, %d UNCLASSIFIED",
		waits, counts[classDerived], counts[classConfigured], counts[classUnclassified])
}

// A DERIVATION IS NOT AN ASSERTION, AND THE CENSUS MUST NOT BE SATISFIABLE BY A WORD.
//
// The marker is a word in a comment, so the obvious way to defeat this whole mechanism is to
// write the word and no derivation. Nothing a scanner can do makes a sentence true. What it
// CAN do is refuse a marker that carries nothing: a classification whose quoted line is the
// bare word is a marker somebody pasted, not a reason somebody wrote.
func TestADerivationSaysSomethingAndNotJustTheWord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADerivationSaysSomethingAndNotJustTheWord")()
	root, err := repoRoot()
	if err != nil {
		t.Fatalf("repo root: %v", err)
	}
	rows, err := census(root)
	if err != nil {
		t.Fatalf("census: %v", err)
	}
	for _, r := range rows {
		if r.Class == "launch" || r.Verdict == classUnclassified {
			continue
		}
		rest := strings.TrimSpace(strings.TrimPrefix(r.Because, r.Verdict))
		rest = strings.TrimLeft(rest, ":—-, ")
		if len(rest) < 12 {
			t.Errorf("%s:%d is marked %s by a comment that says nothing after the word: %q",
				r.File, r.Line, r.Verdict, r.Because)
		}
	}
}

func TestMemorySummary_ReportsTheFirstAndLastThirdAndNeverZeroForUnmeasured(t *testing.T) {
	const mib = 1 << 20
	var at []Attempt
	for i := 0; i < 30; i++ {
		at = append(at, Attempt{PeakBytes: uint64(100+i) * mib})
	}
	got := memorySummary(at)
	for _, want := range []string{"peak 129 MiB over 30 scopes", "first 10 max 109 MiB", "last 10 max 129 MiB"} {
		if !strings.Contains(got, want) {
			t.Errorf("memorySummary = %q, want it to contain %q", got, want)
		}
	}
	if got := memorySummary([]Attempt{{}, {}}); got != "" {
		t.Errorf("attempts that were not measured must summarise to nothing, got %q", got)
	}
	if got := memorySummary([]Attempt{{PeakBytes: 8 * mib, OOMKills: 2}}); !strings.Contains(got, "2 OOM kills") {
		t.Errorf("an OOM kill at the bound must be reported, got %q", got)
	}
}

func TestDeriveMemMax_IsAvailableLessAQuarterOfTheMachine(t *testing.T) {
	m := parseMeminfo("MemTotal:       32000000 kB\nMemFree: 1 kB\nMemAvailable:   20000000 kB\n")
	got, why, err := deriveMemMax(m)
	if err != nil {
		t.Fatal(err)
	}
	if want := uint64(20000000-8000000) << 10; got != want {
		t.Errorf("deriveMemMax = %d, want %d (MemAvailable less a quarter of MemTotal)", got, want)
	}
	if !strings.Contains(why, "MemAvailable") || !strings.Contains(why, "quarter") {
		t.Errorf("the derivation must say what it came from, got %q", why)
	}
}

func TestDeriveMemMax_RefusesWhenNothingIsLeftOrUnreadable(t *testing.T) {
	for name, m := range map[string]meminfo{
		"unreadable":                   {},
		"available at the headroom":    {totalKiB: 1000, availKiB: 250},
		"available below the headroom": {totalKiB: 1000, availKiB: 100},
	} {
		if _, _, err := deriveMemMax(m); err == nil {
			t.Errorf("%s: want a refusal, got a bound", name)
		}
	}
}

func TestResolveBound_NeverReturnsAnUnboundedRunWithoutBeingTold(t *testing.T) {
	var sink bytes.Buffer
	// -cgroup=off without the acknowledgement is a refusal.
	if _, err := resolveBound(options{cgroup: "off", unitDeadline: time.Minute}, &sink); err == nil {
		t.Fatal("-cgroup=off with no acknowledgement must refuse")
	}
	// A value that is none of auto|on|off is a refusal, not a silent fall-through to unbounded.
	if _, err := resolveBound(options{cgroup: "maybe", unitDeadline: time.Minute}, &sink); err == nil {
		t.Fatal("an unknown -cgroup value must refuse")
	}
	// With the acknowledgement the run is unbounded and the record SAYS so.
	b, err := resolveBound(options{cgroup: "off", ackUnbounded: true, unitDeadline: time.Minute}, &sink)
	if err != nil || b.Cgroup || b.Why == "" {
		t.Fatalf("acknowledged off: bound %+v err %v; want unbounded with a stated reason", b, err)
	}
}

func TestResolveBound_RefusesWhenNoScopeCanBeObtained(t *testing.T) {
	saved := probeCgroup
	defer func() { probeCgroup = saved }()
	probeCgroup = func() error { return errors.New("no delegation") }
	var sink bytes.Buffer
	for _, mode := range []string{"auto", "on"} {
		if _, err := resolveBound(options{cgroup: mode, memMax: "1G", unitDeadline: time.Minute}, &sink); err == nil {
			t.Errorf("-cgroup=%s with no obtainable scope must refuse, not run unbounded", mode)
		}
	}
}

func TestNarrowByRun_CanOnlyNarrowAndNeverSelectWhatTheScopeDeselected(t *testing.T) {
	libsrc := Unit{Name: "root:x/internal/librariansrc", Package: "x/internal/librariansrc",
		Argv: []string{"go", "test", "-json", "-count=1", "-run", "^(TestA_One|TestA_Two|TestB_Three)$", "-skip", "^(TestLadder)$", "x/internal/librariansrc"}}
	plain := Unit{Name: "pkg:x/pkg/librarian", Package: "x/pkg/librarian",
		Argv: []string{"go", "test", "-json", "-count=1", "-skip", "^(TestAsk_ConfiguredBackendWireCapture)$", "x/pkg/librarian"}}

	got, _, err := narrowByRun([]Unit{libsrc, plain}, "^TestA_")
	if err != nil {
		t.Fatal(err)
	}
	joined := func(u Unit) string { return strings.Join(u.Argv, " ") }
	if !strings.Contains(joined(got[0]), "-run ^(TestA_One|TestA_Two)$") || strings.Contains(joined(got[0]), "TestB_Three") {
		t.Errorf("the CI list must be intersected, got %s", joined(got[0]))
	}
	// Naming a test the list never held selects nothing from it: the list is the ceiling.
	if _, _, err := narrowByRun([]Unit{libsrc}, "TestDiagFetches"); err == nil {
		t.Error("a pattern that matches nothing in the list must refuse")
	}
	// A unit without a list keeps its -skip, which wins over -run in go test.
	if !strings.Contains(joined(got[1]), "-skip ^(TestAsk_ConfiguredBackendWireCapture)$") || !strings.Contains(joined(got[1]), "-run ^TestA_") {
		t.Errorf("-skip must stay beside the -run, got %s", joined(got[1]))
	}
	if _, _, err := narrowByRun([]Unit{plain}, "TestX/sub"); err == nil {
		t.Error("a subtest pattern must refuse")
	}
}

// --- the bench scope: named, acknowledged, and in no set another scope derives -

func TestTheBenchScopeIsNamedAcknowledgedAndNeverInAnotherScopesSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBenchScopeIsNamedAcknowledgedAndNeverInAnotherScopesSet")()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no git worktree here: %v", err)
	}
	e, err := newEnv(root)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}
	sc, ok := scopeByName("bench")
	if !ok || sc.Ack != "i-understand-this-runs-the-bench" {
		t.Fatalf("the bench scope must exist behind -i-understand-this-runs-the-bench; got %q (found %v)", sc.Ack, ok)
	}
	if scopeIsHermetic("bench") {
		t.Error("the bench scope must not be hermetic: it spends real inference")
	}

	// It refuses to guess the matrix.
	if _, err := buildBench(e, options{}); err == nil || !strings.Contains(err.Error(), "-bench-configs") {
		t.Errorf("buildBench with nothing stated: err %v, want a refusal naming -bench-configs", err)
	}

	units, err := buildBench(e, options{benchConfigs: "arm.yaml", benchCases: "smoke,x", benchTrials: 2, benchOut: "out.json"})
	if err != nil {
		t.Fatalf("buildBench: %v", err)
	}
	if len(units) != 1 || !units[0].IsCommand() || units[0].Hermetic {
		t.Fatalf("want one non-hermetic command unit, got %+v", units)
	}
	argv := strings.Join(units[0].Argv, " ")
	for _, want := range []string{"./cmd/librarian-bench", "--configs arm.yaml", "--cases smoke,x", "--trials 2", "--out out.json", "--regressions="} {
		if !strings.Contains(argv, want) {
			t.Errorf("the bench unit's argv %q lacks %q", argv, want)
		}
	}

	// No other scope's set holds it.
	for _, name := range []string{"hermetic", "changed", "always-run", "live", "gates", "ci-script"} {
		other, _ := scopeByName(name)
		us, err := other.Build(e, options{})
		if err != nil {
			continue // a scope that cannot be built here holds nothing to look in
		}
		for _, u := range us {
			if strings.HasPrefix(u.Name, "bench:") || strings.Contains(strings.Join(u.Argv, " "), "go run ./cmd/librarian-bench") {
				t.Errorf("scope %q holds the bench unit %q", name, u.Name)
			}
		}
	}
}

// --- the agent scope: named, acknowledged, sized by its caller, and in no set another scope derives -

func TestTheAgentScopeIsNamedAcknowledgedAndNeverInAnotherScopesSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAgentScopeIsNamedAcknowledgedAndNeverInAnotherScopesSet")()
	root, err := repoRoot()
	if err != nil {
		t.Skipf("no git worktree here: %v", err)
	}
	e, err := newEnv(root)
	if err != nil {
		t.Fatalf("newEnv: %v", err)
	}
	sc, ok := scopeByName("agent")
	if !ok || sc.Ack != "i-understand-this-runs-the-agent-trial" {
		t.Fatalf("the agent scope must exist behind -i-understand-this-runs-the-agent-trial; got %q (found %v)", sc.Ack, ok)
	}
	if scopeIsHermetic("agent") {
		t.Error("the agent scope must not be hermetic: it calls a commercial API and the local backend")
	}
	if _, err := buildAgent(e, options{}); err == nil || !strings.Contains(err.Error(), "-agent-configs") || !strings.Contains(err.Error(), "-agent-sets") {
		t.Errorf("buildAgent with nothing stated: err %v, want a refusal naming what is missing", err)
	}
	units, err := buildAgent(e, options{agentConfigs: "arm.yaml", agentModel: "m", agentBin: "/x/shoka", agentWork: "/w", agentOut: "/o", agentSets: "operator", agentTasks: "R01", agentTrials: 2})
	if err != nil {
		t.Fatalf("buildAgent: %v", err)
	}
	if len(units) != 1 || !units[0].IsCommand() || units[0].Hermetic {
		t.Fatalf("want one non-hermetic command unit, got %+v", units)
	}
	argv := strings.Join(units[0].Argv, " ")
	for _, want := range []string{"./cmd/agent-trial", "-i-understand-this-runs-the-agent-trial", "-configs arm.yaml", "-client-model m", "-shoka-bin /x/shoka", "-work /w", "-out /o", "-sets operator", "-tasks R01", "-trials 2"} {
		if !strings.Contains(argv, want) {
			t.Errorf("the agent unit's argv %q lacks %q", argv, want)
		}
	}
	for _, name := range []string{"hermetic", "changed", "always-run", "live", "gates", "ci-script", "bench"} {
		other, _ := scopeByName(name)
		us, err := other.Build(e, options{})
		if err != nil {
			continue
		}
		for _, u := range us {
			if strings.HasPrefix(u.Name, "agent:") || strings.Contains(strings.Join(u.Argv, " "), "./cmd/agent-trial") {
				t.Errorf("scope %q holds the agent unit %q", name, u.Name)
			}
		}
	}
}
