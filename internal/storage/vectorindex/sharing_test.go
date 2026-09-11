package vectorindex

import (
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestAFilesChunksHoldOneReference pins "one FileRef per file, not one per record" by
// a MECHANISM: pointer identity. Two chunks of one file hold the same *FileRef —
// require.Same, not equality of contents — and chunks of different files hold
// distinct ones, on both decode routes (the per-file read and the whole-corpus walk).
// If a decode path went back to constructing per record, contents would still be
// equal and this would fail on identity.
func TestAFilesChunksHoldOneReference(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAFilesChunksHoldOneReference")()
	dir := t.TempDir()
	p := filepath.Join(dir, "test.vector.db")
	st, err := Create(p, "ns", "proj", "m", 2)
	require.NoError(t, err)
	defer st.Close()

	require.NoError(t, st.PutFileChunks("2026-08-15-a.md", []byte("ha"), []document.Chunk{
		storedChunk(t, "2026-08-15-a.md", 0, document.Span{EndLine: 1, EndByte: 1}, []float64{1, 2}),
		storedChunk(t, "2026-08-15-a.md", 1, document.Span{EndLine: 1, EndByte: 1}, []float64{3, 4}),
	}))
	require.NoError(t, st.PutFileChunks("b.md", []byte("hb"), []document.Chunk{
		storedChunk(t, "b.md", 0, document.Span{EndLine: 1, EndByte: 1}, []float64{5, 6}),
	}))

	// The per-file read: one reference, shared by the file's two chunks, carrying
	// the one parse of the one basename.
	got, err := st.FileChunks("2026-08-15-a.md")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Same(t, got[0].File(), got[1].File(),
		"two chunks of one file must hold the file's ONE reference")
	d, ok := got[0].File().Date()
	require.True(t, ok)
	require.Equal(t, "2026-08-15", d)

	// The whole-corpus walk: the same sharing within a file's key group, and no
	// sharing across the group boundary.
	byFile := map[string][]*document.FileRef{}
	require.NoError(t, st.ForEachChunk(func(c document.Chunk) {
		byFile[c.Key()] = append(byFile[c.Key()], c.File())
	}))
	require.Len(t, byFile["2026-08-15-a.md"], 2)
	require.Same(t, byFile["2026-08-15-a.md"][0], byFile["2026-08-15-a.md"][1],
		"the walk must share the reference within a file's contiguous key group")
	require.Len(t, byFile["b.md"], 1)
	require.NotSame(t, byFile["2026-08-15-a.md"][0], byFile["b.md"][0],
		"chunks of different files must not hold one reference")
	require.Equal(t, "b.md", byFile["b.md"][0].Path())
}
