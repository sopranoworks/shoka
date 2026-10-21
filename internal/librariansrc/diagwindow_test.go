package librariansrc_test

// A diagnostic declares its window; it never asks the backend for one.
//
// librarian.DeriveWindow reads the endpoint's model metadata — GET <base>/models, POST
// /api/show, GET /api/v0/models, or a vendor's per-model resource — which is a question about
// the inference server's catalogue that the standing rules do not allow a run to ask (the same
// rule that keeps a diagnostic's store from reading metadata: nometadata_test.go). The product
// derives the window that way at the operator's own startup; a diagnostic has no operator to
// declare it, so it takes the declaration the product already has — a context-window override,
// the first of the priorities — from the environment.
//
// There is no default. A number written here would be a window no model was asked about, and a
// diagnostic that quietly measures a budget nobody chose is the harness being measured.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// diagContextTokensEnv names the declaration.
const diagContextTokensEnv = "SHOKA_DIAG_CONTEXT_TOKENS"

// diagWindowTokens reads the declared window, and stops the diagnostic when there is none.
func diagWindowTokens(t *testing.T) int {
	t.Helper()
	v := strings.TrimSpace(os.Getenv(diagContextTokensEnv))
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		t.Fatalf("this diagnostic needs the model's context window DECLARED in %s (a positive token "+
			"count; got %q). It does not ask the backend: reading a window means reading the "+
			"endpoint's model metadata, which a run does not do", diagContextTokensEnv, v)
	}
	return n
}

// declareDiagWindow installs the declared window on lib for the model its fingerprint names.
func declareDiagWindow(t *testing.T, lib *librarian.Librarian) {
	t.Helper()
	lib.SetContextWindow(diagWindowTokens(t), lib.Fingerprint().Model)
}

// TestNoDiagnosticAsksTheBackendForItsWindow reads every test file of this package and of
// `tests` and finds no call to DeriveWindow: the call is a metadata read.
func TestNoDiagnosticAsksTheBackendForItsWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoDiagnosticAsksTheBackendForItsWindow")()
	var files []string
	for _, dir := range []string{".", "../../tests"} {
		m, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
		require.NoError(t, err)
		files = append(files, m...)
	}
	require.NotEmpty(t, files, "no test files were found; a scan that finds nothing is not a check")
	for _, f := range files {
		fset := token.NewFileSet()
		af, err := parser.ParseFile(fset, f, nil, 0)
		require.NoErrorf(t, err, "parse %s", f)
		ast.Inspect(af, func(n ast.Node) bool {
			ce, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := ce.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "DeriveWindow" {
				t.Errorf("%s calls DeriveWindow: that reads the backend's model metadata (GET /models, "+
					"/api/show, /api/v0/models). Declare the window with declareDiagWindow instead",
					fset.Position(ce.Pos()))
			}
			return true
		})
	}
}
