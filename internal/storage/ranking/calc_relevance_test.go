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
			cd, err := CalcRelevanceBetween(q, tc.v, FileRef{Path: "a.md"}, 0)
			require.NoError(t, err)
			require.InDelta(t, tc.want, cd.relevance, 1e-12)
			require.Equal(t, "a.md", cd.Key())
			require.Equal(t, "a.md", cd.File().Path)
			require.Same(t, &tc.v[0], &cd.vector[0],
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
		cd, err := CalcRelevanceBetween(q, v, FileRef{Path: string(rune('a' + len(c.Keys())))}, 0)
		require.NoError(t, err)
		require.NoError(t, c.Add(cd))
	}
	require.InDelta(t, 1.0, c.Relevance("a"), 1e-12)
	require.InDelta(t, 1/math.Sqrt2, c.Relevance("b"), 1e-12)
	require.InDelta(t, 0.0, c.Relevance("c"), 1e-12)
}

// TestCalcRelevanceBetweenRejects covers every condition under which the computation
// is not possible — which is the same list as "not valid for vector search", because
// they are the same conditions, asked of the operands rather than of a set member.
//
// The sentinels are the ones that existed before this function did: a caller that
// distinguished them still can, and errors.Is is what it uses.
func TestCalcRelevanceBetweenRejects(t *testing.T) {
	good := unit(1, 0, 0)

	t.Run("the candidate's vector", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			v    []float64
			want error
		}{
			{"nil", nil, ErrNilVector},
			{"empty", []float64{}, ErrEmptyVector},
			{"zero", vec(0, 0, 0), ErrZeroVector},
			{"NaN", vec(1, math.NaN(), 0), ErrNotFiniteVector},
			{"Inf", vec(1, 0, math.Inf(1)), ErrNotFiniteVector},
			{"a different width", vec(1, 0), ErrDimensionMismatch},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := CalcRelevanceBetween(good, tc.v, FileRef{Path: "a.md"}, 0)
				require.ErrorIs(t, err, tc.want)
			})
		}
	})

	// The query is checked too, and per call. It would be cheaper to check it once
	// per search and trust it here; a function that trusted one of its arguments
	// would be a rule established somewhere else, which is the whole history the
	// package doc describes.
	t.Run("the query vector", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			q    []float64
			want error
		}{
			{"nil", nil, ErrNilVector},
			{"empty", []float64{}, ErrEmptyVector},
			{"zero", vec(0, 0, 0), ErrZeroVector},
			{"NaN", vec(math.NaN(), 0, 0), ErrNotFiniteVector},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := CalcRelevanceBetween(tc.q, good, FileRef{Path: "a.md"}, 0)
				require.ErrorIs(t, err, tc.want)
			})
		}
	})

	// A rejection produces no candidate at all, rather than one with a relevance
	// standing in for the computation that did not happen.
	cd, err := CalcRelevanceBetween(good, nil, FileRef{Path: "a.md"}, 0)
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

	require.False(t, cand("a.md", 1, nil).IsValidForVectorSearch())
	require.False(t, cand("a.md", 1, []float64{}).IsValidForVectorSearch())
	require.False(t, cand("a.md", 1, vec(0, 0)).IsValidForVectorSearch())
	require.False(t, cand("a.md", 1, vec(1, math.NaN())).IsValidForVectorSearch())
	require.False(t, cand("a.md", 1, vec(1, math.Inf(-1))).IsValidForVectorSearch())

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

	computed, err := CalcRelevanceBetween(q, unit(1, 1), FileRef{Path: "computed.md"}, 0)
	require.NoError(t, err)
	var v VectorSearchCandidates
	require.NoError(t, v.Add(computed))
	require.InDelta(t, 1/math.Sqrt2, v.Relevance("computed.md"), 1e-12)

	var l LexicalSearchCandidates
	require.NoError(t, l.Add(FileRef{Path: "bm25.md"}, 7.5))
	require.Equal(t, 7.5, l.Relevance("bm25.md"), "BM25's own score, carried")

	carried, _ := FromLexicalSearchCandidates(l, func(FileRef) ([]float64, int) { return unit(0, 1), 0 })
	require.Equal(t, 7.5, carried.Relevance("bm25.md"),
		"the conversion carries the score across rather than computing a second one")

	require.Equal(t, 0.0, v.Relevance("absent.md"))
	require.NotContains(t, v.Keys(), "absent.md",
		"which key the set holds is the separate question, and this is what answers it")
}
