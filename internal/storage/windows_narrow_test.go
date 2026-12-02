package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. Every `context.WithTimeout` here bounds a wait for the in-process index worker to
// finish embedding a fixture corpus against a stand-in embedder that answers immediately —
// no network, no model. What it is really waiting for is a goroutine reaching a channel,
// whose worst measured latency in this repository is testspan.InProcessLatency (81µs under
// -race), plus the store's own WAL drain, whose worst measured value is
// storage.walDrainMeasured (9.581s, from 738 instrumented drains on 2026-09-11). A minute is
// 6.3 times that worst drain and it is a HANG bound, not a budget: a run that is merely slow
// still finishes inside it, and no recorded run has reached it.

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// One chunk, several vectors, end to end (2026-09-02, AH §5): through the real store,
// the real sweep and the real door, against an endpoint that will not take a chunk
// whole. The endpoint is inputlimit_narrow_test.go's stand-in — it states its own limit
// in its refusal, and counts tokens by dividing bytes, so what these establish is the
// MECHANISM (the chunks survive the refusal, the windows are within what the endpoint
// said, the winner's offset reaches R) and not any claim about a real tokenizer.

// windowedProject is a project whose one long document the stand-in refuses at the
// derived bound, indexed to readiness.
func windowedProject(t *testing.T) (*FSGitStorage, *limitedEmbedder, map[string]string) {
	t.Helper()
	e := &limitedEmbedder{maxTokens: 120, bytesPerToken: 3, dims: 8}
	files := map[string]string{
		"long.md":  oversizedDoc("alpha", 3, 60, 40),
		"short.md": "# Short\n\nA document the endpoint takes whole.\n",
	}
	s := narrowStore(t, e, files)
	require.Greater(t, s.vectorMaxBytes(), e.maxTokens*e.bytesPerToken,
		"the fixture is not posed: the derived bound already fits this endpoint")
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	short, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short, "the index is short %d document(s)", short)
	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.EqualValues(t, len(files), embedded)
	require.Zero(t, failed)
	return s, e, files
}

// TestWindows_AChunkTheEmbedderRefusesIsStoredAsSeveralWindowsUnderOneKey is §5's first
// pin at the store: the chunk set the splitter made survives the refusal — one record per
// chunk, the splitter's own ordinals and spans — and the refused chunks carry several
// windows, each within what the endpoint stated, covering the chunk from its first byte
// to its last.
func TestWindows_AChunkTheEmbedderRefusesIsStoredAsSeveralWindowsUnderOneKey(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_AChunkTheEmbedderRefusesIsStoredAsSeveralWindowsUnderOneKey")()
	s, e, files := windowedProject(t)
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)

	want := chunking.SplitHeadings(files["long.md"])
	got, err := st.FileChunks("long.md")
	require.NoError(t, err)
	require.Equal(t, len(want), len(got),
		"the store holds %d chunks for a document the splitter divides into %d: the refusal changed the chunk set", len(got), len(want))
	several := 0
	for i, c := range got {
		require.Equal(t, want[i].Ordinal, c.Part().Ordinal())
		require.Equal(t, document.Span{StartLine: want[i].StartLine, EndLine: want[i].EndLine,
			StartByte: want[i].StartByte, EndByte: want[i].EndByte}, c.Span(), "chunk %d's span is the splitter's", i)
		var ws []document.Window
		c.EachWindow(func(w document.Window) { ws = append(ws, w) })
		require.NotEmpty(t, ws)
		require.Equal(t, 0, ws[0].Offset, "chunk %d's first window starts where the chunk starts", i)
		last := ws[len(ws)-1]
		require.Equal(t, want[i].EndByte-want[i].StartByte, last.Offset+last.Length,
			"chunk %d's last window ends where the chunk ends", i)
		if len(ws) > 1 {
			several++
		}
		if e.tokens(want[i].Text) > e.maxTokens {
			require.Greater(t, len(ws), 1, "chunk %d (%d bytes) is past the endpoint's limit and was stored as one window", i, len(want[i].Text))
		}
	}
	require.Greater(t, several, 0, "no chunk carries several windows; the fixture posed nothing")

	// Every text the endpoint accepted was within what it stated.
	for _, n := range e.sizes {
		require.LessOrEqual(t, e.tokens(strings.Repeat("x", n)), e.maxTokens)
	}
	// And the document the endpoint took whole is one window per chunk, as before.
	short, err := st.FileChunks("short.md")
	require.NoError(t, err)
	for _, c := range short {
		k := 0
		c.EachWindow(func(document.Window) { k++ })
		require.Equal(t, 1, k)
		require.Equal(t, 0, c.WindowOffset())
	}
	t.Logf("long.md: %d chunks at a derived bound of %d, %d of them stored as several windows; "+
		"the endpoint refused %d of %d requests", len(got), s.vectorMaxBytes(), several, e.refused, e.calls)
}

// TestWindows_TheWinningWindowsOffsetReachesR is §5's fifth pin at the door: for every
// row whose part was measured, R carries the offset of the window that won — the chunk's
// own answer against the question's vector — and at least one row carries an offset
// past 0, so the pin is not satisfied by one-window chunks alone.
func TestWindows_TheWinningWindowsOffsetReachesR(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_TheWinningWindowsOffsetReachesR")()
	s, e, _ := windowedProject(t)
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	ctx := context.Background()

	past := 0
	for _, query := range []string{"alpha7", "alpha12 alpha13", "Section alpha-2", "alpha30 alpha31 alpha32", "alpha1"} {
		qv, err := e.Embed(ctx, query)
		require.NoError(t, err)
		res, err := s.SearchFilesHybrid(ctx, "ns", "proj", query, "both", 10, "", "")
		require.NoError(t, err)
		require.False(t, res.Degraded, "%s: %s", query, res.Notice)
		for _, m := range res.Matches {
			if m.ChunkOffset == nil {
				require.Nil(t, m.WindowOffset, "%s: %s carries a window offset with no part position", query, m.Path)
				continue
			}
			require.NotNil(t, m.WindowOffset, "%s: %s: the part was measured and the offset did not reach R", query, m.Path)
			// The reference: the file's best part against the question, and that
			// part's own answer for which window won.
			chunks, err := st.FileChunks(m.Path)
			require.NoError(t, err)
			var best document.Chunk
			bestSim, found := 0.0, false
			for _, c := range chunks {
				met, sim, err := c.Meets(qv)
				require.NoError(t, err)
				if !found || sim > bestSim {
					best, bestSim, found = met, sim, true
				}
			}
			require.True(t, found)
			require.Equal(t, best.Span().StartLine, *m.ChunkOffset, "%s: %s: the row's part is not the best part", query, m.Path)
			require.Equal(t, best.WindowOffset(), *m.WindowOffset,
				"%s: %s: the row's window offset is not the winning window's", query, m.Path)
			if *m.WindowOffset > 0 {
				past++
			}
			// And on the wire, under the contract's name.
			b, err := json.Marshal(m)
			require.NoError(t, err)
			require.Contains(t, string(b), `"window_offset":`)
		}
	}
	require.Greater(t, past, 0, "no row carried an offset past 0; the pin is satisfied by one-window chunks alone and asserts nothing about the winner")
}

// TestWindows_AStoreAtSchema3IsRefusedAndRebuiltAndTheConditionIsNamed is §5's sixth
// pin. A store this build wrote, rewritten to say it is at schema 3, is refused at open,
// the refusal names `schema_version` with the stored and current values, and the sweep
// discards the file and rebuilds it at 4.
func TestWindows_AStoreAtSchema3IsRefusedAndRebuiltAndTheConditionIsNamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_AStoreAtSchema3IsRefusedAndRebuiltAndTheConditionIsNamed")()
	e := &limitedEmbedder{maxTokens: 2000, bytesPerToken: 3, dims: 8}
	files := map[string]string{"a.md": "# A\n\nA short document.\n"}
	s := narrowStore(t, e, files)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	wctx, wcancel := context.WithTimeout(ctx, 60*time.Second)
	defer wcancel()
	_, werr := s.WaitVectorReady(wctx, "ns", "proj")
	require.NoError(t, werr)
	p := s.vectorPath("ns", "proj")
	cancel()
	require.NoError(t, s.Close())
	// Read off the file once nothing holds it: an open store holds bbolt's lock, and a
	// reader that cannot take it reports nothing rather than waiting.
	require.Equal(t, vectorindex.CurrentSchemaVersion, vectorindex.StoredSchemaVersion(p))

	// Say the store is at 3. The records are this build's — what is asserted is the
	// refusal on the VERSION, before any record is read.
	db, err := bolt.Open(p, 0o600, &bolt.Options{Timeout: time.Second})
	require.NoError(t, err)
	require.NoError(t, db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte("_meta")).Put([]byte(vectorindex.MetaSchemaVersion), []byte("3"))
	}))
	require.NoError(t, db.Close())
	require.Equal(t, "3", vectorindex.StoredSchemaVersion(p))

	// Open the same directory again, listening.
	s2, err := NewFSGitStorage(s.baseDir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })
	var logs bytes.Buffer
	s2.SetLogger(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	s2.SetVectorConfig(&VectorIndexConfig{Embedder: e, Model: "limited", Dimensions: 8})

	require.Nil(t, s2.vectorForRead("ns", "proj"), "a store at schema 3 was opened")
	out := logs.String()
	require.Contains(t, out, "build condition changed")
	require.Contains(t, out, "field=schema_version")
	require.Contains(t, out, "old=3")
	require.Contains(t, out, "new="+vectorindex.CurrentSchemaVersion)

	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel2()
	s2.StartVectorWorker(ctx2, 0)
	joinAtCleanup(t, s2, cancel2)
	wctx2, wcancel2 := context.WithTimeout(ctx2, 60*time.Second)
	defer wcancel2()
	_, werr2 := s2.WaitVectorReady(wctx2, "ns", "proj")
	require.NoError(t, werr2)
	_, _, _, _, _, rebuilds := s2.VectorCounters()
	assert.GreaterOrEqual(t, rebuilds, int64(1), "the store was not discarded and rebuilt")
	assert.Contains(t, logs.String(), "discarding unreadable/old store to rebuild")
	st := s2.vectorForRead("ns", "proj")
	require.NotNil(t, st, "the project is ready and has no store")
	sv, err := st.GetMeta(vectorindex.MetaSchemaVersion)
	require.NoError(t, err)
	assert.Equal(t, vectorindex.CurrentSchemaVersion, sv, "the rebuilt store is not at the current schema")
}
