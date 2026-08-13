package ranking

import (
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
		err := c.Add("a.md", 1, nil)
		require.ErrorIs(t, err, ErrNilVector)
		require.Equal(t, 0, c.Len(), "a rejected candidate must not be half in")
	})

	t.Run("an empty vector", func(t *testing.T) {
		var c VectorSearchCandidates
		// Non-nil and length zero. Go's len() cannot tell this from nil, which is
		// exactly why the two errors are separate: this one means a lookup happened
		// and produced no components.
		err := c.Add("a.md", 1, []float64{})
		require.ErrorIs(t, err, ErrEmptyVector)
		require.NotErrorIs(t, err, ErrNilVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a width the set has already fixed", func(t *testing.T) {
		var c VectorSearchCandidates
		require.NoError(t, c.Add("a.md", 1, vec(1, 0, 0)))
		require.Equal(t, 3, c.Dims(), "the first Add fixes the width")
		err := c.Add("b.md", 1, vec(1, 0))
		require.ErrorIs(t, err, ErrDimensionMismatch)
		require.Equal(t, 1, c.Len())
	})

	t.Run("a zero vector", func(t *testing.T) {
		var c VectorSearchCandidates
		err := c.Add("a.md", 1, vec(0, 0, 0))
		require.ErrorIs(t, err, ErrZeroVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a NaN component", func(t *testing.T) {
		var c VectorSearchCandidates
		err := c.Add("a.md", 1, vec(1, math.NaN(), 0))
		require.ErrorIs(t, err, ErrNotFiniteVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("an Inf component", func(t *testing.T) {
		var c VectorSearchCandidates
		require.ErrorIs(t, c.Add("a.md", 1, vec(1, math.Inf(1), 0)), ErrNotFiniteVector)
		require.ErrorIs(t, c.Add("b.md", 1, vec(1, math.Inf(-1), 0)), ErrNotFiniteVector)
		require.Equal(t, 0, c.Len())
	})

	t.Run("a duplicate key", func(t *testing.T) {
		var c VectorSearchCandidates
		require.NoError(t, c.Add("a.md", 1, vec(1, 0)))
		err := c.Add("a.md", 9, vec(0, 1))
		require.ErrorIs(t, err, ErrDuplicateKey)
		require.Equal(t, 1, c.Len(), "the set keeps the first entry and does not update it")
		r, ok := c.Relevance("a.md")
		require.True(t, ok)
		require.Equal(t, 1.0, r)
	})
}

// TestAddAcceptsAndPreservesOrder is the positive case: Add order is the ranking,
// and nothing sorts.
func TestAddAcceptsAndPreservesOrder(t *testing.T) {
	var c VectorSearchCandidates
	require.NoError(t, c.Add("low.md", 0.1, vec(1, 0)))
	require.NoError(t, c.Add("high.md", 0.9, vec(0, 1)))
	require.Equal(t, []string{"low.md", "high.md"}, c.Keys(),
		"the caller's order is the ranking; this type does not second-guess it")
}

// TestAddCopiesTheVector pins the guarantee's lifetime. A set whose contents a
// caller can still rewrite is not a set that guarantees its contents.
func TestAddCopiesTheVector(t *testing.T) {
	v := vec(1, 0)
	var c VectorSearchCandidates
	require.NoError(t, c.Add("a.md", 1, v))
	require.NoError(t, c.Add("b.md", 1, vec(0, 1)))

	v[0], v[1] = math.NaN(), 0 // the caller mutates the slice it handed over

	// Orthogonal vectors, so the redundancy penalty is a real 0 and the selection is
	// well defined. If the set had aliased v, this cosine would be NaN and the
	// selection would depend on comparison accidents.
	sel, err := c.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "b.md"}, sel.Keys())
}

// TestCosineNeedsNoGuards states the consequence of the type's guarantee at the one
// place the old code carried a guard: equal widths and a non-zero norm are
// established by Add, so cosine is a plain computation.
func TestCosineNeedsNoGuards(t *testing.T) {
	require.InDelta(t, 1.0, cosine(vec(1, 0), vec(2, 0)), 1e-12)
	require.InDelta(t, 0.0, cosine(vec(1, 0), vec(0, 3)), 1e-12)
	require.InDelta(t, -1.0, cosine(vec(1, 0), vec(-1, 0)), 1e-12)
}
