package main

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"testing"
)

// The sweep driver's whole output is an accounting of what was confirmed, so the
// step where it decides what one `go test` invocation confirmed is the step worth
// pinning. These tests run over CAPTURED output — the program itself loads and
// unloads models and is never run here.

// ranOutput is what `go test -v -run '^TestLibrarianGate_ProductionPath$'
// ./internal/librariansrc/` prints when the test exists and passes.
const ranOutput = `=== RUN   TestLibrarianGate_ProductionPath
    librarian_gate_test.go:70: case=mmlu-recall correct=true score=1.00 details=[]
--- PASS: TestLibrarianGate_ProductionPath (41.02s)
PASS
ok  	github.com/sopranoworks/shoka/internal/librariansrc	41.331s
`

// matchedNothingOutput is what the SAME command prints when the named test does
// not exist — which is what the TestLibrarianGate_Scale row produced on every one
// of its runs between 2026-07-25 and 2026-08-20. Note the exit status: 0.
const matchedNothingOutput = `testing: warning: no tests to run
PASS
ok  	github.com/sopranoworks/shoka/internal/librariansrc	0.310s [no tests to run]
`

// TestAMatchedNothingRunIsNotAPass is the regression test for the defect the
// 2026-08-20 directive names: `go test -run` on an unmatched pattern exits 0, and
// this driver read every zero exit as a pass. It is the assertion that would have
// been red for eight months.
func TestAMatchedNothingRunIsNotAPass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAMatchedNothingRunIsNotAPass")()
	v := readRun("TestLibrarianGate_Scale", matchedNothingOutput, true)
	if v.Passed {
		t.Fatalf("a run that executed nothing was read as PASSED; exit 0 means both "+
			"'the test passed' and 'there was no test', so the exit code alone cannot "+
			"decide it (detail=%q)", v.Detail)
	}
	if v.Skipped {
		t.Errorf("a run that executed nothing is not a skip either: nothing declined to run, "+
			"there was nothing to run (detail=%q)", v.Detail)
	}
	if !v.NoRun {
		t.Errorf("want NoRun; got %+v", v)
	}
	if v.Detail == "" {
		t.Error("a NoRun verdict must say so in the summary; an unexplained blank is how this " +
			"went unnoticed")
	}
}

// TestARunWithEvidenceIsAPass is the other half: the driver must still read a real
// pass as a pass, so the evidence rule is not simply "fail everything".
func TestARunWithEvidenceIsAPass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARunWithEvidenceIsAPass")()
	v := readRun("TestLibrarianGate_ProductionPath", ranOutput, true)
	if !v.Passed {
		t.Fatalf("a run whose output carries `--- PASS: <name>` must be a pass; got %+v", v)
	}
	if v.NoRun || v.Skipped {
		t.Errorf("want a plain pass; got %+v", v)
	}
}

// TestASkipIsNotCountedAsAPass pins the third reading. The driver used to set
// Passed=true alongside Skipped=true, so a host where the backend was absent
// produced a table of passes.
func TestASkipIsNotCountedAsAPass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASkipIsNotCountedAsAPass")()
	const skipped = `=== RUN   TestLibrarianE2E_MCP
    librarian_e2e_test.go:49: SKIPPED under SHOKA_GATE_ALLOW_SKIP=1 (operator-declared opt-out)
--- SKIP: TestLibrarianE2E_MCP (0.00s)
PASS
ok  	github.com/sopranoworks/shoka/tests	0.204s
`
	v := readRun("TestLibrarianE2E_MCP", skipped, true)
	if v.Passed {
		t.Error("a skip confirms nothing and must not be counted as a pass")
	}
	if !v.Skipped {
		t.Errorf("want Skipped; got %+v", v)
	}
	if v.Detail == "" {
		t.Error("the skip line carries the reason and what went unchecked; the summary must keep it")
	}
}

// TestAFailIsAFail — and a nonzero exit with no result line (a panic, a build
// failure) is a failure too, not a NoRun: NoRun is specifically the silent case.
func TestAFailIsAFail(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFailIsAFail")()
	const failed = `=== RUN   TestLibrarianGate_LiveBackend
    librarian_livegate_test.go:170: LIVE GATE FAIL: empty answer (raw="")
--- FAIL: TestLibrarianGate_LiveBackend (3.10s)
FAIL
FAIL	github.com/sopranoworks/shoka/internal/librariansrc	3.402s
`
	v := readRun("TestLibrarianGate_LiveBackend", failed, false)
	if v.Passed || v.Skipped || v.NoRun {
		t.Fatalf("want a plain failure; got %+v", v)
	}
	if v.Detail == "" {
		t.Error("a failure must carry a detail line")
	}

	const buildFail = `# github.com/sopranoworks/shoka/internal/librariansrc_test
vet: librarian_gate_test.go:44:34: undefined: configuredBackend
FAIL	github.com/sopranoworks/shoka/internal/librariansrc [build failed]
`
	v = readRun("TestLibrarianGate_ProductionPath", buildFail, false)
	if v.NoRun {
		t.Error("a nonzero exit with no result line is a failure, not the silent no-test case")
	}
	if v.Passed {
		t.Error("a build failure is not a pass")
	}
}

// TestASubtestResultIsNotTheTopLevelResult guards the parse itself: subtest lines
// are indented, and matching them would let a passing subtest of a FAILING test
// report a pass.
func TestASubtestResultIsNotTheTopLevelResult(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASubtestResultIsNotTheTopLevelResult")()
	const withSubtests = `=== RUN   TestLibrarianGate_SynthesisCases
=== RUN   TestLibrarianGate_SynthesisCases/MultiFact
    --- PASS: TestLibrarianGate_SynthesisCases/MultiFact (20.10s)
    --- FAIL: TestLibrarianGate_SynthesisCases/CompoundQuery (18.02s)
--- FAIL: TestLibrarianGate_SynthesisCases (38.15s)
FAIL
`
	v := readRun("TestLibrarianGate_SynthesisCases", withSubtests, false)
	if v.Passed {
		t.Error("the indented subtest PASS must not be read as the top-level result")
	}
	if v.NoRun {
		t.Error("the test plainly ran")
	}
}

// TestNamesFromListReadsTheTestBinarysOwnInventory pins the preflight's parse:
// this is what refuses a table row naming a test that no longer exists, before a
// sweep spends thousands of invocations recording it as green.
func TestNamesFromListReadsTheTestBinarysOwnInventory(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNamesFromListReadsTheTestBinarysOwnInventory")()
	const listOutput = `TestLibrarianGate_ProductionPath
TestLibrarianGate_SynthesisCases
TestLibrarianGate_LiveBackend
BenchmarkCorpusSearch
ok  	github.com/sopranoworks/shoka/internal/librariansrc	0.412s
`
	got := namesFromList(listOutput)
	want := map[string]bool{
		"TestLibrarianGate_ProductionPath": true,
		"TestLibrarianGate_SynthesisCases": true,
		"TestLibrarianGate_LiveBackend":    true,
		"BenchmarkCorpusSearch":            true,
	}
	if len(got) != len(want) {
		t.Fatalf("namesFromList = %v, want the %d names and not the `ok` summary line", got, len(want))
	}
	for _, n := range got {
		if !want[n] {
			t.Errorf("namesFromList returned %q, which is not a test name", n)
		}
	}
	// The row that was dead for eight months is exactly what this must not find.
	for _, n := range got {
		if n == "TestLibrarianGate_Scale" {
			t.Error("TestLibrarianGate_Scale does not exist; preflight must not believe it does")
		}
	}
}
