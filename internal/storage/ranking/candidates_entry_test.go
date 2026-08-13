package ranking

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAddIsTheOnlyWayIn is the mechanical half of the type's central claim.
//
// Unexported fields keep every other PACKAGE out — that part needs no test, the
// compiler enforces it. What no compiler enforces is this package's own discipline:
// a helper here could append to items directly and the type would still compile,
// still look built, and no longer be. So this parses the package's own non-test
// sources and fails if any function but Add writes to the items field.
//
// It is written the way internal/archlint writes its anchors, including the
// non-vacuity floor: a scan that suddenly finds no files has broken, and a rule that
// passes because its detector stopped working is worse than no rule.
func TestAddIsTheOnlyWayIn(t *testing.T) {
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	fset := token.NewFileSet()
	scanned := 0
	var violations []string

	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		require.NoError(t, perr, name)
		scanned++

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assign, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for _, lhs := range assign.Lhs {
					sel, ok := lhs.(*ast.SelectorExpr)
					if !ok || sel.Sel.Name != "items" {
						continue
					}
					if fn.Name.Name == "Add" {
						continue
					}
					violations = append(violations, fset.Position(assign.Pos()).String()+
						" in "+fn.Name.Name+": assigns to items")
				}
				return true
			})
		}
	}

	require.GreaterOrEqual(t, scanned, 4,
		"the scan found %d source files; the package has candidates.go, mmr.go, rrf.go and rerank.go — the walker is broken", scanned)
	require.Empty(t, violations,
		"items is appended in Add and nowhere else; every other operation must build its result through Add")
}

// TestZeroValueIsAnEmptySetAndNothingMore pins the one thing a struct literal
// outside this package CAN produce. It is a legitimate starting point — Add is a
// pointer method and the zero value is what a caller declares before its first Add
// — and it grants nothing: no candidate, no width, no ranking.
func TestZeroValueIsAnEmptySetAndNothingMore(t *testing.T) {
	var c VectorSearchCandidates
	require.Equal(t, 0, c.Len())
	require.Equal(t, 0, c.Dims())
	require.Empty(t, c.Keys())

	sel, err := c.MMR(1.0, 0)
	require.NoError(t, err)
	require.Equal(t, 0, sel.Len())
	require.Equal(t, 0, RRF(c, c).Len())
}
