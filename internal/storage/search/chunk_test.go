package search

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestAProvisionalCandidateSurvivesEveryStage is the 8cb435c property, restated for
// one candidate set.
//
// A document the vector index does not hold — just written, not yet embedded, or a
// corpus with no embedder at all — produces a candidate with a position and no part
// and no vector. It used to be refused by the crossing between the two candidate
// types, kept in the result and ranked by nothing. There is no crossing now, and no
// vector rule at the gate, so it is ranked with everything else: MMR at the shipped
// lambda takes no cosine, the fusion reads positions, and the reranker reads text.
func TestAProvisionalCandidateSurvivesEveryStage(t *testing.T) {
	q := anyQ(t)
	lex := q.candidates()
	mustSeatNoVector(t, &lex, "just-written.md", 12.0)
	mustSeatNoVector(t, &lex, "also-unindexed.md", 4.0)

	sem := q.candidates()
	mustSeat(t, &sem, "indexed.md", 0.9, unit(1, 0))

	picks, err := lex.MMR(mmrLambda, mmrN)
	require.NoError(t, err)
	require.Equal(t, []string{"just-written.md", "also-unindexed.md"}, picks.Keys(),
		"at the shipped lambda MMR takes no cosine, so a candidate with no vector is not a problem to have")

	semPicks, err := sem.MMR(mmrLambda, mmrN)
	require.NoError(t, err)
	fused, err := semPicks.RRF(picks)
	require.NoError(t, err)
	require.Contains(t, fused.Keys(), "just-written.md",
		"a file the index does not hold must still be ranked; that is what 8cb435c lost")
	require.Equal(t, 3, fused.Len())

	for cd := range fused.All() {
		if cd.Key() == "just-written.md" {
			require.False(t, cd.Chunk().Resolved(),
				"it is still provisional — nothing invented a part for it")
			require.Nil(t, cd.Chunk().Vector())
		}
	}
}

// TestMMRSaysWhatItCannotMeasure. The vector requirement lives where the cosine is
// computed, and it is asked of the whole set before selection begins: a partial
// answer — some rounds measured, some silently scored zero — is a diversification
// that reports having happened.
func TestMMRSaysWhatItCannotMeasure(t *testing.T) {
	q := anyQ(t)
	c := q.candidates()
	mustSeat(t, &c, "has.md", 0.9, unit(1, 0))
	mustSeatNoVector(t, &c, "has-not.md", 0.8)

	_, err := c.MMR(0.5, 0)
	require.ErrorIs(t, err, ErrNilVector)
	require.Contains(t, err.Error(), "has-not.md")

	// The same set at the shipped lambda is fine, because there is no cosine to take.
	out, err := c.MMR(1.0, 0)
	require.NoError(t, err)
	require.Equal(t, c.Keys(), out.Keys())
}

// TestFuseRanksIsTheSameFusionOverKeys. FuseRanks and the candidate fusion must
// produce ONE order. They share rrfK, rrfWeight and rrfBefore, and this asserts the
// consequence by AGREEMENT rather than by re-deriving the arithmetic here — because
// re-deriving it in a test is what let storage's deleted fuseRRF drift from this
// package in the first place.
func TestFuseRanksIsTheSameFusionOverKeys(t *testing.T) {
	a := []string{"x.md", "y.md", "z.md"}
	b := []string{"z.md", "w.md", "x.md"}

	q := anyQ(t)
	av, bv := q.candidates(), q.candidates()
	for i, k := range a {
		mustSeat(t, &av, k, float64(len(a)-i), unit(1, float64(i)))
	}
	for i, k := range b {
		mustSeat(t, &bv, k, float64(len(b)-i), unit(1, float64(i)))
	}

	fused, err := av.RRF(bv)
	require.NoError(t, err)
	require.Equal(t, fused.Keys(), FuseRanks(a, b),
		"the two fusions must produce one order; they share rrfK, rrfWeight and rrfBefore")

	// A key in both inputs appears once, and an empty input leaves the other's order.
	require.Equal(t, []string{"x.md", "y.md", "z.md"}, FuseRanks(a, nil))
	require.Equal(t, []string{"x.md", "y.md", "z.md"}, FuseRanks(nil, a))
	require.Empty(t, FuseRanks(nil, nil))
}
