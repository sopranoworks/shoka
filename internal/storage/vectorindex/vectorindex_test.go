package vectorindex

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestCreateAndOpen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateAndOpen")()
	dir := t.TempDir()
	p := filepath.Join(dir, "test.vector.db")

	st, err := Create(p, "ns", "proj", "text-embedding-3-small", 1536)
	require.NoError(t, err)
	defer st.Close()

	m, err := st.Model()
	require.NoError(t, err)
	assert.Equal(t, "text-embedding-3-small", m)

	d, err := st.Dimensions()
	require.NoError(t, err)
	assert.Equal(t, "1536", d)

	// Close and reopen
	require.NoError(t, st.Close())
	st2, err := Open(p)
	require.NoError(t, err)
	defer st2.Close()

	m2, _ := st2.Model()
	assert.Equal(t, "text-embedding-3-small", m2)
}

func TestOpenNotFound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpenNotFound")()
	_, err := Open("/nonexistent/path.db")
	assert.ErrorIs(t, err, ErrNotFound)
}

func TestPutFileChunksRoundTrip(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPutFileChunksRoundTrip")()
	dir := t.TempDir()
	p := filepath.Join(dir, "test.vector.db")
	st, err := Create(p, "ns", "proj", "model-a", 3)
	require.NoError(t, err)
	defer st.Close()

	hash := []byte("hash-a-32-bytes-padded-xxxxxxxxx")
	chunks := []document.Chunk{
		storedChunk(t, "docs/readme.md", 0, document.Span{StartLine: 0, EndLine: 2}, []float64{0.1, 0.2, 0.3}),
		storedChunk(t, "docs/readme.md", 1, document.Span{StartLine: 2, EndLine: 5}, []float64{0.4, 0.5, 0.6}),
	}
	require.NoError(t, st.PutFileChunks("docs/readme.md", hash, chunks))

	got, err := st.FileChunks("docs/readme.md")
	require.NoError(t, err)
	require.Len(t, got, 2)
	assert.Equal(t, 0, got[0].Part().Ordinal())
	assert.Equal(t, 2, got[0].Span().EndLine)
	assert.InDeltaSlice(t, []float64{0.1, 0.2, 0.3}, got[0].Vector().Values(), 1e-10)
	assert.Equal(t, 1, got[1].Part().Ordinal())
	assert.InDeltaSlice(t, []float64{0.4, 0.5, 0.6}, got[1].Vector().Values(), 1e-10)
	assert.Equal(t, chunks[0].Vector().Norm(), got[0].Vector().Norm(),
		"the norm is read back from the record, not recomputed")

	// FileHash round-trips.
	h, found, err := st.FileHash("docs/readme.md")
	require.NoError(t, err)
	assert.True(t, found)
	assert.Equal(t, hash, h)

	// Replacing with a smaller chunk set drops the old chunks.
	require.NoError(t, st.PutFileChunks("docs/readme.md", []byte("h2"), []document.Chunk{
		storedChunk(t, "docs/readme.md", 0, document.Span{StartLine: 0, EndLine: 1}, []float64{1, 1, 1}),
	}))
	got, _ = st.FileChunks("docs/readme.md")
	require.Len(t, got, 1)

	// DeleteFile removes chunks and filemeta.
	require.NoError(t, st.DeleteFile("docs/readme.md"))
	got, _ = st.FileChunks("docs/readme.md")
	assert.Empty(t, got)
	_, found, _ = st.FileHash("docs/readme.md")
	assert.False(t, found)
}

func TestForEachChunkAndCount(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestForEachChunkAndCount")()
	dir := t.TempDir()
	p := filepath.Join(dir, "test.vector.db")
	st, err := Create(p, "ns", "proj", "m", 2)
	require.NoError(t, err)
	defer st.Close()

	require.NoError(t, st.PutFileChunks("a.md", []byte("ha"), []document.Chunk{
		storedChunk(t, "a.md", 0, document.Span{EndLine: 1, EndByte: 1}, []float64{1, 2}),
		storedChunk(t, "a.md", 1, document.Span{EndLine: 1, EndByte: 1}, []float64{3, 4}),
	}))
	require.NoError(t, st.PutFileChunks("b.md", []byte("hb"), []document.Chunk{
		storedChunk(t, "b.md", 0, document.Span{EndLine: 1, EndByte: 1}, []float64{5, 6}),
	}))

	n, err := st.ChunkCount()
	require.NoError(t, err)
	assert.Equal(t, 3, n)

	seen := map[string]int{}
	require.NoError(t, st.ForEachChunk(func(c document.Chunk) {
		seen[c.Key()]++
	}))
	assert.Equal(t, 2, seen["a.md"])
	assert.Equal(t, 1, seen["b.md"])

	paths, err := st.FilePaths()
	require.NoError(t, err)
	assert.True(t, paths["a.md"] && paths["b.md"])
}

func TestCheckModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckModel")()
	dir := t.TempDir()
	p := filepath.Join(dir, "test.vector.db")
	st, err := Create(p, "ns", "proj", "model-a", 768)
	require.NoError(t, err)
	defer st.Close()

	assert.NoError(t, st.CheckModel("model-a", 768))
	assert.ErrorIs(t, st.CheckModel("model-b", 768), ErrModelMismatch)
	assert.ErrorIs(t, st.CheckModel("model-a", 1536), ErrModelMismatch)
}

func TestCorruptDB(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorruptDB")()
	dir := t.TempDir()
	p := filepath.Join(dir, "bad.vector.db")
	require.NoError(t, os.WriteFile(p, []byte("not a bbolt db"), 0o600))

	_, err := Open(p)
	assert.ErrorIs(t, err, ErrCorrupt)
}

func TestNormalizePath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNormalizePath")()
	cases := []struct {
		in, out string
	}{
		{"docs/readme.md", "docs/readme.md"},
		{"/docs/readme.md", "docs/readme.md"},
		{"./docs/../docs/readme.md", "docs/readme.md"},
		{"", ""},
		{".", ""},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.out, document.NormalizePath(tc.in), "input: %q", tc.in)
	}
}
