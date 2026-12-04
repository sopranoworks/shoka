package search

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestAProvisionalCandidateSurvivesEveryStage is the property that a file the index
// does not hold stays findable, for one candidate set.
//
// A document the vector index does not hold — just written, not yet embedded, or a
// corpus with no embedder at all — produces a candidate with a position and no part
// and no vector. It used to be refused by the crossing between the two candidate
// types, kept in the result and ranked by nothing. There is no crossing now, and no
// vector rule at the gate, so it is ranked with everything else: MMR at the shipped
// lambda measures no resemblance FOR it and therefore declines it for none, the fusion
// reads positions, and the reranker reads text.
func TestAProvisionalCandidateSurvivesEveryStage(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAProvisionalCandidateSurvivesEveryStage")()
	q := anyQ(t)
	lex := seatedSet(q)
	mustSeatNoVector(t, &lex, "just-written.md", 12.0)
	mustSeatNoVector(t, &lex, "also-unindexed.md", 4.0)

	sem := seatedSet(q)
	mustSeat(t, &sem, "indexed.md", 0.9, unit(1, 0))

	picks, err := lex.MMR(mmrLambda, additions(0))
	require.NoError(t, err)
	require.Equal(t, []string{"just-written.md", "also-unindexed.md"}, picks.Keys(),
		"a candidate no cosine can be taken of is selected on its relevance like any other")

	semPicks, err := sem.MMR(mmrLambda, additions(0))
	require.NoError(t, err)
	fused, err := semPicks.RRF(picks)
	require.NoError(t, err)
	require.Contains(t, fused.Keys(), "just-written.md",
		"a file the index does not hold must still be ranked")
	require.Equal(t, 3, fused.Len())

	for cd := range fused.All() {
		if cd.Key() == "just-written.md" {
			require.False(t, cd.Chunk().Resolved(),
				"it is still provisional — nothing invented a part for it")
			require.Nil(t, cd.Chunk().Vector())
		}
	}
}

// TestMMRDoesNotRefuseASetItCannotFullyMeasure is the rule that keeps an unindexed
// file from failing a search at the diversification stage.
//
// The term half's candidates are located chunks, and a document the vector index does
// not hold is located at no position and carries no vector. A set-level vector
// requirement would therefore fail EVERY search over a corpus holding one
// unindexed file, the moment lambda leaves 1 — a search dying of a document it is
// supposed to find. The requirement is per pair instead: a candidate no cosine can be
// taken of carries no redundancy penalty, so it is selected on its relevance.
func TestMMRDoesNotRefuseASetItCannotFullyMeasure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMRDoesNotRefuseASetItCannotFullyMeasure")()
	q := anyQ(t)
	c := seatedSet(q)
	mustSeat(t, &c, "has.md", 0.9, unit(1, 0))
	mustSeatNoVector(t, &c, "has-not.md", 0.8)

	out, err := c.MMR(0.5, 0)
	require.NoError(t, err, "one unmeasurable candidate must not refuse the whole selection")
	require.Equal(t, []string{"has.md", "has-not.md"}, out.Keys())

	// And it is not merely tolerated: with a near-duplicate of the top pick present,
	// the unmeasurable candidate is preferred over it, because a resemblance nobody
	// could measure is not a resemblance.
	d := seatedSet(q)
	mustSeat(t, &d, "top.md", 0.9, unit(1, 0))
	mustSeat(t, &d, "copy.md", 0.89, unit(1, 0))
	mustSeatNoVector(t, &d, "unindexed.md", 0.10)

	picked, err := d.MMR(0.5, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"top.md", "unindexed.md"}, picked.Keys(),
		"the copy is declined for resembling the top pick; the unmeasurable one is not")
}
