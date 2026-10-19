package vectorindex

import (
	"math"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// One chunk, several vectors (2026-09-02, schema 4): what the store keeps.

// windowedChunk is a chunk of several windows for the store to round-trip.
func windowedChunk(t *testing.T, path string, ordinal int, span document.Span, offsets, lengths []int, vecs [][]float64) document.Chunk {
	t.Helper()
	ws := make([]document.Window, len(vecs))
	for i, v := range vecs {
		ev, err := vector.New(v)
		require.NoError(t, err)
		ws[i] = document.Window{Offset: offsets[i], Length: lengths[i], Vec: ev}
	}
	ch, err := document.NewStoredChunk(document.NewFileRef(path), ordinal, span, ws, "", false)
	require.NoError(t, err)
	return ch
}

// TestAChunkUnderTheBoundIsOneVectorAndRoundTripsAsItDid is §5's second pin: a chunk of
// one window is one record, one key, one vector, offset 0 — everything a schema-3
// reader could have asked of it, answered the same.
func TestAChunkUnderTheBoundIsOneVectorAndRoundTripsAsItDid(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAChunkUnderTheBoundIsOneVectorAndRoundTripsAsItDid")()
	st, err := Create(filepath.Join(t.TempDir(), "one.vector.db"), "ns", "proj", "m", 3)
	require.NoError(t, err)
	defer st.Close()

	one := storedChunk(t, "a.md", 2, document.Span{StartLine: 4, EndLine: 6, StartByte: 90, EndByte: 240}, []float64{0.25, -1, 4})
	require.NoError(t, st.PutFileChunks("a.md", []byte("h"), []document.Chunk{one}))

	got, err := st.FileChunks("a.md")
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, 2, got[0].Part().Ordinal())
	require.Equal(t, one.Span(), got[0].Span())
	require.Equal(t, one.Vector().Values(), got[0].Vector().Values())
	require.Equal(t, math.Float64bits(one.Vector().Norm()), math.Float64bits(got[0].Vector().Norm()))
	require.Equal(t, 0, got[0].WindowOffset())
	var k int
	got[0].EachWindow(func(document.Window) { k++ })
	require.Equal(t, 1, k, "one window, and the record says so")

	n, err := st.ChunkCount()
	require.NoError(t, err)
	require.Equal(t, 1, n)
}

// TestAClosedChunkRoundTripsClosed (2026-09-06): the flags word carries the chunk's one
// stored fact beside its windows — closed, or not — through the store's own API, so a
// consumer reading the chunk back asks it and is answered, and is never told a format.
func TestAClosedChunkRoundTripsClosed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAClosedChunkRoundTripsClosed")()
	st, err := Create(filepath.Join(t.TempDir(), "closed.vector.db"), "ns", "proj", "m", 3)
	require.NoError(t, err)
	defer st.Close()

	ev, err := vector.New([]float64{0.25, -1, 4})
	require.NoError(t, err)
	open, err := document.NewStoredChunk(document.NewFileRef("a.yaml"), 0, document.Span{EndLine: 3, EndByte: 90}, []document.Window{{Length: 90, Vec: ev}}, "", false)
	require.NoError(t, err)
	closed, err := document.NewStoredChunk(document.NewFileRef("a.yaml"), 1, document.Span{StartLine: 3, EndLine: 6, StartByte: 91, EndByte: 240}, []document.Window{{Length: 149, Vec: ev}}, "", true)
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("a.yaml", []byte("h"), []document.Chunk{open, closed}))

	got, err := st.FileChunks("a.yaml")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.False(t, got[0].Closed(), "an open chunk came back closed")
	require.True(t, got[1].Closed(), "a closed chunk came back open")
	require.Equal(t, closed.Span(), got[1].Span())
	seen := 0
	require.NoError(t, st.ForEachChunk(func(c document.Chunk) {
		seen++
		require.Equal(t, c.Part().Ordinal() == 1, c.Closed())
	}))
	require.Equal(t, 2, seen)
}

// TestSeveralWindowsRoundTripUnderOneKey: a chunk of K windows is ONE record under ONE
// key — ChunkCount, FileChunks and ForEachChunk all see one chunk — and every window
// comes back with its offset, its length, its vector and its norm, bit for bit, in
// order.
func TestSeveralWindowsRoundTripUnderOneKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSeveralWindowsRoundTripUnderOneKey")()
	st, err := Create(filepath.Join(t.TempDir(), "k.vector.db"), "ns", "proj", "m", 3)
	require.NoError(t, err)
	defer st.Close()

	span := document.Span{StartLine: 10, EndLine: 11, StartByte: 500, EndByte: 2900}
	vecs := [][]float64{{1, 0.5, 0.25}, {-2, 3, 0.125}, {7, -0.001, 1e-5}, {0.3, 0.3, 0.3}}
	offsets := []int{0, 700, 1400, 2100}
	lengths := []int{1382, 1382, 1382, 800}
	several := windowedChunk(t, "long.md", 5, span, offsets, lengths, vecs)
	plain := storedChunk(t, "long.md", 6, document.Span{StartLine: 11, EndLine: 12, StartByte: 2901, EndByte: 2950}, []float64{1, 1, 1})
	require.NoError(t, st.PutFileChunks("long.md", []byte("h"), []document.Chunk{several, plain}))

	n, err := st.ChunkCount()
	require.NoError(t, err)
	require.Equal(t, 2, n, "two chunks, however many vectors: one key each")

	got, err := st.FileChunks("long.md")
	require.NoError(t, err)
	require.Len(t, got, 2)
	require.Equal(t, 5, got[0].Part().Ordinal())
	require.Equal(t, span, got[0].Span())

	var back []document.Window
	got[0].EachWindow(func(w document.Window) { back = append(back, w) })
	require.Len(t, back, len(vecs))
	for i := range vecs {
		require.Equal(t, offsets[i], back[i].Offset, "window %d offset", i)
		require.Equal(t, lengths[i], back[i].Length, "window %d length", i)
		require.Equal(t, vecs[i], back[i].Vec.Values(), "window %d vector", i)
		want, _ := vector.New(vecs[i])
		require.Equal(t, math.Float64bits(want.Norm()), math.Float64bits(back[i].Vec.Norm()), "window %d norm", i)
	}

	// The walk sees the same one chunk per key, sharing the file's reference.
	seen := 0
	require.NoError(t, st.ForEachChunk(func(c document.Chunk) {
		if c.Part().Ordinal() == 5 {
			seen++
			k := 0
			c.EachWindow(func(document.Window) { k++ })
			require.Equal(t, len(vecs), k)
		}
	}))
	require.Equal(t, 1, seen)

	// And the chunk that came back answers a question by the best of its windows, with
	// the winner's offset — which is what the store exists to make possible.
	q, err := vector.New([]float64{7, 0, 0})
	require.NoError(t, err)
	met, sim, err := got[0].Meets(q)
	require.NoError(t, err)
	best, _ := vector.Cosine(q, back[2].Vec)
	require.Equal(t, math.Float64bits(best), math.Float64bits(sim))
	require.Equal(t, 1400, met.WindowOffset())
	require.Same(t, back[2].Vec, met.Vector())
}

// TestABatchOfWindowedRecordsAllocatesLikeABatchOfPlainOnes: the windows come from the
// batch's arena as the headers do, so a chunk of one window — every chunk on the
// ordinary path — allocates nothing of its own: k value arrays, one header array, one
// window array.
func TestABatchOfWindowedRecordsAllocatesLikeABatchOfPlainOnes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABatchOfWindowedRecordsAllocatesLikeABatchOfPlainOnes")()
	const k = 16
	recs := make([][]byte, k)
	ords := make([][4]byte, k)
	for i := range recs {
		recs[i] = encodeChunk(windowedChunk(t, "a.md", i,
			document.Span{StartLine: i, EndLine: i + 1},
			[]int{0, 40}, []int{80, 40}, [][]float64{{float64(i + 1), 2, 3}, {3, 2, float64(i + 1)}}))
		ords[i][3] = byte(i)
	}
	got := testing.AllocsPerRun(50, func() {
		hdrs := headerArena{block: 2 * k}
		wins := windowArena{block: 2 * k}
		for i := range recs {
			if _, ok := decodeChunk(&hdrs, &wins, document.NewFileRef("a.md"), ords[i][:], recs[i]); !ok {
				t.Fatal("the fixture's own record was refused")
			}
		}
	})
	require.LessOrEqual(t, got, float64(k+2),
		"decoding %d two-window records allocated %.0f times; the windows or the headers are not coming from one array", k, got)
}
