package storage

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// A chunk vector is written exactly once, where it comes into existence, and
// never again.
//
// # Why this rule lives here and not only in the search path
//
// ranking.Add takes the caller's slice and does not copy it, so every set that holds
// a candidate reads the array the search decoded. That is safe for one reason: an
// embedding read out of an index is an immutable value, and nothing in this system
// has cause to write one. ranking's own write rule enforces that inside ranking. This rule
// enforces the same thing on the OTHER side of Add — the side that owns the slice
// before it is handed over.
//
// internal/storage is the whole of that side. The search path sits under
// internal/, so Go's own visibility rule confines its importers to this module, and
// a grep of the repository finds exactly one importing tree: this one. So a rule
// scoped here is scoped to every caller Add can have.
//
// # What is permitted
//
// One function: vectorindex.decodeChunk, which allocates the vector and fills it
// from the stored bytes. That is not a mutation of a value someone else holds; it is
// where the value is born. Nothing downstream of it may write to a vector again.
//
// # What this catches
//
//   - `c.Vector = …` — replacing a chunk's vector in place, which would reach every
//     candidate set that already holds it;
//   - `c.Vector[i] = …` — the same hazard one element at a time, and the one a
//     well-meaning normalisation would most plausibly introduce.
//
// # What it does not catch, said plainly
//
// A write made THROUGH a slice rather than to it: `copy(v, …)`, or a vector passed
// to a function that writes into its argument. That is the same limit ranking's write
// rule has, for the same reason — without type information a parser cannot follow a
// slice into a callee. Nothing in the repository does either, and saying so is
// worth more than implying the rule is complete when it is not.
//
// The scope is deliberately internal/storage rather than the repository: elsewhere
// `Vector` names other things (librariansrc's config has a `Vector bool`), and a
// rule that fired on those would be noise a reader learns to ignore.
func TestVectorsAreNeverWritten(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorsAreNeverWritten")()
	violations, scanned := scanVectorWrites(t, ".")
	require.GreaterOrEqual(t, scanned, 40,
		"the scan found %d source files under internal/storage; the walker is broken", scanned)
	require.Empty(t, violations)
}

// TestVectorsAreNeverWritten_DetectsWrites is the self-test. A detector that has
// stopped working returns the same empty result as a tree with nothing wrong in it,
// so the same scanner is pointed at a deliberately-bad fixture and every write in it
// must be flagged — including the one that is legitimate only because of WHERE it is,
// which must still be flagged when it appears anywhere else.
func TestVectorsAreNeverWritten_DetectsWrites(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorsAreNeverWritten_DetectsWrites")()
	violations, scanned := scanVectorWrites(t, filepath.Join("testdata", "vecwrite"))
	require.Equal(t, 1, scanned, "the fixture is one file; the walker is broken")

	joined := strings.Join(violations, "\n")
	for _, want := range []string{
		"replacesAVector",      // c.Vector = …
		"writesAVectorElement", // c.Vector[i] = …
		"normalisesInPlace",    // the plausible one
		"decodeChunkLookalike", // the permitted NAME in the wrong package
	} {
		require.Contains(t, joined, want,
			"the scanner did not flag %s; the rule it exercises has stopped working", want)
	}
	require.NotContains(t, joined, "readsAVector",
		"reading a vector is the whole point; a rule that flags reads catches nothing")
}

// vectorWriteAllowed is the one function that may assign to a vector, and the file
// it must be in. Both halves matter: the name alone would let a lookalike elsewhere
// inherit the exemption, which is exactly what the fixture's decodeChunkLookalike
// checks.
var vectorWriteAllowed = struct {
	fn   string
	file string
}{fn: "decodeChunk", file: filepath.Join("vectorindex", "vectorindex.go")}

// scanVectorWrites walks dir and returns "<pos> in <fn>: <what>" for every
// assignment to a vector field or to an element of one, plus the number of .go files
// scanned. testdata subtrees are pruned unless dir points AT one, which is what lets
// the self-test aim the real scanner at the fixture.
func scanVectorWrites(t *testing.T, dir string) (violations []string, scanned int) {
	t.Helper()
	fset := token.NewFileSet()
	intoTestdata := strings.Contains(dir, "testdata")

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != dir && d.Name() == "testdata" && !intoTestdata {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return perr
		}
		scanned++

		rel, _ := filepath.Rel(dir, path)
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			permitted := fn.Name.Name == vectorWriteAllowed.fn && rel == vectorWriteAllowed.file
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assign, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for _, lhs := range assign.Lhs {
					what, isVec := vectorWriteKind(lhs)
					if !isVec || permitted {
						continue
					}
					violations = append(violations,
						fset.Position(assign.Pos()).String()+" in "+fn.Name.Name+": "+what)
				}
				return true
			})
		}
		return nil
	})
	require.NoError(t, err)
	return violations, scanned
}

// vectorWriteKind reports whether an assignment's left-hand side writes a vector,
// and in which of the two forms. It matches on the field NAME because a parser has
// no types: within internal/storage, `Vector`/`vector` names a chunk's embedding and
// nothing else, which is why the rule is scoped to this tree.
func vectorWriteKind(lhs ast.Expr) (string, bool) {
	isVectorField := func(e ast.Expr) bool {
		sel, ok := e.(*ast.SelectorExpr)
		return ok && (sel.Sel.Name == "Vector" || sel.Sel.Name == "vector")
	}
	switch e := lhs.(type) {
	case *ast.SelectorExpr:
		if isVectorField(e) {
			return "replaces a vector", true
		}
	case *ast.IndexExpr:
		if isVectorField(e.X) {
			return "writes an element of a vector", true
		}
	}
	return "", false
}
