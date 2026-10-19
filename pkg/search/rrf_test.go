package search

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// rr is the reciprocal rank contribution of position i (0-based).
func rr(i int) float64 { return 1.0 / float64(rrfK+i+1) }

// TestRRF_FusesByRank. The result's evaluation is the fused score — neither input's
// scale survives — and it is the same C, so it can go straight back into MMR or the
// reranker.
func TestRRF_FusesByRank(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRRF_FusesByRank")()
	q := anyQ(t)
	sem, lex := seatedSet(q), seatedSet(q)
	mustSeat(t, &sem, "a.md", 0.90, unit(1, 0))
	mustSeat(t, &sem, "b.md", 0.80, unit(0, 1))
	mustSeat(t, &lex, "b.md", 12.5, unit(0, 1))
	mustSeat(t, &lex, "c.md", 9.0, unit(1, 1))

	fused, err := sem.RRF(lex)
	require.NoError(t, err)
	require.Equal(t, []string{"b.md", "a.md", "c.md"}, fused.Keys(),
		"b.md is the only key both retrievals rank, so it leads despite being second in each")

	require.InDelta(t, rr(1)+rr(0), fused.evaluation("b.md"), 1e-15)
	require.InDelta(t, rr(0), fused.evaluation("a.md"), 1e-15)
}

// TestRRF_SharedKeyTakesTheFirstInputsCandidate pins the merge rule as a rule rather
// than as whatever the loop happened to do. It is positional so that the fused set's
// contents never depend on which retrieval measured a document better.
func TestRRF_SharedKeyTakesTheFirstInputsCandidate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRRF_SharedKeyTakesTheFirstInputsCandidate")()
	q := anyQ(t)
	a, b := seatedSet(q), seatedSet(q)
	mustSeat(t, &a, "shared.md", 0.9, unit(1, 0))
	mustSeat(t, &b, "shared.md", 5.0, unit(0, 1))
	mustSeat(t, &b, "other.md", 4.0, unit(1, 0))

	fused, err := a.RRF(b)
	require.NoError(t, err)
	require.Equal(t, 2, fused.Len(), "a shared key gets ONE entry, not two")

	// The assertion is behavioural: shared.md is a's (1,0), identical to other.md, so
	// once shared.md is selected other.md carries a redundancy penalty of 1. Had the
	// vector been b's (0,1) the penalty would be 0 and the order would not move.
	sel, err := fused.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"shared.md", "other.md"}, sel.Keys())
}

// TestRRF_OrdersByScoreThenKey. The tie-break is the key, not the input position,
// so a.RRF(b) and b.RRF(a) agree wherever their scores do.
func TestRRF_OrdersByScoreThenKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRRF_OrdersByScoreThenKey")()
	q := anyQ(t)
	a, b := seatedSet(q), seatedSet(q)
	mustSeat(t, &a, "z.md", 0.9, unit(1, 0))
	mustSeat(t, &b, "y.md", 9.0, unit(0, 1))

	ab, err := a.RRF(b)
	require.NoError(t, err)
	require.Equal(t, []string{"y.md", "z.md"}, ab.Keys(),
		"both are ranked first in one input, so the scores tie and the key decides")
	ba, err := b.RRF(a)
	require.NoError(t, err)
	require.Equal(t, ab.Keys(), ba.Keys())
}

// TestRRFOfNothingWithSomethingIsThatSomething is the arithmetic the two derivations
// rest on: a search that could not embed is ToClex, not a damaged ToCvec, because
// RRF(∅, lexical) = lexical falls out of the sum rather than out of a branch.
//
// An empty input contributes no term to any key's total, so every key's score is the
// one weight its own position earned it — 1/(rrfK+i+1), strictly decreasing in i — and
// the fused order is therefore the input's order, member for member.
func TestRRFOfNothingWithSomethingIsThatSomething(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRRFOfNothingWithSomethingIsThatSomething")()
	q := anyQ(t)
	lex, empty := seatedSet(q), seatedSet(q)
	mustSeatNoVector(t, &lex, "a.md", 12.0)
	mustSeatNoVector(t, &lex, "b.md", 8.0)
	mustSeatNoVector(t, &lex, "c.md", 3.0)

	fromEmpty, err := empty.RRF(lex)
	require.NoError(t, err)
	require.Equal(t, lex.Keys(), fromEmpty.Keys(),
		"the fusion of nothing with a ranking is that ranking, member for member and in order")

	// And the arithmetic, stated as arithmetic: each key's fused score is exactly the
	// weight of its own position, which is what makes the order identical rather than
	// merely similar.
	for i, k := range fromEmpty.Keys() {
		require.InDelta(t, rr(i), fromEmpty.evaluation(k), 1e-15,
			"position %d of the surviving input", i)
	}

	// The receiver-side case is the same statement with the operands swapped, and it
	// goes through the same arithmetic — there is no early return for an empty side,
	// which is what makes this an identity of the fusion rather than a branch beside
	// it. The evaluation becomes the fused score, as it does for every RRF.
	toEmpty, err := lex.RRF(empty)
	require.NoError(t, err)
	require.Equal(t, lex.Keys(), toEmpty.Keys())
	require.InDelta(t, rr(0), toEmpty.evaluation("a.md"), 1e-15)

	both, err := empty.RRF(empty)
	require.NoError(t, err)
	require.Equal(t, 0, both.Len())
}

// TestRRFNeedsNoVector. The fusion reads positions; the candidates here carry none
// and the fusion is unaffected. It is what lets one C serve both derivations.
func TestRRFNeedsNoVector(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRRFNeedsNoVector")()
	q := anyQ(t)
	a, b := seatedSet(q), seatedSet(q)
	mustSeatNoVector(t, &a, "a.md", 5)
	mustSeatNoVector(t, &b, "a.md", 4)
	mustSeatNoVector(t, &b, "b.md", 3)

	fused, err := a.RRF(b)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "b.md"}, fused.Keys())
	require.InDelta(t, rr(0)+rr(0), fused.evaluation("a.md"), 1e-15)
}
