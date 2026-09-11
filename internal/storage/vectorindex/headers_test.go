package vectorindex

import (
	"encoding/binary"
	"math"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// TestAChunkOutlivingItsBatchStillHoldsAUsableVector is the property batching puts at
// risk and nothing else would catch.
//
// A file's headers come from ONE array now, so a chunk that outlives the read — the
// best chunk of a file, carried into a ranking, which is exactly what the store's
// per-path read keeps — holds a pointer into an array whose other elements are gone
// from the caller's view. If a later change made the arena reuse a slot, or copied
// the values out instead of pointing at them, the survivor would come back holding
// somebody else's vector or a stale one, and every assertion about search output
// would still pass while the number was wrong.
//
// So: read a file's chunks, keep ONE, drop the rest, collect, and require that the
// survivor still compares exactly as it did while its batch was alive.
func TestAChunkOutlivingItsBatchStillHoldsAUsableVector(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAChunkOutlivingItsBatchStillHoldsAUsableVector")()
	dir := t.TempDir()
	st, err := Create(filepath.Join(dir, "survivor.vector.db"), "ns", "proj", "m", 3)
	require.NoError(t, err)
	defer st.Close()

	const n = 12
	vals := make([][]float64, n)
	chunks := make([]document.Chunk, 0, n)
	for i := range vals {
		// Distinct vectors, so a survivor holding the WRONG neighbour's values is a
		// different number rather than the same one by luck.
		vals[i] = []float64{float64(i + 1), 1, -0.5}
		chunks = append(chunks, storedChunk(t, "a.md", i,
			document.Span{StartLine: i * 10, EndLine: i*10 + 9, StartByte: i * 100, EndByte: i*100 + 99},
			append([]float64(nil), vals[i]...)))
	}
	require.NoError(t, st.PutFileChunks("a.md", []byte("hash"), chunks))

	read, err := st.FileChunks("a.md")
	require.NoError(t, err)
	require.Len(t, read, n)

	// The 7th is an arbitrary INTERIOR element: neither the first slot of the array
	// nor the last, so a slot mix-up in either direction shows.
	const keep = 7
	survivor := read[keep]
	require.Equal(t, vals[keep], survivor.Vector().Values(),
		"the fixture's chunks came back in ordinal order")
	selfSim, err := document.Cosine(survivor, survivor)
	require.NoError(t, err)

	// Drop the batch. Everything except the survivor becomes unreachable; the block it
	// points into must not.
	read = nil
	chunks = nil
	for i := 0; i < 3; i++ {
		runtime.GC()
	}

	require.Equal(t, vals[keep], survivor.Vector().Values(),
		"the survivor came back holding another chunk's values, or none")
	got, err := document.Cosine(survivor, survivor)
	require.NoError(t, err)
	require.Equal(t, math.Float64bits(selfSim), math.Float64bits(got),
		"the survivor no longer compares as it did inside its batch")

	// And against a fresh vector — the comparison a candidate carried into a ranking
	// actually performs.
	qv, err := vector.New([]float64{1, 1, 1})
	require.NoError(t, err)
	q, err := document.NewQuery("the survivor probe", qv)
	require.NoError(t, err)
	sim, err := document.Cosine(q, survivor)
	require.NoError(t, err)
	require.False(t, math.IsNaN(sim), "the survivor's norm did not survive its batch")
}

// TestABatchAllocatesOneArrayOfHeaders is the batching asserted directly rather than
// inferred from a benchmark: decoding k records through one arena must allocate the k
// value slices the records hold and ONE array for their headers — not one header per
// record.
//
// It fails if the arena is bypassed, if a block is allocated per record, or if
// vector.Decoded's header stops being copyable without escaping (the pkg/vector half
// of that is TestTheDecodedHeaderDoesNotEscape). Those are the three ways the 1,500
// allocations per search come back, and none of them looks like an allocation in a
// diff.
func TestABatchAllocatesOneArrayOfHeaders(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABatchAllocatesOneArrayOfHeaders")()
	const k = 16
	recs := make([][]byte, k)
	ords := make([][4]byte, k)
	for i := range recs {
		recs[i] = encodeChunk(storedChunk(t, "a.md", i,
			document.Span{StartLine: i, EndLine: i + 1, StartByte: i * 10, EndByte: i*10 + 9},
			[]float64{float64(i + 1), 2, 3}))
		binary.BigEndian.PutUint32(ords[i][:], uint32(i))
	}

	got := testing.AllocsPerRun(50, func() {
		arena := headerArena{block: k}
		wins := windowArena{block: k}
		for i := range recs {
			if _, ok := decodeChunk(&arena, &wins, document.NewFileRef("a.md"), ords[i][:], recs[i]); !ok {
				t.Fatal("the fixture's own record was refused")
			}
		}
	})

	// k value slices + one header array. The bound is k+2 rather than k+1 so a future
	// allocation elsewhere in the decode does not read as a header regression, but it
	// is far below the 2k+ a per-record header costs.
	require.LessOrEqual(t, got, float64(k+2),
		"decoding %d records allocated %.0f times; the headers are not coming from one array", k, got)
}
