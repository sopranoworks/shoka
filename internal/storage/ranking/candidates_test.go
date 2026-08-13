package ranking

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// vec is a small helper so a test reads as the case it is making rather than as a
// slice literal.
func vec(xs ...float64) []float64 { return xs }

// TestAddRejects covers every rejection the type promises, one case each, asserting
// the SENTINEL rather than a message: a caller distinguishes these with errors.Is,
// and a test that matched on strings would pass a rename that broke every caller.
func TestAddRejects(t *testing.T) {
	t.Run("a nil vector", func(t *testing.T) {
		var c VectorSearchCandidates
		err := c.Add(cand("a.md", 1, nil))
		require.ErrorIs(t, err, ErrNilVector)
		require.Equal(t, 0, c.Len(), "a rejected candidate must not be half in")
	})

	t.Run("an empty vector", func(t *testing.T) {
		var c VectorSearchCandidates
		// Non-nil and length zero. Go's len() cannot tell this from nil, which is
		// exactly why the two errors are separate: this one means a lookup happened
		// and produced no components.
		err := c.Add(cand("a.md", 1, []float64{}))
		require.ErrorIs(t, err, ErrEmptyVector)
		require.NotErrorIs(t, err, ErrNilVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a width the set has already fixed", func(t *testing.T) {
		var c VectorSearchCandidates
		require.NoError(t, c.Add(cand("a.md", 1, vec(1, 0, 0))))
		require.Equal(t, 3, c.Dims(), "the first Add fixes the width")
		err := c.Add(cand("b.md", 1, vec(1, 0)))
		require.ErrorIs(t, err, ErrDimensionMismatch)
		require.Equal(t, 1, c.Len())
	})

	t.Run("a zero vector", func(t *testing.T) {
		var c VectorSearchCandidates
		err := c.Add(cand("a.md", 1, vec(0, 0, 0)))
		require.ErrorIs(t, err, ErrZeroVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a NaN component", func(t *testing.T) {
		var c VectorSearchCandidates
		err := c.Add(cand("a.md", 1, vec(1, math.NaN(), 0)))
		require.ErrorIs(t, err, ErrNotFiniteVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("an Inf component", func(t *testing.T) {
		var c VectorSearchCandidates
		require.ErrorIs(t, c.Add(cand("a.md", 1, vec(1, math.Inf(1), 0))), ErrNotFiniteVector)
		require.ErrorIs(t, c.Add(cand("b.md", 1, vec(1, math.Inf(-1), 0))), ErrNotFiniteVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a duplicate key", func(t *testing.T) {
		var c VectorSearchCandidates
		require.NoError(t, c.Add(cand("a.md", 1, vec(1, 0))))
		err := c.Add(cand("a.md", 9, vec(0, 1)))
		require.ErrorIs(t, err, ErrDuplicateKey)
		require.Equal(t, 1, c.Len(), "the set keeps the first entry and does not update it")
		require.Equal(t, 1.0, c.Relevance("a.md"))
	})
}

// TestAddAcceptsAndPreservesOrder is the positive case: Add order is the ranking,
// and nothing sorts.
func TestAddAcceptsAndPreservesOrder(t *testing.T) {
	var c VectorSearchCandidates
	require.NoError(t, c.Add(cand("low.md", 0.1, vec(1, 0))))
	require.NoError(t, c.Add(cand("high.md", 0.9, vec(0, 1))))
	require.Equal(t, []string{"low.md", "high.md"}, c.Keys(),
		"the caller's order is the ranking; this type does not second-guess it")
}

// TestAddTakesTheVectorWithoutCopying pins the contract Add actually has: it TAKES
// the caller's slice. Every set that holds the candidate reads the array the search
// decoded, which is the whole saving.
//
// It replaces TestAddCopiesTheVector, which asserted the opposite and — worth
// recording rather than quietly deleting — **passed either way**. That test mutated
// the caller's slice and then asserted an MMR order over two candidates; but MMR's
// first pick is unconditional and the second was the only one left, so the order was
// the same whether the vector had been copied or aliased. It read like a proof and
// proved nothing. The assertion below cannot be satisfied by a copy.
func TestAddTakesTheVectorWithoutCopying(t *testing.T) {
	v := vec(1, 0)
	var c VectorSearchCandidates
	require.NoError(t, c.Add(cand("a.md", 1, v)))

	require.Same(t, &v[0], &c.base.items[0].vector[0],
		"Add must not copy: the set and the caller name the same array")

	// The consequence, stated as behaviour rather than left implicit: a caller that
	// writes to the slice afterwards IS visible to the set. That is not a bug being
	// pinned, it is the contract — a vector is an immutable value, and a caller that
	// mutates one has broken the contract, which R4 and internal/storage's R5 exist
	// to prevent anyone doing.
	v[0] = 2
	require.Equal(t, 1.0, c.Relevance("a.md"))
	require.Equal(t, 2.0, c.base.items[0].vector[0])
}

// TestDerivedSetsSeeTheSameArrayAsTheCaller carries the sharing all the way through
// the pipeline: what Add took, MMR, RRF and Rerank all still name. If any stage
// reintroduced a copy this fails, which is what keeps the method one method.
func TestDerivedSetsSeeTheSameArrayAsTheCaller(t *testing.T) {
	v0, v1 := unit(1, 0), unit(0, 1)
	var c VectorSearchCandidates
	require.NoError(t, c.Add(cand("a.md", 1.0, v0)))
	require.NoError(t, c.Add(cand("b.md", 0.5, v1)))

	sel, err := c.MMR(0.5, 0)
	require.NoError(t, err)
	require.Same(t, &v0[0], &sel.base.items[0].vector[0], "MMR's selection shares the caller's array")

	var other VectorSearchCandidates
	require.NoError(t, other.Add(cand("c.md", 9, unit(1, 1))))
	fused := sel.RRF(other)
	for i, k := range fused.Keys() {
		if k == "a.md" {
			require.Same(t, &v0[0], &fused.base.items[i].vector[0], "RRF's fusion shares it too")
		}
	}

	out, _ := fused.Rerank(context.Background(),
		judgeStub([]float64{1, 2, 3}), "q", func(Candidate) string { return "p" })
	for i, k := range out.Keys() {
		if k == "a.md" {
			require.Same(t, &v0[0], &out.base.items[i].vector[0], "and so does the reranked set")
		}
	}
}

// TestCosineNeedsNoGuards states the consequence of the type's guarantee at the one
// place the old code carried a guard: equal widths and a non-zero norm are
// established by Add, so cosine is a plain computation.
func TestCosineNeedsNoGuards(t *testing.T) {
	require.InDelta(t, 1.0, cosine(vec(1, 0), vec(2, 0)), 1e-12)
	require.InDelta(t, 0.0, cosine(vec(1, 0), vec(0, 3)), 1e-12)
	require.InDelta(t, -1.0, cosine(vec(1, 0), vec(-1, 0)), 1e-12)
}

// TestACandidateSaysWhichFileAndWhichPart is the property this type was widened for:
// a candidate is not a name and a number, it is a measurement of a part of a document,
// and it can say which.
func TestACandidateSaysWhichFileAndWhichPart(t *testing.T) {
	q := unit(1, 0, 0)
	cd, err := CalcRelevanceBetween(q, unit(1, 1, 0), chunkOf("notes/api.md", 7))
	require.NoError(t, err)

	require.Equal(t, FileRef{Path: "notes/api.md"}, cd.Chunk().File())
	require.Equal(t, 7, cd.Chunk().Part().Ordinal(), "the chunk the vector came from, as the store names it")
	require.Equal(t, "notes/api.md", cd.Key(), "the key IS the file's path, derived and not stored twice")
}

// TestWhatACandidateRefersToSurvivesEveryStage walks one candidate through the whole
// pipeline and checks that its file and its chunk come out the other end.
//
// This is what makes the reconciliation deletable: if MMR, RRF or Rerank re-emitted a
// candidate that had forgotten which part of which document it was, the search would
// have to keep a parallel structure to remember for it — which is exactly what it used
// to do.
func TestWhatACandidateRefersToSurvivesEveryStage(t *testing.T) {
	q := unit(1, 0, 0)
	var a VectorSearchCandidates
	for _, tc := range []struct {
		path  string
		v     []float64
		chunk int
	}{
		{"a.md", unit(1, 0, 0), 3},
		{"b.md", unit(1, 0.1, 0), 11},
		{"c.md", unit(0, 0, 1), 0},
	} {
		cd, err := CalcRelevanceBetween(q, tc.v, chunkOf(tc.path, tc.chunk))
		require.NoError(t, err)
		require.NoError(t, a.Add(cd))
	}
	var b VectorSearchCandidates
	cd, err := CalcRelevanceBetween(q, unit(0, 1, 0), chunkOf("d.md", 5))
	require.NoError(t, err)
	require.NoError(t, b.Add(cd))

	want := map[string]int{"a.md": 3, "b.md": 11, "c.md": 0, "d.md": 5}

	check := func(stage string, c VectorSearchCandidates) {
		for got := range c.All() {
			w, ok := want[got.Key()]
			require.True(t, ok, "%s: %s came from nowhere", stage, got.Key())
			require.Equal(t, w, got.Chunk().Part().Ordinal(), "%s: %s lost which part it measured", stage, got.Key())
		}
	}

	picks, err := a.MMR(0.5, 0)
	require.NoError(t, err)
	check("MMR", picks)

	fused := picks.RRF(b)
	check("RRF", fused)
	require.Equal(t, 4, fused.Len())

	out, _ := fused.Rerank(context.Background(),
		judgeStub([]float64{4, 3, 2, 1}), "q", func(Candidate) string { return "p" })
	check("Rerank", out)

	// And the conversion, which builds its candidates rather than re-emitting them.
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(chunkOf("e.md", 0), 2.5))
	converted, _ := FromLexicalSearchCandidates(l, func(f Chunk) ([]float64, Chunk) { return unit(1, 1, 1), chunkOf(f.Key(), 9) })
	for got := range converted.All() {
		require.Equal(t, "e.md", got.Key())
		require.Equal(t, 9, got.Chunk().Part().Ordinal())
	}
}
