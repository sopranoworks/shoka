package ranking

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCalcRelevanceBetweenComputesTheCosine is the positive case: what comes back is
// the similarity of the two vectors, under the caller's key, carrying the vector it
// was measured with.
func TestCalcRelevanceBetweenComputesTheCosine(t *testing.T) {
	q := unit(1, 0, 0)
	for _, tc := range []struct {
		name string
		v    []float64
		want float64
	}{
		{"identical", unit(1, 0, 0), 1},
		{"orthogonal", unit(0, 1, 0), 0},
		{"opposite", unit(-1, 0, 0), -1},
		{"partial", unit(1, 1, 0), 1 / math.Sqrt2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cd, err := CalcRelevanceBetween(qv(q), nv("a.md", tc.v), chunkOf("a.md", 0))
			require.NoError(t, err)
			require.InDelta(t, tc.want, cd.relevance, 1e-12)
			require.Equal(t, "a.md", cd.Key())
			require.Equal(t, "a.md", cd.Key())
			require.Same(t, &tc.v[0], &cd.embedding.vector[0],
				"the candidate carries the vector it was measured with, uncopied")
		})
	}
}

// TestCalcRelevanceBetweenIsTheOnlyWayToScoreAVectorCandidate states the guarantee in
// terms of what a set ends up holding: the relevance in the set is the cosine, not a
// number the caller chose, because the caller never gets to choose one.
func TestCalcRelevanceBetweenIsTheOnlyWayToScoreAVectorCandidate(t *testing.T) {
	q := unit(1, 0)
	var c VectorSearchCandidates
	for _, v := range [][]float64{unit(1, 0), unit(1, 1), unit(0, 1)} {
		key := string(rune('a' + len(c.Keys())))
		cd, err := CalcRelevanceBetween(qv(q), nv(key, v), chunkOf(key, 0))
		require.NoError(t, err)
		require.NoError(t, c.Add(cd))
	}
	require.InDelta(t, 1.0, c.Relevance("a"), 1e-12)
	require.InDelta(t, 1/math.Sqrt2, c.Relevance("b"), 1e-12)
	require.InDelta(t, 0.0, c.Relevance("c"), 1e-12)
}

// TestCalcRelevanceBetweenRejects covers every condition under which the computation is
// not possible — which, since the layer below was extracted, is a SHORTER list than it
// was.
//
// The four conditions that are properties of one vector — missing, empty, non-finite, no
// norm — are gone from here. They did not become unchecked; they became impossible to
// present, because an Embedding cannot be built from a vector that fails them
// (TestNewEmbeddingIsTheOnlyWayToNameAVector). What is left is what is a property of the
// PAIR or of the chunk.
func TestCalcRelevanceBetweenRejects(t *testing.T) {
	good := unit(1, 0, 0)

	t.Run("a width the query cannot be compared to", func(t *testing.T) {
		_, err := CalcRelevanceBetween(qv(good), nv("a.md", vec(1, 0)), chunkOf("a.md", 0))
		require.ErrorIs(t, err, ErrDimensionMismatch)
	})

	t.Run("a chunk that names nothing", func(t *testing.T) {
		_, err := CalcRelevanceBetween(qv(good), nv("a.md", good), Chunk{})
		require.ErrorIs(t, err, ErrUnnamedChunk)
	})

	t.Run("a chunk with no partition", func(t *testing.T) {
		_, err := CalcRelevanceBetween(qv(good), nv("a.md", good), provisionalOf("a.md", 4))
		require.ErrorIs(t, err, ErrUnresolvedChunk)
	})

	t.Run("no vector at all", func(t *testing.T) {
		_, err := CalcRelevanceBetween(qv(good), Embedding{}, chunkOf("a.md", 0))
		require.ErrorIs(t, err, ErrNilVector)
		_, err = CalcRelevanceBetween(Embedding{}, nv("a.md", good), chunkOf("a.md", 0))
		require.ErrorIs(t, err, ErrNilVector)
	})

	// The one this layer made expressible. Before the vector carried a key, a chunk
	// naming one file beside a vector belonging to another was a call nothing could
	// object to — see the semantic half's missing-map-entry case.
	t.Run("a vector belonging to another file", func(t *testing.T) {
		_, err := CalcRelevanceBetween(qv(good), nv("other.md", good), chunkOf("a.md", 0))
		require.ErrorIs(t, err, ErrMismatchedEmbedding)
		require.Contains(t, err.Error(), "a.md")
		require.Contains(t, err.Error(), "other.md")
	})

	// A rejection produces no candidate at all, rather than one with a relevance
	// standing in for the computation that did not happen.
	cd, err := CalcRelevanceBetween(qv(good), Embedding{}, chunkOf("a.md", 0))
	require.Error(t, err)
	require.Equal(t, Candidate{}, cd)
	require.False(t, cd.IsValidForVectorSearch(),
		"and the zero candidate is exactly what Add refuses, so a dropped error cannot smuggle one in")
}

// TestIsValidForVectorSearch is the candidate's own answer, and the four conditions it
// covers. What it deliberately does NOT cover is width, which no candidate can know on
// its own — see TestTheSetOwnsTheWidthRequirement.
func TestIsValidForVectorSearch(t *testing.T) {
	require.True(t, cand("a.md", 1, vec(1, 0)).IsValidForVectorSearch())
	require.True(t, cand("a.md", 1, vec(-1, 0, 0.5)).IsValidForVectorSearch(),
		"negative components are fine: a cosine lives in [-1, 1]")

	// The four conditions that used to be asked here are asked at the constructor now
	// (TestNewEmbeddingIsTheOnlyWayToNameAVector), and they collapse to ONE state on
	// this side: a candidate that was given no embedding, because none could be made.
	require.False(t, candNoVector("a.md", 1).IsValidForVectorSearch())
	for _, unusable := range [][]float64{nil, {}, vec(0, 0), vec(1, math.NaN()), vec(1, math.Inf(-1))} {
		_, err := NewEmbedding("a.md", unusable)
		require.Error(t, err, "a vector with no cosine must not become an embedding")
	}

	require.False(t, Candidate{}.IsValidForVectorSearch(),
		"the zero value is the one another package can build, and it is not valid")
}

// TestTheSetOwnsTheWidthRequirement is the other half of the split: a candidate that
// is perfectly valid on its own is still refused by a set that has fixed a different
// width, because a width is a fact about a ranking and not about a member of one.
func TestTheSetOwnsTheWidthRequirement(t *testing.T) {
	narrow := cand("narrow.md", 1, vec(1, 0))
	require.True(t, narrow.IsValidForVectorSearch(),
		"nothing about this candidate is wrong; it is only wrong for THIS set")

	var c VectorSearchCandidates
	require.NoError(t, c.Add(cand("wide.md", 1, vec(1, 0, 0))))
	require.Equal(t, 3, c.Dims(), "the first admitted candidate fixes the width")
	require.ErrorIs(t, c.Add(narrow), ErrDimensionMismatch)
	require.Equal(t, 1, c.Len())

	// And an empty set fixes nothing, so the same candidate goes in.
	var fresh VectorSearchCandidates
	require.NoError(t, fresh.Add(narrow))
	require.Equal(t, 2, fresh.Dims())
}

// TestRelevanceIsNeverAbsent pins §1's premise as behaviour: every candidate a set can
// hold carries a relevance, whichever of the two construction paths made it, and the
// accessor returns it without asking the caller to reason about a state the type
// cannot be in.
//
// A key the set does not hold reads 0. That is the one case the removed bool
// distinguished, and it is a different question — "is this key here" — which Keys()
// answers for the callers that ask it.
func TestRelevanceIsNeverAbsent(t *testing.T) {
	q := unit(1, 0)

	computed, err := CalcRelevanceBetween(qv(q), nv("computed.md", unit(1, 1)), chunkOf("computed.md", 0))
	require.NoError(t, err)
	var v VectorSearchCandidates
	require.NoError(t, v.Add(computed))
	require.InDelta(t, 1/math.Sqrt2, v.Relevance("computed.md"), 1e-12)

	var l LexicalSearchCandidates
	require.NoError(t, l.Add(chunkOf("bm25.md", 0), 7.5))
	require.Equal(t, 7.5, l.Relevance("bm25.md"), "BM25's own score, carried")

	carried, _ := FromLexicalSearchCandidates(l, func(f Chunk) ([]float64, Chunk) { return unit(0, 1), chunkOf(f.Key(), 0) })
	require.Equal(t, 7.5, carried.Relevance("bm25.md"),
		"the conversion carries the score across rather than computing a second one")

	require.Equal(t, 0.0, v.Relevance("absent.md"))
	require.NotContains(t, v.Keys(), "absent.md",
		"which key the set holds is the separate question, and this is what answers it")
}
