package ranking

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNewChunkIsTheOnlyWayToNameAPosition covers the constructor for both states: it
// produces a chunk exactly when its arguments name something, and the zero value — which
// is not a chunk — when they do not.
func TestNewChunkIsTheOnlyWayToNameAPosition(t *testing.T) {
	part, err := NewPart(7, 3)
	require.NoError(t, err)

	resolved, err := NewChunk(FileRef{Path: "notes/api.md"}, part, 812, nil)
	require.NoError(t, err)
	require.Equal(t, FileRef{Path: "notes/api.md"}, resolved.File())
	require.True(t, resolved.Resolved())
	require.Equal(t, 7, resolved.Part().Ordinal())
	require.Equal(t, 3, resolved.Part().Offset(), "bytes from the PART's start — the same position, other origin")
	require.Equal(t, 812, resolved.ByteOffset(), "and the byte offset is untouched by the conversion")
	require.Equal(t, "notes/api.md", resolved.Key(), "the key is the path, derived and not stored twice")

	provisional, err := NewChunk(FileRef{Path: "notes/api.md"}, Part{}, 812, nil)
	require.NoError(t, err)
	require.False(t, provisional.Resolved(), "no partition was known")
	require.False(t, provisional.Part().Known())
	require.Equal(t, 812, provisional.ByteOffset(), "bytes from the DOCUMENT's start")
	require.Equal(t, 0, provisional.Part().Offset(),
		"there is no part-relative position without a partition, and it reads 0 rather than pretending")

	first, err := NewChunk(FileRef{Path: "a.md"}, part, 0, nil)
	require.NoError(t, err)
	require.Equal(t, 0, first.ByteOffset(),
		"byte 0 is the start of the document and a perfectly good answer; what it must not also mean is 'unset'")

	_, err = NewChunk(FileRef{}, part, 3, nil)
	require.ErrorIs(t, err, ErrUnnamedChunk, "a position in no document is not a position")
	_, err = NewChunk(FileRef{Path: "a.md"}, part, -1, nil)
	require.ErrorIs(t, err, ErrNegativeOffset)
	_, err = NewPart(-1, 0)
	require.ErrorIs(t, err, ErrNegativeOrdinal, "parts are 0-based positions in document order")
	_, err = NewPart(0, -1)
	require.ErrorIs(t, err, ErrNegativeOffset, "and a byte before a part's own start is not in it")
}

// TestProvisionalIsLegibleFromTheValue is §1's requirement stated as behaviour: telling a
// resolved chunk from an unresolved one takes no convention — no sentinel ordinal, no
// negative to test for, no doc comment the reader has to have read.
//
// The unknown part is a VALUE, not an absence: Part{} is the only Part another package can
// build, and it is what every provisional chunk holds.
func TestProvisionalIsLegibleFromTheValue(t *testing.T) {
	prov := provisionalOf("a.md", 12)
	res := chunkOf("a.md", 4)

	require.False(t, prov.Resolved())
	require.True(t, res.Resolved())

	// Part 0 and "no partition" are different values, which is the confusion the type
	// exists to end.
	zeroPart, err := NewPart(0, 0)
	require.NoError(t, err)
	require.True(t, zeroPart.Known())
	require.Equal(t, 0, zeroPart.Ordinal())
	require.False(t, Part{}.Known())
	require.Equal(t, 0, Part{}.Ordinal(), "reads 0, which is why Known is the question asked first")
	require.NotEqual(t, zeroPart, Part{})
}

// TestTheZeroChunkIsRefusedByEverySet is the rule that keeps "no ranking holds a position
// nothing named" a property of the types. Both sets, because it is the base's: naming a
// position is what BOTH halves owe.
func TestTheZeroChunkIsRefusedByEverySet(t *testing.T) {
	var l LexicalSearchCandidates
	require.ErrorIs(t, l.Add(Chunk{}, 9.0), ErrUnnamedChunk)
	require.Equal(t, 0, l.Len())

	_, err := CalcRelevanceBetween(qv(unit(1, 0)), Chunk{})
	require.ErrorIs(t, err, ErrUnnamedChunk)

	var v VectorSearchCandidates
	require.Error(t, v.Add(Candidate{}))
	require.Equal(t, 0, v.Len())
}

// TestAVectorCandidateNamesAResolvedPart is the invariant the two construction paths
// establish between them: a similarity is between a query and a PART, so a candidate that
// has one names a part of a known partition.
//
// A provisional chunk is not malformed — the lexical set holds them by design — it is
// simply not a thing that has been measured yet, and CalcRelevanceBetween says so with its
// own sentinel rather than by pretending the chunk is broken.
func TestAVectorCandidateNamesAResolvedPart(t *testing.T) {
	prov, perr := NewChunk(FileRef{Path: "a.md"}, Part{}, 12, mustVec(unit(1, 0)))
	require.NoError(t, perr)
	_, err := CalcRelevanceBetween(qv(unit(1, 0)), prov)
	require.ErrorIs(t, err, ErrUnresolvedChunk)

	q := unit(1, 0, 0)
	var v VectorSearchCandidates
	for i, path := range []string{"a.md", "b.md", "c.md"} {
		cd, cerr := CalcRelevanceBetween(qv(q), chunkWithVec(path, i*2, unit(1, float64(i)*0.1, 0)))
		require.NoError(t, cerr)
		require.NoError(t, v.Add(cd))
	}
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("d.md", 9), 3.5))
	converted, _ := FromLexicalSearchCandidates(l, func(prov Chunk) Chunk {
		return chunkWithVec(prov.Key(), 6, unit(0, 1, 0))
	})

	picks, err := v.MMR(1, 0)
	require.NoError(t, err)
	for _, set := range []VectorSearchCandidates{v, picks, converted, picks.RRF(converted)} {
		require.NotZero(t, set.Len())
		for cd := range set.All() {
			require.True(t, cd.Chunk().Resolved(), "%s carries an unresolved position", cd.Key())
			require.Equal(t, cd.Key(), cd.Chunk().File().Path)
			require.GreaterOrEqual(t, cd.Chunk().Part().Ordinal(), 0)
		}
	}
	for cd := range l.All() {
		require.False(t, cd.Chunk().Resolved(), "the lexical set is where provisional positions live")
		require.Equal(t, 9, cd.Chunk().ByteOffset(), "the byte offset its terms were found at, carried")
	}
}

// TestConversionResolvesThePositionItIsGiven is the seam this design turns on: the lookup
// is handed the PROVISIONAL chunk — not a file — and hands back the resolved one with the
// vector of the part it resolved to, from what is meant to be one read.
func TestConversionResolvesThePositionItIsGiven(t *testing.T) {
	var l LexicalSearchCandidates
	require.NoError(t, l.Add(provisionalOf("a.md", 37), 5))
	require.NoError(t, l.Add(provisionalOf("b.md", 4), 3))

	// A partition, as the store would hold it: part 2 of a.md spans lines 30-49, part 0
	// of b.md spans 0-9.
	seen := map[string]int{}
	accepted, rejected := FromLexicalSearchCandidates(l, func(prov Chunk) Chunk {
		seen[prov.Key()] = prov.ByteOffset()
		switch prov.Key() {
		case "a.md":
			return mustChunk(t, "a.md", 2, 7, prov.ByteOffset(), unit(1, 0))
		case "b.md":
			return mustChunk(t, "b.md", 0, 4, prov.ByteOffset(), unit(0, 1))
		}
		return Chunk{}
	})
	require.Equal(t, map[string]int{"a.md": 37, "b.md": 4}, seen,
		"the lookup is given the position to resolve, which is the whole reason it takes a Chunk")
	require.Equal(t, 0, rejected.Len())

	got := map[string][3]int{}
	for cd := range accepted.All() {
		ch := cd.Chunk()
		got[cd.Key()] = [3]int{ch.Part().Ordinal(), ch.Part().Offset(), ch.ByteOffset()}
	}
	require.Equal(t, map[string][3]int{"a.md": {2, 7, 37}, "b.md": {0, 4, 4}}, got,
		"the part, the offset INSIDE it, and the byte offset the scan saw, unchanged")
	require.Equal(t, 5.0, accepted.Relevance("a.md"), "BM25's score still survives the conversion")
}

// TestConversionRefusesWhatDidNotResolve covers the three ways a lookup can fail to
// produce something the vector side may hold. Each sends the candidate back unresolved,
// with its score and its own name, rather than dropping it.
func TestConversionRefusesWhatDidNotResolve(t *testing.T) {
	for _, tc := range []struct {
		name   string
		lookup func(Chunk) Chunk
	}{
		{
			// The index holds no part containing that line. THIS is what
			// disqualification means now, and it replaces "the index holds no vector".
			"no part contains the position",
			func(Chunk) Chunk { return Chunk{} },
		},
		{
			// A chunk that is still provisional. Nothing in the repository does it; a
			// conversion that accepted one would put an unresolved position into a set
			// whose whole promise is that it was measured.
			"the lookup resolved nothing",
			func(prov Chunk) Chunk { return provisionalOf(prov.Key(), 1) },
		},
		{
			// Another document's part: the relevance would be one file's, the vector
			// another's, and the name the second's.
			"the lookup named another file",
			func(Chunk) Chunk { return chunkWithVec("other.md", 2, unit(1, 0)) },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var l LexicalSearchCandidates
			require.NoError(t, l.Add(provisionalOf("wanted.md", 12), 5))

			accepted, rejected := FromLexicalSearchCandidates(l, tc.lookup)
			require.Equal(t, 0, accepted.Len(), "the vector was usable; the position was not resolved")
			require.Equal(t, []string{"wanted.md"}, rejected.Keys())
			require.Equal(t, 5.0, rejected.Relevance("wanted.md"))
			for cd := range rejected.All() {
				require.False(t, cd.Chunk().Resolved(),
					"the rejected side comes back as it went in: unresolved")
				require.Equal(t, 12, cd.Chunk().ByteOffset())
			}
		})
	}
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
		cd, err := CalcRelevanceBetween(qv(unit(1, 0)), chunkWithVec(k, 0, unit(1, float64(i))))
		require.NoError(t, err)
		require.NoError(t, av.Add(cd))
	}
	for i, k := range b {
		cd, err := CalcRelevanceBetween(qv(unit(1, 0)), chunkWithVec(k, 0, unit(1, float64(i))))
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

// mustChunk is chunkOf with a caller-chosen offset inside the part, a caller-chosen
// byte offset in the document, and the vector the part embedded to.
func mustChunk(t *testing.T, path string, ordinal, within, at int, v []float64) Chunk {
	t.Helper()
	part, err := NewPart(ordinal, within)
	require.NoError(t, err)
	ch, err := NewChunk(FileRef{Path: path}, part, at, mustVec(v))
	require.NoError(t, err)
	return ch
}
