package ranking

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The lexical set's whole content is what it does NOT do, so that is what this
// asserts: it takes a part and a score, it refuses nothing but a repeated file, and
// there is no vector for a vector rule to have an opinion about.
//
// This is 8cb435c stated as a test. That commit applied a vector-search admission rule
// to a path that performs no vector arithmetic, and a file the index did not yet hold
// stopped being findable. Here that rule cannot be applied on this path: the type has
// no operation that would need it, and no vector either — a candidate here names the
// part its TERMS are in, which is a fact BM25 determines and needs no embedding to
// determine.
func TestLexicalSetTakesEveryFileBM25Ranked(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("nil.md", 0), 5.0))
	require.NoError(t, l.Add(provisionalOf("empty.md", 0), 4.0))
	require.NoError(t, l.Add(provisionalOf("zero.md", 0), 3.0))
	require.NoError(t, l.Add(provisionalOf("nan.md", 0), 2.0))
	require.NoError(t, l.Add(provisionalOf("inf.md", 0), 1.0))
	require.NoError(t, l.Add(provisionalOf("narrow.md", 0), 0.5))

	require.Equal(t, 6, l.Len())
	require.Equal(t, []string{"nil.md", "empty.md", "zero.md", "nan.md", "inf.md", "narrow.md"}, l.Keys(),
		"BM25's order is the ranking, unchanged")
	require.Equal(t, 3.0, l.Relevance("zero.md"))

	// Every one of them holds its file and no vector, so IsValidForVectorSearch is
	// false for all of them — which is not a rejection, it is the reason the
	// conversion exists.
	for cd := range l.All() {
		require.False(t, cd.IsValidForVectorSearch(), "%s", cd.Key())
		require.Equal(t, cd.Key(), cd.Chunk().File().Path(),
			"the key is the chunk's file, derived and not stored beside it")
	}

	// And the vectors those files WOULD be refused for cannot even be named, so the
	// vector set never sees them. Same data, different set, different answer — which
	// is what "the constraint belongs to the set" means, now enforced one layer down:
	// the refusal happens where the vector would enter, not where the candidate does.
	for key, unusable := range map[string][]float64{
		"nil.md": nil, "empty.md": {}, "zero.md": vec(0, 0, 0), "nan.md": vec(1, math.NaN()),
	} {
		_, err := vector.New(unusable)
		require.Error(t, err, "%s", key)
	}
	var v VectorSearchCandidates
	require.ErrorIs(t, v.Add(candNoVector("nil.md", 5.0)), ErrNilVector)
	require.Equal(t, 0, v.Len())
}

// TestLexicalSetStillRefusesADuplicateKey is the one rule it does keep, and it keeps
// it because it is the base's: a ranking is over distinct documents.
func TestLexicalSetStillRefusesADuplicateKey(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("a.md", 0), 9.0))
	require.ErrorIs(t, l.Add(provisionalOf("a.md", 0), 1.0), ErrDuplicateKey)
	require.Equal(t, 1, l.Len())
	require.Equal(t, 9.0, l.Relevance("a.md"), "the set keeps the first entry and does not update it")
}

// TestConversionReturnsBothSides is §3.1's shape: what converted and what did not,
// each in its input's order, with relevances carried across untouched.
func TestConversionReturnsBothSides(t *testing.T) {
	var l LexicalSearchCandidates
	for _, k := range []string{"has.md", "none.md", "also-has.md", "also-none.md"} {
		require.NoError(t, l.Add(provisionalOf(k, 0), 0))
	}
	vectors := map[string][]float64{"has.md": unit(1, 0), "also-has.md": unit(0, 1)}
	chunks := map[string]int{"has.md": 4, "also-has.md": 2}

	accepted, rejected := FromLexicalSearchCandidates(l, func(f document.Chunk) document.Chunk {
		if v, ok := vectors[f.Key()]; ok {
			return chunkWithVec(f.Key(), chunks[f.Key()], v)
		}
		return chunkOf(f.Key(), chunks[f.Key()])
	})

	require.Equal(t, []string{"has.md", "also-has.md"}, accepted.Keys())
	require.Equal(t, []string{"none.md", "also-none.md"}, rejected.Keys())
	require.Equal(t, 2, accepted.Dims(), "the first accepted candidate fixes the width")
	require.Equal(t, 4, l.Len(), "the input is untouched: conversion produces, it does not consume")

	// The chunk comes across with the vector, because they are one fact: this
	// candidate was measured on THAT part of the file.
	got := map[string]int{}
	for cd := range accepted.All() {
		got[cd.Key()] = cd.Chunk().Part().Ordinal()
	}
	require.Equal(t, chunks, got)
}

// TestConversionCarriesRelevanceAndOrder pins that the conversion is a change of
// TYPE and not of ranking: BM25's order and BM25's scores come out the other side.
func TestConversionCarriesRelevanceAndOrder(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("top.md", 0), 9.5))
	require.NoError(t, l.Add(provisionalOf("mid.md", 0), 4.25))
	require.NoError(t, l.Add(provisionalOf("low.md", 0), 0.75))

	accepted, rejected := FromLexicalSearchCandidates(l, func(f document.Chunk) document.Chunk { return chunkWithVec(f.Key(), 0, unit(1, 1)) })
	require.Equal(t, 0, rejected.Len())
	require.Equal(t, []string{"top.md", "mid.md", "low.md"}, accepted.Keys())
	for _, c := range []struct {
		key  string
		want float64
	}{{"top.md", 9.5}, {"mid.md", 4.25}, {"low.md", 0.75}} {
		require.Equal(t, c.want, accepted.Relevance(c.key),
			"%s's BM25 score must survive the conversion", c.key)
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
			// The values either become an EvaluationVector or do not, and that single
			// question replaces the per-set re-application of the same conditions. A
			// lookup cannot even hand the conversion an unusable vector: the closure
			// returns a Chunk, and a chunk holding one cannot be built — so every
			// unusable case arrives as the SAME state, a chunk with no vector.
			ev, eerr := vector.New(tc.vector)
			if tc.usable {
				require.NoError(t, eerr)
			} else {
				require.ErrorIs(t, eerr, tc.sentinel)
			}

			measured := chunkOf("k.md", 0)
			if ev != nil {
				measured = chunkWithVec("k.md", 0, tc.vector)
			}

			var v VectorSearchCandidates
			err := v.Add(Candidate{chunk: measured, relevance: 1})
			if tc.usable {
				require.NoError(t, err)
			} else {
				require.ErrorIs(t, err, ErrNilVector,
					"a candidate that could not be given a vector has none, whatever the vector's fault was")
			}

			var l LexicalSearchCandidates
			require.NoError(t, l.Add(provisionalOf("k.md", 0), 1))
			accepted, rejected := FromLexicalSearchCandidates(l, func(f document.Chunk) document.Chunk { return measured })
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
	require.NoError(t, l.Add(provisionalOf("three.md", 0), 3))
	require.NoError(t, l.Add(provisionalOf("two.md", 0), 2))
	require.NoError(t, l.Add(provisionalOf("also-three.md", 0), 1))

	widths := map[string][]float64{
		"three.md": unit(1, 0, 0), "two.md": unit(0, 1), "also-three.md": unit(0, 0, 1),
	}
	accepted, rejected := FromLexicalSearchCandidates(l, func(f document.Chunk) document.Chunk { return chunkWithVec(f.Key(), 0, widths[f.Key()]) })
	require.Equal(t, []string{"three.md", "also-three.md"}, accepted.Keys())
	require.Equal(t, []string{"two.md"}, rejected.Keys(),
		"a width the set has already fixed is refused, exactly as Add refuses it")
	require.Equal(t, 3, accepted.Dims())
}

// TestConversionTakesTheVectorAndTheChunkTogether replaces the old
// "prefers the candidate's own vector" case, which no longer has a subject: a lexical
// candidate carries no vector, so there is no second source for the conversion to
// choose between. What is left to pin is that the two halves of one measurement arrive
// together and are not separable — the vector the lookup returned and the chunk it
// says that vector came from end up on the same candidate.
func TestConversionTakesTheVectorAndTheChunkTogether(t *testing.T) {
	v := unit(1, 0)
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("a.md", 0), 1))

	accepted, rejected := FromLexicalSearchCandidates(l, func(f document.Chunk) document.Chunk { return chunkWithVec(f.Key(), 7, v) })
	require.Equal(t, 0, rejected.Len())
	require.Equal(t, 1, accepted.Len())
	for cd := range accepted.All() {
		require.Equal(t, 7, cd.Chunk().Part().Ordinal(), "the chunk the lookup named, on the same candidate")
		require.Equal(t, "a.md", cd.Key())
	}
}

// TestConversionWithNoLookupRejectsEverything keeps the nil case total: a caller with
// no index to consult gets the whole ranking back on the rejected side, in its own
// order, rather than a panic or a silently empty result.
//
// It used to accept the one candidate that arrived carrying its own vector. That case
// is gone with the parameter: a lexical candidate has no vector, so with nothing to
// consult there is nothing to convert — which is precisely the no-embedding path, and
// what it should produce is every file BM25 ranked, unranked by cosine and still there.
func TestConversionWithNoLookupRejectsEverything(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("a.md", 0), 2))
	require.NoError(t, l.Add(provisionalOf("b.md", 0), 1))

	accepted, rejected := FromLexicalSearchCandidates(l, nil)
	require.Equal(t, 0, accepted.Len())
	require.Equal(t, []string{"a.md", "b.md"}, rejected.Keys(), "in BM25's order, all of them")
	require.Equal(t, 2.0, rejected.Relevance("a.md"), "with their scores")
}

// TestConversionSharesTheLookedUpArray carries the one-method rule across the new
// boundary: the conversion admits a vector exactly as Add does, which means it takes
// it rather than copying it.
func TestConversionSharesTheLookedUpArray(t *testing.T) {
	v := unit(1, 0)
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("a.md", 0), 1))

	accepted, _ := FromLexicalSearchCandidates(l, func(f document.Chunk) document.Chunk { return chunkWithVec(f.Key(), 0, v) })
	require.Equal(t, 1, accepted.Len())
	require.Same(t, &v[0], &accepted.base.items[0].chunk.Vector().Values()[0],
		"the conversion must not copy: one method on both sides of every admission")
}

// TestTheRejectedSideIsARankingAndNotAList checks the thing that makes returning
// LexicalSearchCandidates worth more than returning []string: the rejects keep their
// scores and their order, so a caller can still rank them by what DID measure them.
func TestTheRejectedSideIsARankingAndNotAList(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("high.md", 0), 8.0))
	require.NoError(t, l.Add(provisionalOf("low.md", 0), 0.5))

	_, rejected := FromLexicalSearchCandidates(l, nil)
	require.Equal(t, []string{"high.md", "low.md"}, rejected.Keys())
	require.Equal(t, 8.0, rejected.Relevance("high.md"))

	// And it is still a lexical set, so it can take another candidate without
	// disturbing what it came from.
	require.NoError(t, rejected.Add(provisionalOf("later.md", 0), 0.1))
	require.Equal(t, 2, l.Len())
}
