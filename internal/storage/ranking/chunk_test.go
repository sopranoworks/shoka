package ranking

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// TestTheZeroChunkIsRefusedByEverySet is the rule that keeps "no ranking holds a position
// nothing named" a property of the types. Both sets, because it is the base's: naming a
// position is what BOTH halves owe.
func TestTheZeroChunkIsRefusedByEverySet(t *testing.T) {
	var l LexicalSearchCandidates
	require.ErrorIs(t, l.Add(document.Chunk{}, 9.0), ErrUnnamedChunk)
	require.Equal(t, 0, l.Len())

	_, err := CalcRelevanceBetween(qv(unit(1, 0)), document.Chunk{})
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
	// A provisional chunk cannot carry a vector any more — NewChunk no longer takes
	// one — so the refusal is exercised on the state that exists: named, unresolved.
	// Resolution is checked before the vector, so the sentinel is the same.
	prov, perr := document.NewChunk(document.FileRef{Path: "a.md"}, document.Part{}, 12)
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
	converted, _ := FromLexicalSearchCandidates(l, func(prov document.Chunk) document.Chunk {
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
	accepted, rejected := FromLexicalSearchCandidates(l, func(prov document.Chunk) document.Chunk {
		seen[prov.Key()] = prov.ByteOffset()
		switch prov.Key() {
		case "a.md":
			return mustChunk(t, "a.md", 2, 7, prov.ByteOffset(), unit(1, 0))
		case "b.md":
			return mustChunk(t, "b.md", 0, 4, prov.ByteOffset(), unit(0, 1))
		}
		return document.Chunk{}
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
		lookup func(document.Chunk) document.Chunk
	}{
		{
			// The index holds no part containing that line. THIS is what
			// disqualification means now, and it replaces "the index holds no vector".
			"no part contains the position",
			func(document.Chunk) document.Chunk { return document.Chunk{} },
		},
		{
			// A chunk that is still provisional. Nothing in the repository does it; a
			// conversion that accepted one would put an unresolved position into a set
			// whose whole promise is that it was measured.
			"the lookup resolved nothing",
			func(prov document.Chunk) document.Chunk { return provisionalOf(prov.Key(), 1) },
		},
		{
			// Another document's part: the relevance would be one file's, the vector
			// another's, and the name the second's.
			"the lookup named another file",
			func(document.Chunk) document.Chunk { return chunkWithVec("other.md", 2, unit(1, 0)) },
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
// byte offset in the document, and the vector the part embedded to — built the way a
// vector-carrying chunk is built now: stored, then resolved. The span's StartByte is
// derived so that resolving at `at` lands the within-part offset on `within`.
func mustChunk(t *testing.T, path string, ordinal, within, at int, v []float64) document.Chunk {
	t.Helper()
	stored, err := document.NewStoredChunk(document.FileRef{Path: path}, ordinal,
		document.Span{StartByte: at - within}, mustVec(v))
	require.NoError(t, err)
	ch, err := stored.ResolvedAt(at)
	require.NoError(t, err)
	return ch
}
