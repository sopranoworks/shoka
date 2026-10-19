package storage

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The chunk owns its vectors (2026-09-02, AH §2.5): the mechanical half.
//
// What the COMPILER holds needs no test: document.Chunk's window set is an unexported
// field with no exported slice, count or index, so `c.windows` outside that package does
// not compile — the report quotes the failure. What the compiler cannot hold is the one
// exported walk the store's encoder needs, Chunk.EachWindow, and the one comparison two
// chunks make through document.Cosine: either, called from a consumer, is a consumer
// taking a maximum the chunk should have taken, or scoring a chunk by one vector when it
// carries several. So this parses both modules' non-test sources and holds that:
//
//   - Chunk.EachWindow is called from vectorindex.encodeChunk and nowhere else;
//   - document.Cosine is called from the two chunk-to-chunk sites — MMR's redundancy
//     term (maxSelectedSimilarity) and spread's resemblance (resemblance) — and nowhere
//     else, so a question meets a chunk through Meets alone.
//
// Both are decided on NAMES, as every entry anchor in this repository is, and the
// self-test below points the same scanner at a fixture that breaks both.

// windowWalkers may call EachWindow; cosineSites may call document.Cosine. Keyed by the
// file's basename and the enclosing function, because a method name alone is not unique
// across two modules.
var (
	windowWalkers = map[string]bool{"vectorindex.go/encodeChunk": true}
	cosineSites   = map[string]bool{"mmr.go/maxSelectedSimilarity": true, "spread.go/resemblance": true}
)

func TestNothingOutsideTheStoreWalksAChunksWindows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingOutsideTheStoreWalksAChunksWindows")()
	violations, scanned := scanWindowRules(t, "../..", true)
	require.GreaterOrEqual(t, scanned, 100, "scanned only %d files; the walker is broken and the anchor vacuous", scanned)
	require.Empty(t, violations)
}

// TestNothingOutsideTheStoreWalksAChunksWindows_DetectsBypasses is the self-test: the
// rule passing proves nothing if the detector has stopped working.
func TestNothingOutsideTheStoreWalksAChunksWindows_DetectsBypasses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNothingOutsideTheStoreWalksAChunksWindows_DetectsBypasses")()
	violations, scanned := scanWindowRules(t, filepath.Join("testdata", "windowsbypass"), false)
	require.Equal(t, 1, scanned, "the fixture is one file")
	joined := strings.Join(violations, "\n")
	require.Contains(t, joined, "walksTheWindows", "a consumer walking the windows was not flagged")
	require.Contains(t, joined, "comparesAQuestionToAChunk", "a consumer comparing a question to a chunk by one vector was not flagged")
}

// scanWindowRules walks the tree under root (or, when skipTestdata is false, exactly the
// directory given) and returns the violations and the number of files scanned.
func scanWindowRules(t *testing.T, root string, skipTestdata bool) (violations []string, scanned int) {
	t.Helper()
	fset := token.NewFileSet()
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		name := info.Name()
		if info.IsDir() {
			if p != root && (name == "node_modules" || name == "web" || name == ".git" ||
				name == "build" || name == "packages" || (skipTestdata && name == "testdata")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, p, nil, 0)
		if perr != nil {
			return nil // vendored or generated oddities are not this anchor's business
		}
		scanned++
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			where := name + "/" + fn.Name.Name
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				switch {
				case sel.Sel.Name == "EachWindow" && !windowWalkers[where]:
					violations = append(violations, fset.Position(call.Pos()).String()+" in "+where+
						": walks a chunk's windows; only the store's encoder may, because the maximum over them is the chunk's own")
				case sel.Sel.Name == "Cosine" && isIdent(sel.X, "document") && !cosineSites[where]:
					violations = append(violations, fset.Position(call.Pos()).String()+" in "+where+
						": compares through document.Cosine; a question meets a chunk through Meets, and only the two chunk-to-chunk stages compare chunks")
				}
				return true
			})
		}
		return nil
	})
	require.NoError(t, err)
	return violations, scanned
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
