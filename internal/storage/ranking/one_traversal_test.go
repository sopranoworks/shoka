package ranking

import (
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"math/rand"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// One traversal, and the same number.
//
// The preceding commit moved a stored vector's norm out of the cosine's loop and into
// its construction. The arithmetic per component went DOWN — three multiply-adds to two
// — and the per-chunk scan got 29% slower, because the second pass over a 6 KB vector
// costs bandwidth that the operation count does not describe.
//
// MeasureAgainst puts the norm back on the pass that has to happen. These pin the two
// things that makes true: that it is ONE pass, structurally, and that the number it
// produces is the SAME number, to the bit.

// mustMeasure is MeasureAgainst where a failure is the test's failure and not the case.
func mustMeasure(t *testing.T, q Embedding, key string, v []float64) float64 {
	t.Helper()
	sim, err := MeasureAgainst(q, key, v)
	require.NoError(t, err)
	return sim
}

// namedThenCompared is the two-pass path this replaces, kept here as the reference the
// one-pass path is measured against. It is what vectorSearchChunks and chunkVecsForPath
// did on every stored chunk: name the vector, then compare it.
func namedThenCompared(q Embedding, key string, v []float64) (float64, error) {
	e, err := NewEmbedding(key, v)
	if err != nil {
		return 0, err
	}
	return Cosine(q, e)
}

// TestOneTraversalIsBitIdenticalToTwo is §4's requirement: the grouping of the
// arithmetic is what changed, so the floats are compared as BITS and not with a
// tolerance.
//
// A tolerance would pass on a reassociated sum, and a reassociated sum is exactly the
// thing that would move a search's ranking by one place on a tie and be impossible to
// account for afterwards. There is no delta here: identical, or the test names the case
// and the distance.
//
// The vectors are pseudo-random with a FIXED seed, at the width the shipped embedder
// produces (768) as well as at small widths where a single term dominates the sum. The
// seed is fixed because a failure has to be reproducible; the width is real because
// summation error is a function of how many terms there are.
func TestOneTraversalIsBitIdenticalToTwo(t *testing.T) {
	for _, width := range []int{1, 2, 3, 7, 64, 384, 768, 1536} {
		rng := rand.New(rand.NewSource(int64(width)))
		q := qv(randVec(rng, width))
		for trial := 0; trial < 40; trial++ {
			v := randVec(rng, width)
			want, werr := namedThenCompared(q, "doc.md", v)
			require.NoError(t, werr)
			got, gerr := MeasureAgainst(q, "doc.md", v)
			require.NoError(t, gerr)

			if math.Float64bits(got) != math.Float64bits(want) {
				t.Fatalf("width %d trial %d: one traversal gives %v (0x%016x), "+
					"naming then comparing gives %v (0x%016x), a difference of %g",
					width, trial, got, math.Float64bits(got), want, math.Float64bits(want),
					got-want)
			}
		}
	}
}

// TestOneTraversalReportsTheSameRefusals is the other half of "same behaviour": a
// caller distinguishes these with errors.Is, and the scan logs them, so a path that
// computed the same number but renamed a refusal would still have changed what an
// operator sees.
//
// The one case that is deliberately NOT required to agree is a vector that fails two
// conditions at once — a non-finite vector of the wrong width. Naming-then-comparing
// reports the non-finite component, because naming happens first; one traversal reports
// the width, because a pass over a mismatched pair is not an operation. Both are true
// and neither is fabricated, and the case is listed here rather than left to be
// discovered.
func TestOneTraversalReportsTheSameRefusals(t *testing.T) {
	q := qv(unit(1, 0, 0))
	for _, tc := range []struct {
		name string
		key  string
		v    []float64
	}{
		{"no vector at all", "doc.md", nil},
		{"an empty vector", "doc.md", []float64{}},
		{"an all-zero vector", "doc.md", []float64{0, 0, 0}},
		{"a non-finite component", "doc.md", []float64{1, math.NaN(), 0}},
		{"an infinite component", "doc.md", []float64{1, math.Inf(1), 0}},
		{"a width the query does not have", "doc.md", []float64{1, 0}},
		{"a vector that names nothing", "", []float64{1, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, want := namedThenCompared(q, tc.key, tc.v)
			require.Error(t, want)
			_, got := MeasureAgainst(q, tc.key, tc.v)
			require.Error(t, got)
			require.Equal(t, want.Error(), got.Error(),
				"the refusal must be the same refusal, not merely a refusal")
		})
	}

	// The documented disagreement, asserted so it cannot drift into an undocumented one.
	_, two := namedThenCompared(q, "doc.md", []float64{1, math.NaN()})
	require.ErrorIs(t, two, ErrNotFiniteVector)
	_, one := MeasureAgainst(q, "doc.md", []float64{1, math.NaN()})
	require.ErrorIs(t, one, ErrDimensionMismatch)
}

// TestMeasureAgainstRefusesAnUnnamedQuery pins the operand the helpers cannot express:
// the zero Embedding as the query. It is what a caller holds when the embedder failed,
// and it must produce a refusal rather than a division by a zero norm.
func TestMeasureAgainstRefusesAnUnnamedQuery(t *testing.T) {
	_, err := MeasureAgainst(Embedding{}, "doc.md", unit(1, 0, 0))
	require.ErrorIs(t, err, ErrUnnamedEmbedding)
}

// TestMeasureAgainstKeepsNothing states the reason it returns a number: it does not
// retain the caller's slice, so there is no aliasing question to answer and no second
// place in this package where an Embedding is filled.
//
// Asserted behaviourally — the slice is overwritten after the call and the returned
// similarity is unaffected, because it is a float64 and nothing holds the array.
func TestMeasureAgainstKeepsNothing(t *testing.T) {
	q := qv(unit(1, 0))
	v := []float64{1, 0}
	sim := mustMeasure(t, q, "doc.md", v)
	require.InDelta(t, 1.0, sim, 1e-12)
	v[0], v[1] = 0, 1
	require.InDelta(t, 1.0, sim, 1e-12,
		"the measurement is a value; nothing it returned still names the caller's array")
}

// TestTheScanPathTraversesAStoredVectorOnce is the structural anchor, and it is a
// PERFORMANCE property — the kind that decays silently, because reintroducing the second
// pass would break no behaviour and no other test.
//
// It says three things about this package's source, by parsing it:
//
//   - MeasureAgainst calls neither NewEmbedding nor Cosine. Either would be a second
//     read of the same vector, which is the whole regression.
//   - It calls pass exactly once.
//   - pass holds exactly one loop.
//
// The companion assertion on the callers — that internal/storage's per-chunk scans reach
// for MeasureAgainst and not for the pair — is TestTheScanNamesNoStoredVector, in that
// package, because that is where those loops live.
func TestTheScanPathTraversesAStoredVectorOnce(t *testing.T) {
	fns := parsedFuncs(t)

	measure, ok := fns["MeasureAgainst"]
	require.True(t, ok, "MeasureAgainst is gone; the one-pass path has a successor or it has been undone")
	calls := callNames(measure)
	require.NotContains(t, calls, "NewEmbedding",
		"naming the vector is a second traversal of it; that is the regression this replaced")
	require.NotContains(t, calls, "Cosine",
		"Cosine reads both vectors again; MeasureAgainst has already read them")
	require.Equal(t, 1, countCalls(measure, "pass"),
		"one traversal means one call to the function that performs it")

	traverse, ok := fns["pass"]
	require.True(t, ok)
	require.Equal(t, 1, countLoops(traverse),
		"the pass is one loop; two loops in it would be two traversals with one name")
}

// randVec is a pseudo-random vector with components spanning several orders of
// magnitude, so a summation whose grouping changed would show it.
func randVec(rng *rand.Rand, n int) []float64 {
	v := make([]float64, n)
	for i := range v {
		v[i] = (rng.Float64() - 0.5) * math.Pow(10, float64(rng.Intn(7)-3))
	}
	// A vector of every-component-zero is refused by both paths and would compare
	// refusals rather than numbers; make sure there is something to measure.
	v[0] += 1
	return v
}

// parsedFuncs is this package's non-test top-level functions, by name.
func parsedFuncs(t *testing.T) map[string]*ast.FuncDecl {
	t.Helper()
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	out := map[string]*ast.FuncDecl{}
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, perr, name)
		scanned++
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Recv == nil {
				out[fn.Name.Name] = fn
			}
		}
	}
	require.GreaterOrEqual(t, scanned, 4,
		"the scan found %d source files in this package; the walker is broken", scanned)
	return out
}

// callNames is every function called by name in a body.
func callNames(fn *ast.FuncDecl) map[string]bool {
	out := map[string]bool{}
	ast.Inspect(fn.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok {
				out[id.Name] = true
			}
		}
		return true
	})
	return out
}

func countCalls(fn *ast.FuncDecl, name string) int {
	n := 0
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if c, ok := node.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok && id.Name == name {
				n++
			}
		}
		return true
	})
	return n
}

func countLoops(fn *ast.FuncDecl) int {
	n := 0
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch node.(type) {
		case *ast.RangeStmt, *ast.ForStmt:
			n++
		}
		return true
	})
	return n
}
