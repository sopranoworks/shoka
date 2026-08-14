package document

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// The chunk-level tests moved here with the type; their bodies are the ranking
// package's, unedited. The set-level halves of what they used to sit beside —
// admission refusing the zero chunk, conversion resolving positions — stayed in
// ranking, where the sets are.

// mustVec settles a test vector's norm, panicking on a fixture that cannot build its
// own inputs; a test that means to exercise a REFUSAL calls vector.New directly.
func mustVec(v []float64) *vector.EvaluationVector {
	e, err := vector.New(v)
	if err != nil {
		panic(err)
	}
	return e
}

// chunkOf is a RESOLVED chunk — part `ordinal`, at its start — carrying NO vector,
// with the errors turned into a panic, for tests that supply literal paths and
// literal ordinals. A genuine rejection here would be a bug in the fixture, and a
// panic is the right report for one.
func chunkOf(path string, ordinal int) Chunk {
	part, err := NewPart(ordinal, 0)
	if err != nil {
		panic(err)
	}
	ch, err := NewChunk(FileRef{Path: path}, part, 0, nil)
	if err != nil {
		panic(err)
	}
	return ch
}

// provisionalOf is the other state: a BYTE position in a document with no partition
// and no vector, which is what the lexical half produces and what the conversion
// resolves.
func provisionalOf(path string, at int) Chunk {
	ch, err := NewChunk(FileRef{Path: path}, Part{}, at, nil)
	if err != nil {
		panic(err)
	}
	return ch
}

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

// TestTheVectorIsSharedNotCopied is the promise every re-emission depends on,
// asserted at the seam this package controls: a chunk takes the *EvaluationVector it
// is given, and the vector's own backing array is the producer's — pkg/vector's
// same-named test pins the constructor half, and this pins the carry.
func TestTheVectorIsSharedNotCopied(t *testing.T) {
	v := []float64{1, 2, 3}
	ev := mustVec(v)
	ch, err := NewChunk(FileRef{Path: "a.md"}, Part{}, 0, ev)
	require.NoError(t, err)
	require.Same(t, ev, ch.Vector(), "NewChunk takes the vector; it does not copy it")
	require.Same(t, &v[0], &ch.Vector().Values()[0],
		"and the values are the caller's own array, end to end")
}
