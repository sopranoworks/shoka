package librariansrc_test

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const hermeticChildEnv = "SHOKA_TEST_HERMETIC_CHILD"

// TestALiveTestPlacedWhereTheOldNamingAdmittedItDoesNotReachTheBackendInTheHermeticScope runs
// this package's own test binary as a child, in the hermetic scope's environment, selecting a
// test in a `*_live_test.go` file that calls a ladder head. The child must FAIL with the
// scope's refusal and must not have got as far as the rungs behind it: the messages those
// rungs produce (no test configuration, unreachable, no credential) are absent, and so is
// the pass that a contact with the backend ends in.
//
// There is no wall-clock wait here: the child is bounded by go's own -test.timeout, a flag of
// the binary, and this process waits on it.
func TestALiveTestPlacedWhereTheOldNamingAdmittedItDoesNotReachTheBackendInTheHermeticScope(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestALiveTestPlacedWhereTheOldNamingAdmittedItDoesNotReachTheBackendInTheHermeticScope")()
	// NO CONTEXT, deliberately: what ends the child is its own -test.timeout=60s (go's test
	// binary exits when it fires), and this process waits on the child with Run.
	cmd := exec.Command(os.Args[0], "-test.run=^TestHermeticChildCallsALadderHead$", "-test.count=1", "-test.timeout=60s", "-test.v")
	cmd.Env = append(os.Environ(), hermeticChildEnv+"=1", livegate.ScopeEnv+"="+livegate.HermeticScope)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	text := out.String()

	require.Error(t, err, "the child must fail; output:\n%s", text)
	assert.Contains(t, text, "reaches a backend and was selected into the hermetic scope", text)
	assert.Contains(t, text, "Nothing was read and nothing was dialled")
	assert.NotContains(t, text, "PASS: TestHermeticChildCallsALadderHead")
	for _, rung := range []string{"no test configuration", "is unreachable at", "no credential", "TEST CONFIG INVALID"} {
		assert.NotContains(t, text, rung, "the child went past the refusal into a rung")
	}
}

// TestEveryLadderHeadRefusesBeforeItDoesAnything is the structural half: in each package that
// has a ladder head, the head's first statement after t.Helper() is the refusal. Parsing, so
// a mention in a comment is not a call and an order cannot be faked by prose.
func TestEveryLadderHeadRefusesBeforeItDoesAnything(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryLadderHeadRefusesBeforeItDoesAnything")()
	for _, h := range []struct{ file, fn string }{
		{"internal/librariansrc/testconfig_test.go", "testConfiguredBackend"},
		{"internal/librariansrc/testconfig_test.go", "testEmbedderBackend"},
		{"tests/testconfig_test.go", "testConfiguredBackend"},
		{"pkg/librarian/testconfig_test.go", "testConfiguredBackend"},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, filepath.Join(ladderRepoRoot, h.file), nil, 0)
		require.NoError(t, err, h.file)
		found := false
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Name.Name != h.fn {
				continue
			}
			found = true
			require.GreaterOrEqual(t, len(fd.Body.List), 2, "%s:%s", h.file, h.fn)
			assert.Equal(t, "t.Helper", callName(fd.Body.List[0]), "%s:%s first", h.file, h.fn)
			assert.Equal(t, "livegate.RefuseInHermeticScope", callName(fd.Body.List[1]),
				"%s:%s must refuse before it reads a configuration or dials", h.file, h.fn)
		}
		assert.True(t, found, "%s has no %s", h.file, h.fn)
	}
}

func callName(s ast.Stmt) string {
	es, ok := s.(*ast.ExprStmt)
	if !ok {
		return ""
	}
	ce, ok := es.X.(*ast.CallExpr)
	if !ok {
		return ""
	}
	se, ok := ce.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	if x, ok := se.X.(*ast.Ident); ok {
		return x.Name + "." + se.Sel.Name
	}
	return ""
}

// TestTheDecisionModelDiagnosticStartsAtALadderHead: the decision-model measurements (and the
// cross-encoder wire diagnostic, which reads the same recorded sets) are each a
// `*_diag_test.go`, which the hermetic selection excludes by name, and its first statement is
// the ladder head — so were it ever selected into the hermetic scope it would stop at the
// refusal before reading a configuration or sending a request. Parsed, not grepped: a mention
// in a comment is not a call.
func TestTheDecisionModelDiagnosticStartsAtALadderHead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDecisionModelDiagnosticStartsAtALadderHead")()
	for _, d := range []struct{ file, fn string }{
		{"decisionmodel_diag_test.go", "TestDiagDecisionModel"},
		{"decisionlayouts_diag_test.go", "TestDiagDecisionLayouts"},
		{"qwenwire_diag_test.go", "TestDiagQwenWire"},
		{"dscatter_diag_test.go", "TestDiagDScatter"},
		{"realcorpora_diag_test.go", "TestDiagRealCorpora"},
		{"realcorpora_diag_test.go", "TestDiagRankersOnDatasets"},
		{"systemonelabels_diag_test.go", "TestDiagSystemOneLabels"},
		{"datasetquestions_diag_test.go", "TestDiagGenerateDatasetQuestions"},
		{"datasetquestions_rank_diag_test.go", "TestDiagRankersOnDatasetQuestions"},
		{"fusedscores_diag_test.go", "TestDiagFusedScoresOfTheSet"},
		{"wherefails_gen_diag_test.go", "TestDiagGenerateFailureMaterial"},
		{"wherefails_diag_test.go", "TestDiagWhereRetrievalFails"},
		{"trialcapture_diag_test.go", "TestDiagTrialWireCapture"},
		{"ownwindow_diag_test.go", "TestDiagOwnWindow"},
		{"reduction_replay_diag_test.go", "TestDiagReductionReplay"},
	} {
		f, err := parser.ParseFile(token.NewFileSet(), d.file, nil, 0)
		require.NoError(t, err)
		found := false
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Name.Name != d.fn {
				continue
			}
			found = true
			as, ok := fd.Body.List[0].(*ast.AssignStmt)
			require.True(t, ok, "%s: the first statement must be the head's assignment", d.fn)
			call, ok := as.Rhs[0].(*ast.CallExpr)
			require.True(t, ok)
			id, ok := call.Fun.(*ast.Ident)
			require.True(t, ok)
			assert.Equal(t, "gateBenchConfig", id.Name, d.fn)
		}
		assert.True(t, found, "%s is gone", d.fn)
	}
}
