package ranking

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// The lexical set's whole content is what it does NOT do, so that is what these
// assert: every vector a VectorSearchCandidates refuses, a LexicalSearchCandidates
// takes, and the only thing it refuses is the one rule every ranking shares.
//
// This is 8cb435c stated as a test. That commit applied a vector-search admission
// rule to a path that performs no vector arithmetic, and a file the index did not yet
// hold stopped being findable. Here that rule cannot be applied on this path, because
// this type has no operation that would need it.
func TestLexicalSetTakesWhatTheVectorSetRefuses(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("nil.md", 5.0, nil))
	require.NoError(t, l.Add("empty.md", 4.0, []float64{}))
	require.NoError(t, l.Add("zero.md", 3.0, vec(0, 0, 0)))
	require.NoError(t, l.Add("nan.md", 2.0, vec(1, math.NaN())))
	require.NoError(t, l.Add("inf.md", 1.0, vec(math.Inf(-1), 1)))
	require.NoError(t, l.Add("narrow.md", 0.5, vec(1)), "widths are not compared: there is nothing to compare them for")

	require.Equal(t, 6, l.Len())
	require.Equal(t, []string{"nil.md", "empty.md", "zero.md", "nan.md", "inf.md", "narrow.md"}, l.Keys(),
		"BM25's order is the ranking, unchanged")
	r, ok := l.Relevance("zero.md")
	require.True(t, ok)
	require.Equal(t, 3.0, r)

	// And each of those same vectors, offered to the vector set, is refused. Same
	// data, different set, different answer — which is what "the constraint belongs
	// to the set" means.
	var v VectorSearchCandidates
	require.ErrorIs(t, v.Add("nil.md", 5.0, nil), ErrNilVector)
	require.ErrorIs(t, v.Add("empty.md", 4.0, []float64{}), ErrEmptyVector)
	require.ErrorIs(t, v.Add("zero.md", 3.0, vec(0, 0, 0)), ErrZeroVector)
	require.ErrorIs(t, v.Add("nan.md", 2.0, vec(1, math.NaN())), ErrNotFiniteVector)
	require.Equal(t, 0, v.Len())
}

// TestLexicalSetStillRefusesADuplicateKey is the one rule it does keep, and it keeps
// it because it is the base's: a ranking is over distinct documents.
func TestLexicalSetStillRefusesADuplicateKey(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("a.md", 9.0, nil))
	require.ErrorIs(t, l.Add("a.md", 1.0, nil), ErrDuplicateKey)
	require.Equal(t, 1, l.Len())
	r, _ := l.Relevance("a.md")
	require.Equal(t, 9.0, r, "the set keeps the first entry and does not update it")
}

// TestConversionReturnsBothSides is §3.1's shape: what converted and what did not,
// each in its input's order, with relevances carried across untouched.
func TestConversionReturnsBothSides(t *testing.T) {
	var l LexicalSearchCandidates
	for _, k := range []string{"has.md", "none.md", "also-has.md", "also-none.md"} {
		require.NoError(t, l.Add(k, 0, nil))
	}
	vectors := map[string][]float64{"has.md": unit(1, 0), "also-has.md": unit(0, 1)}

	accepted, rejected := FromLexicalSearchCandidates(l, func(k string) []float64 { return vectors[k] })

	require.Equal(t, []string{"has.md", "also-has.md"}, accepted.Keys())
	require.Equal(t, []string{"none.md", "also-none.md"}, rejected.Keys())
	require.Equal(t, 2, accepted.Dims(), "the first accepted candidate fixes the width")
	require.Equal(t, 4, l.Len(), "the input is untouched: conversion produces, it does not consume")
}

// TestConversionCarriesRelevanceAndOrder pins that the conversion is a change of
// TYPE and not of ranking: BM25's order and BM25's scores come out the other side.
func TestConversionCarriesRelevanceAndOrder(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("top.md", 9.5, nil))
	require.NoError(t, l.Add("mid.md", 4.25, nil))
	require.NoError(t, l.Add("low.md", 0.75, nil))

	accepted, rejected := FromLexicalSearchCandidates(l, func(string) []float64 { return unit(1, 1) })
	require.Equal(t, 0, rejected.Len())
	require.Equal(t, []string{"top.md", "mid.md", "low.md"}, accepted.Keys())
	for _, c := range []struct {
		key  string
		want float64
	}{{"top.md", 9.5}, {"mid.md", 4.25}, {"low.md", 0.75}} {
		got, ok := accepted.Relevance(c.key)
		require.True(t, ok)
		require.Equal(t, c.want, got, "%s's BM25 score must survive the conversion", c.key)
	}
}

// TestConversionAppliesExactlyTheVectorSetsConstraint is the claim that there is ONE
// rule and not two. Every vector Add refuses, the conversion refuses for the same
// sentinel-worth of reason; the one it accepts, the conversion accepts.
//
// If these two ever diverge, a lexical candidate could enter the fused ranking on
// terms the semantic half's candidates were held to — which is precisely the "four
// commits, four places for one guarantee" failure the package doc describes.
func TestConversionAppliesExactlyTheVectorSetsConstraint(t *testing.T) {
	cases := []struct {
		name     string
		vector   []float64
		usable   bool
		sentinel error
	}{
		{"nil", nil, false, ErrNilVector},
		{"empty", []float64{}, false, ErrEmptyVector},
		{"zero", vec(0, 0), false, ErrZeroVector},
		{"NaN", vec(1, math.NaN()), false, ErrNotFiniteVector},
		{"Inf", vec(1, math.Inf(1)), false, ErrNotFiniteVector},
		{"usable", vec(1, 0), true, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var v VectorSearchCandidates
			err := v.Add("k.md", 1, tc.vector)
			if tc.usable {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, tc.sentinel)
			}

			var l LexicalSearchCandidates
			require.NoError(t, l.Add("k.md", 1, nil))
			accepted, rejected := FromLexicalSearchCandidates(l, func(string) []float64 { return tc.vector })
			require.Equal(t, tc.usable, accepted.Len() == 1,
				"the conversion and Add must agree about %s", tc.name)
			require.Equal(t, tc.usable, rejected.Len() == 0)
		})
	}
}

// TestConversionFixesTheWidthFromTheFirstAccepted covers the one check that depends
// on the set being built rather than on the candidate alone.
func TestConversionFixesTheWidthFromTheFirstAccepted(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("three.md", 3, nil))
	require.NoError(t, l.Add("two.md", 2, nil))
	require.NoError(t, l.Add("also-three.md", 1, nil))

	widths := map[string][]float64{
		"three.md": unit(1, 0, 0), "two.md": unit(0, 1), "also-three.md": unit(0, 0, 1),
	}
	accepted, rejected := FromLexicalSearchCandidates(l, func(k string) []float64 { return widths[k] })
	require.Equal(t, []string{"three.md", "also-three.md"}, accepted.Keys())
	require.Equal(t, []string{"two.md"}, rejected.Keys(),
		"a width the set has already fixed is refused, exactly as Add refuses it")
	require.Equal(t, 3, accepted.Dims())
}

// TestConversionPrefersTheCandidatesOwnVector states the source rule: a retrieval
// that determined a vector has better claim to it than a lookup handed in
// afterwards. Shoka's BM25 half determines none, so in the live flow every candidate
// takes the lookup's — but the rule is decided here rather than left to be a
// coincidence of the caller.
func TestConversionPrefersTheCandidatesOwnVector(t *testing.T) {
	own, looked := unit(1, 0), unit(0, 1)
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("own.md", 1, own))
	require.NoError(t, l.Add("looked.md", 1, nil))

	accepted, rejected := FromLexicalSearchCandidates(l, func(string) []float64 { return looked })
	require.Equal(t, 0, rejected.Len())
	require.Same(t, &own[0], &accepted.base.items[0].vector[0], "its own vector, kept")
	require.Same(t, &looked[0], &accepted.base.items[1].vector[0], "the lookup's, for the one that had none")
}

// TestConversionWithNoLookupRejectsEverythingVectorless keeps the nil case total: a
// caller with no index to consult gets every vectorless candidate back on the
// rejected side rather than a panic or a silently empty ranking.
func TestConversionWithNoLookupRejectsEverythingVectorless(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("a.md", 2, nil))
	require.NoError(t, l.Add("b.md", 1, unit(1, 1)))

	accepted, rejected := FromLexicalSearchCandidates(l, nil)
	require.Equal(t, []string{"b.md"}, accepted.Keys())
	require.Equal(t, []string{"a.md"}, rejected.Keys())
}

// TestConversionSharesTheLookedUpArray carries the one-method rule across the new
// boundary: the conversion admits a vector exactly as Add does, which means it takes
// it rather than copying it.
func TestConversionSharesTheLookedUpArray(t *testing.T) {
	v := unit(1, 0)
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("a.md", 1, nil))

	accepted, _ := FromLexicalSearchCandidates(l, func(string) []float64 { return v })
	require.Equal(t, 1, accepted.Len())
	require.Same(t, &v[0], &accepted.base.items[0].vector[0],
		"the conversion must not copy: one method on both sides of every admission")
}

// TestTheRejectedSideIsARankingAndNotAList checks the thing that makes returning
// LexicalSearchCandidates worth more than returning []string: the rejects keep their
// scores and their order, so a caller can still rank them by what DID measure them.
func TestTheRejectedSideIsARankingAndNotAList(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add("high.md", 8.0, nil))
	require.NoError(t, l.Add("low.md", 0.5, nil))

	_, rejected := FromLexicalSearchCandidates(l, nil)
	require.Equal(t, []string{"high.md", "low.md"}, rejected.Keys())
	r, ok := rejected.Relevance("high.md")
	require.True(t, ok)
	require.Equal(t, 8.0, r)

	// And it is still a lexical set, so it can take another candidate without
	// disturbing what it came from.
	require.NoError(t, rejected.Add("later.md", 0.1, nil))
	require.Equal(t, 2, l.Len())
}
