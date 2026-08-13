package ranking

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNewChunkIsTheOnlyWayToNameAPart is the type's central claim, asked of the
// constructor: it produces a chunk exactly when its arguments name something, and it
// produces the zero value — which is not a chunk — when they do not.
func TestNewChunkIsTheOnlyWayToNameAPart(t *testing.T) {
	ch, err := NewChunk(FileRef{Path: "notes/api.md"}, 7)
	require.NoError(t, err)
	require.Equal(t, FileRef{Path: "notes/api.md"}, ch.File())
	require.Equal(t, 7, ch.Ordinal())
	require.Equal(t, "notes/api.md", ch.Key(), "the key is the path, derived and not stored twice")

	first, err := NewChunk(FileRef{Path: "a.md"}, 0)
	require.NoError(t, err)
	require.Equal(t, 0, first.Ordinal(),
		"0 is the FIRST part and a perfectly good answer; what it must not also mean is 'unset'")

	_, err = NewChunk(FileRef{}, 3)
	require.ErrorIs(t, err, ErrUnnamedChunk, "a part of no document is not a part")
	_, err = NewChunk(FileRef{Path: ""}, 0)
	require.ErrorIs(t, err, ErrUnnamedChunk)
	_, err = NewChunk(FileRef{Path: "a.md"}, -1)
	require.ErrorIs(t, err, ErrNegativeOrdinal, "ordinals are 0-based positions in document order")
}

// TestTheZeroChunkIsRefusedByEverySet is the other half, and it is the one that
// matters: the zero value is the only Chunk another package can build, so what stops it
// from meaning "unset" inside a ranking is that no ranking will hold it.
//
// Both sets, because the rule is the base's — see Candidates.admit. It is not a vector
// rule and the lexical set is not exempt from it: naming a part is what BOTH halves owe.
func TestTheZeroChunkIsRefusedByEverySet(t *testing.T) {
	var l LexicalSearchCandidates
	require.ErrorIs(t, l.Add(Chunk{}, 9.0), ErrUnnamedChunk)
	require.Equal(t, 0, l.Len())

	// The vector side cannot even be handed one: CalcRelevanceBetween refuses before a
	// candidate exists, so there is nothing to offer Add.
	_, err := CalcRelevanceBetween(unit(1, 0), unit(1, 0), Chunk{})
	require.ErrorIs(t, err, ErrUnnamedChunk)

	// And the zero CANDIDATE — the one another package can write — carries the zero
	// chunk, so the same rule catches it from the other direction.
	var v VectorSearchCandidates
	require.Error(t, v.Add(Candidate{}))
	require.Equal(t, 0, v.Len())
}

// TestEveryCandidateInARankingNamesAPart states the property as a caller would use it,
// over both construction paths and every stage: whatever a set hands out, its chunk
// names a document and a part of it.
func TestEveryCandidateInARankingNamesAPart(t *testing.T) {
	q := unit(1, 0, 0)

	var v VectorSearchCandidates
	for i, path := range []string{"a.md", "b.md", "c.md"} {
		cd, err := CalcRelevanceBetween(q, unit(1, float64(i)*0.1, 0), chunkOf(path, i*2))
		require.NoError(t, err)
		require.NoError(t, v.Add(cd))
	}
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(chunkOf("d.md", 4), 3.5))
	converted, _ := FromLexicalSearchCandidates(l, func(f FileRef) ([]float64, Chunk) {
		return unit(0, 1, 0), chunkOf(f.Path, 6)
	})

	picks, err := v.MMR(1, 0)
	require.NoError(t, err)
	for _, set := range []VectorSearchCandidates{v, picks, converted, picks.RRF(converted)} {
		require.NotZero(t, set.Len())
		for cd := range set.All() {
			require.True(t, cd.Chunk().names(), "%s names no document", cd.Key())
			require.Equal(t, cd.Key(), cd.Chunk().File().Path)
			require.GreaterOrEqual(t, cd.Chunk().Ordinal(), 0)
		}
	}
	for cd := range l.All() {
		require.True(t, cd.Chunk().names())
		require.Equal(t, 4, cd.Chunk().Ordinal(), "the part BM25's terms are in, carried")
	}
}

// TestConversionRefusesALookupNamingAnotherFile pins the check the conversion gained
// when the lookup started returning a whole Chunk rather than an ordinal.
//
// A lookup that returns a part of a DIFFERENT document would produce a candidate whose
// relevance is BM25's score for one file, whose vector is another file's, and whose
// name is the second — a measurement of one document filed under another. R9 forbids
// the package from doing that by assignment; this is the same rule where the value
// crosses the boundary.
func TestConversionRefusesALookupNamingAnotherFile(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(chunkOf("wanted.md", 0), 5))

	accepted, rejected := FromLexicalSearchCandidates(l, func(FileRef) ([]float64, Chunk) {
		return unit(1, 0), chunkOf("other.md", 2)
	})
	require.Equal(t, 0, accepted.Len(), "the vector was usable; the chunk was not this file's")
	require.Equal(t, []string{"wanted.md"}, rejected.Keys(),
		"and it comes back under its own name, with its own score, as every rejection does")
	require.Equal(t, 5.0, rejected.Relevance("wanted.md"))
}

// TestFuseRanksIsTheSameFusionOverKeys checks the function OrderHybrid uses against the
// candidate fusion it is a sibling of: same constant, same weight, same order.
//
// It is asserted by AGREEMENT rather than by re-deriving the arithmetic here, because
// re-deriving it in a test is what let storage's deleted fuseRRF drift from this
// package in the first place.
func TestFuseRanksIsTheSameFusionOverKeys(t *testing.T) {
	a := []string{"x.md", "y.md", "z.md"}
	b := []string{"z.md", "w.md", "x.md"}

	var av, bv VectorSearchCandidates
	for i, k := range a {
		cd, err := CalcRelevanceBetween(unit(1, 0), unit(1, float64(i)), chunkOf(k, 0))
		require.NoError(t, err)
		require.NoError(t, av.Add(cd))
	}
	for i, k := range b {
		cd, err := CalcRelevanceBetween(unit(1, 0), unit(1, float64(i)), chunkOf(k, 0))
		require.NoError(t, err)
		require.NoError(t, bv.Add(cd))
	}

	require.Equal(t, av.RRF(bv).Keys(), FuseRanks(a, b),
		"the two fusions must produce one order; they share rrfK, rrfWeight and rrfBefore")

	// A key in both inputs appears once, and an empty input leaves the other's order.
	require.Equal(t, []string{"x.md", "y.md", "z.md"}, FuseRanks(a, nil))
	require.Equal(t, []string{"x.md", "y.md", "z.md"}, FuseRanks(nil, a))
	require.Empty(t, FuseRanks(nil, nil))
}
