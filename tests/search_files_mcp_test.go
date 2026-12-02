package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the thirty-second `time.After` and the sixty-second `context.WithTimeout` bound
// a wait for the in-process index worker to finish embedding a fixture corpus against a
// stand-in embedder that answers immediately. What is underneath them is one WAL drain,
// whose worst measured value in this repository is storage.walDrainMeasured (9.581s, from
// 738 instrumented drains on 2026-09-11), plus goroutine handoffs whose worst measured
// latency is testspan.InProcessLatency (81µs under -race). A minute is 6.3 times that worst
// drain; both are HANG bounds and neither has fired in a recorded run.
//
// DERIVED — the twenty-millisecond poll sleep is the RESOLUTION of those ceilings, 247 times
// that same 81µs: small enough that the ceiling is the number that matters, large enough not
// to spin.

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// search_files, through a real MCP session.
//
// # Why this file exists
//
// docs/contracts/mcp-v1.md § 4.12 makes promises about this tool's WIRE SHAPE —
// which fields are present, which are omitted, and what an omission means — and
// until 2026-08-21 no test asserted any of them through an MCP session. The
// handler was tested (internal/tools), the derivation was tested
// (pkg/search), and the boundary between them and a client was not.
// That is exactly where the promises live: `snippet` omitted for a filename-only
// match, `offset` omitted at 0, `chunk_offset` absent meaning "no position was
// determined" rather than line 0 — every one of them is a statement about
// SERIALIZED JSON, and a Go struct with a zero field says nothing about it.
//
// So the assertions here read res.StructuredContent, which the client session
// decodes from the bytes that crossed the wire: a key absent from that map is a key
// the client never received.
//
// # No LLM
//
// Nothing in this file calls a model. The embedder used for the semantic arm is a
// deterministic hash — a pure function of its input, with no network and no
// residency — because what is under test is the shape of an answer, not the quality
// of an embedding. Every other arm has no embedder at all, which is also how the
// degraded path is produced: it is the real degradation, not a simulated one.

// hashEmbedder is a deterministic embedder: same text, same vector, no network.
// Two texts sharing a prefix land near each other, which is enough to make the
// meaning retrieval produce ranked rows with real cosines.
type hashEmbedder struct{}

func (hashEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	sum := sha256.Sum256([]byte(text))
	v := make([]float64, 8)
	for i := range v {
		v[i] = float64(sum[i])/255 + 0.01 // never all-zero: the constructor refuses those
	}
	return vector.New(v)
}

// searchSession is one MCP session over one project.
type searchSession struct {
	sess *mcp.ClientSession
	s    *storage.FSGitStorage
}

// newSearchSession starts the vector worker with the session, so a document written afterwards is
// vectorised from the queue. A test that asserts how many documents the index holds must NOT use it:
// the worker's first pass over a project that has no documents yet concludes at once and the
// project's index is then "known", short by none, whatever is written after it
// (WaitVectorReady answers the first concluded pass) - see newSessionIndexedAfterTheCorpus.
func newSearchSession(t *testing.T, embedder llm.Embedder) *searchSession {
	t.Helper()
	return buildSearchSession(t, embedder, true)
}

// newSessionIndexedAfterTheCorpus is a session whose vector worker is NOT started: the test writes
// its corpus, settles the WAL, and calls index, so the worker's first pass sees every document and
// the count it concludes with (documents the index does not hold) is a function of the corpus and
// not of how the worker's start and the test's writes happened to interleave.
func newSessionIndexedAfterTheCorpus(t *testing.T, embedder llm.Embedder) *searchSession {
	t.Helper()
	return buildSearchSession(t, embedder, false)
}

// index starts the vector worker of a session made by newSessionIndexedAfterTheCorpus.
func (x *searchSession) index(t *testing.T) {
	t.Helper()
	storagetest.StartVectorWorker(t, x.s, 0)
}

func buildSearchSession(t *testing.T, embedder llm.Embedder, start bool) *searchSession {
	t.Helper()
	ctx := context.Background()

	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "proj"))
	if embedder != nil {
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: "hash-8", Dimensions: 8})
		if start {
			storagetest.StartVectorWorker(t, s, 0)
		}
	}

	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-test", Version: "0.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "search_files", Description: "search"}, tools.SearchFilesHandler(s))
	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	return &searchSession{sess: sess, s: s}
}

func (x *searchSession) write(t *testing.T, path, content string) {
	t.Helper()
	_, err := x.s.WriteFileVersioned("ns", "proj", path, content, "")
	require.NoError(t, err)
}

func (x *searchSession) settle(t *testing.T) {
	t.Helper()
	require.True(t, x.s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")
}

// call issues one search_files call and returns the answer as the CLIENT decoded
// it from the wire. A key absent from the returned map is a key that was not sent.
func (x *searchSession) call(t *testing.T, args map[string]any) map[string]any {
	t.Helper()
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "search_files", Arguments: args})
	require.NoError(t, err)
	require.False(t, res.IsError, "search_files returned an error result: %+v", res.Content)
	out, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok, "structured content is %T, not an object", res.StructuredContent)
	return out
}

// rows is the answer's matches, each as the object the client received.
func rows(t *testing.T, out map[string]any) []map[string]any {
	t.Helper()
	raw, ok := out["matches"].([]any)
	require.True(t, ok, "matches is %T, not an array", out["matches"])
	got := make([]map[string]any, 0, len(raw))
	for _, r := range raw {
		m, ok := r.(map[string]any)
		require.True(t, ok, "a match is %T, not an object", r)
		got = append(got, m)
	}
	return got
}

func rowFor(t *testing.T, out map[string]any, path string) map[string]any {
	t.Helper()
	for _, r := range rows(t, out) {
		if r["path"] == path {
			return r
		}
	}
	t.Fatalf("no row for %q in %v", path, out)
	return nil
}

func paths(t *testing.T, out map[string]any) []string {
	t.Helper()
	var got []string
	for _, r := range rows(t, out) {
		got = append(got, r["path"].(string))
	}
	return got
}

const fruit = "kumquat"

// seedDated writes the three-document corpus the exact-output and date-range
// clauses are asserted against. Each filename carries its own date, so the range
// resolves from the NAME (step 1 of the clause) and does not depend on when the
// commit landed.
func seedDated(t *testing.T, x *searchSession) {
	t.Helper()
	// A match on the FIRST line: offset 0, which the contract says is omitted.
	x.write(t, "2026-01-15-alpha.md", fruit+" on the very first line\nand more text below\n")
	// A match on line 3: offset present and equal to 3.
	x.write(t, "2026-06-01-beta.md", "one\ntwo\nthree\n"+fruit+" appears here\n")
	// The query is in the NAME and nowhere in the text: a filename-only match.
	x.write(t, "2026-03-09-gamma-"+fruit+".md", "no fruit words at all in this body\n")
	x.settle(t)
}

// --- exact mode: docs/contracts/mcp-v1.md#clause-search-exact-output ----------

func TestMCP_SearchFiles_ExactOutputShape(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_ExactOutputShape")()
	x := newSearchSession(t, nil)
	seedDated(t, x)

	out := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": fruit})
	require.ElementsMatch(t,
		[]string{"2026-01-15-alpha.md", "2026-06-01-beta.md", "2026-03-09-gamma-" + fruit + ".md"},
		paths(t, out))

	t.Run("path is always present", func(t *testing.T) {
		for _, r := range rows(t, out) {
			p, ok := r["path"].(string)
			assert.True(t, ok, "a row carries no path: %v", r)
			assert.NotEmpty(t, p)
		}
	})

	t.Run("snippet is omitted for a filename-only match", func(t *testing.T) {
		fileOnly := rowFor(t, out, "2026-03-09-gamma-"+fruit+".md")
		_, present := fileOnly["snippet"]
		assert.False(t, present,
			"the query's words are in the name and not in the text, so there is no excerpt "+
				"and no position — and the field is OMITTED, not sent empty: %v", fileOnly)

		withText := rowFor(t, out, "2026-01-15-alpha.md")
		assert.Contains(t, withText["snippet"], fruit, "a content match carries its excerpt")
	})

	t.Run("offset is the 0-based line, omitted at 0", func(t *testing.T) {
		first := rowFor(t, out, "2026-01-15-alpha.md")
		_, present := first["offset"]
		assert.False(t, present,
			"the match is on line 0 and the field is omitted; a client reading a missing "+
				"offset as 'unknown' would be wrong, and one reading it as 0 is right: %v", first)

		later := rowFor(t, out, "2026-06-01-beta.md")
		assert.EqualValues(t, 3, later["offset"], "the snippet starts on the 0-based line 3")

		fileOnly := rowFor(t, out, "2026-03-09-gamma-"+fruit+".md")
		_, present = fileOnly["offset"]
		assert.False(t, present, "a filename-only match carries no position at all")
	})

	t.Run("match is absent in this mode and only in this mode", func(t *testing.T) {
		for _, r := range rows(t, out) {
			_, present := r["match"]
			assert.False(t, present,
				"exact mode drops provenance at the boundary (internal/storage/discovery.go, "+
					"ExactRows): %v", r)
		}
		for _, field := range []string{"similarity", "lexical", "chunk_offset"} {
			for _, r := range rows(t, out) {
				_, present := r[field]
				assert.False(t, present, "exact mode carries no %s: %v", field, r)
			}
		}
	})
}

// --- hybrid with no backend: the degraded path -------------------------------

func TestMCP_SearchFiles_HybridDegradesWithoutABackend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_HybridDegradesWithoutABackend")()
	x := newSearchSession(t, nil) // no embedder at all
	seedDated(t, x)

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": fruit, "mode": "hybrid",
	})

	assert.Equal(t, true, out["degraded"],
		"semantic search was asked for and no backend is configured; the answer says so "+
			"rather than pretending it ran")
	notice, _ := out["notice"].(string)
	assert.Contains(t, notice, "not configured",
		"the notice names THIS cause, not a generic failure (the contract lists four, "+
			"each with its own text)")

	require.NotEmpty(t, rows(t, out),
		"a degraded hybrid search still answers: term scoring runs and the substring half "+
			"is unaffected")
	for _, r := range rows(t, out) {
		_, present := r["similarity"]
		assert.False(t, present,
			"this degradation replaces the MEANING retrieval, so no row can carry a cosine: %v", r)
		_, present = r["chunk_offset"]
		assert.False(t, present,
			"and no part position was determined either — which is not the same as line 0: %v", r)
	}
}

// --- truncated: docs/contracts/mcp-v1.md#clause-search-truncated -------------

func TestMCP_SearchFiles_Truncated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_Truncated")()
	x := newSearchSession(t, nil)
	// One document past the substring derivation's seats. That ceiling — not the
	// caller's `limit` — is what truncates an exact answer: substring matches are
	// exempt from the limit by contract (#clause-search-limit), so the walk is bounded
	// only by the seats it may fill.
	for i := 0; i <= search.PhraseSeats; i++ {
		x.write(t, fmt.Sprintf("doc-%03d.md", i), fmt.Sprintf("# Seat %03d\n\nmentions %s once\n", i, fruit))
	}
	x.write(t, "sole.md", "this one says pomelo\n")
	x.settle(t)

	t.Run("present and true when the answer stopped short", func(t *testing.T) {
		out := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": fruit})
		assert.Equal(t, true, out["truncated"],
			"%d documents match and the answer holds %d: it STOPPED rather than ended",
			search.PhraseSeats+1, search.PhraseSeats)
		assert.Len(t, rows(t, out), search.PhraseSeats)
	})

	t.Run("absent when it did not", func(t *testing.T) {
		out := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": "pomelo"})
		_, present := out["truncated"]
		assert.False(t, present,
			"absent is the STRONG statement — the answer holds every match there is — and it "+
				"is absent rather than false so a complete answer serializes as it always did: %v", out)
		assert.Len(t, rows(t, out), 1)
	})
}

// --- from / to: the date range ----------------------------------------------

func TestMCP_SearchFiles_DateRange(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_DateRange")()
	x := newSearchSession(t, nil)
	seedDated(t, x)

	all := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": fruit})
	require.Len(t, rows(t, all), 3)

	t.Run("both modes accept them", func(t *testing.T) {
		for _, mode := range []string{"exact", "hybrid"} {
			out := x.call(t, map[string]any{
				"namespace": "ns", "project_name": "proj", "query": fruit, "mode": mode,
				"from": "2026-01-01", "to": "2026-12-31",
			})
			assert.NotEmpty(t, rows(t, out), "mode %q rejected or ignored the range", mode)
		}
	})

	t.Run("narrowing the range narrows the answer", func(t *testing.T) {
		jan := x.call(t, map[string]any{
			"namespace": "ns", "project_name": "proj", "query": fruit,
			"from": "2026-01-01", "to": "2026-01-31",
		})
		assert.Equal(t, []string{"2026-01-15-alpha.md"}, paths(t, jan),
			"a document's day is the date in its FILENAME when it has one, so only alpha is "+
				"inside January — beta is dated June and gamma March")

		none := x.call(t, map[string]any{
			"namespace": "ns", "project_name": "proj", "query": fruit,
			"from": "2020-01-01", "to": "2020-12-31",
		})
		assert.Empty(t, rows(t, none), "a range these documents are all outside of returns nothing")
	})

	t.Run("either end may be omitted", func(t *testing.T) {
		fromOnly := x.call(t, map[string]any{
			"namespace": "ns", "project_name": "proj", "query": fruit, "from": "2026-04-01",
		})
		assert.Equal(t, []string{"2026-06-01-beta.md"}, paths(t, fromOnly))

		toOnly := x.call(t, map[string]any{
			"namespace": "ns", "project_name": "proj", "query": fruit, "to": "2026-02-01",
		})
		assert.Equal(t, []string{"2026-01-15-alpha.md"}, paths(t, toOnly))
	})
}

// --- chunk_offset: its presence rule ----------------------------------------

// TestMCP_SearchFiles_ChunkOffsetPresenceRule is the field whose ABSENCE carries a
// meaning, which is the whole reason it is a pointer in Go and omitempty on the
// wire: line 0 is an ordinary and common part start — it is the opening part, the
// one a report states its outcome in — so a zero sentinel would discard exactly the
// case the field exists for.
func TestMCP_SearchFiles_ChunkOffsetPresenceRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_ChunkOffsetPresenceRule")()
	x := newSearchSession(t, &hashEmbedder{})
	x.write(t, "2026-02-02-note.md", "the opening line names "+fruit+"\nand a second line follows\n")
	x.write(t, "2026-02-03-other.md", "an unrelated document about pomelo trees\n")
	x.settle(t)

	// The index must be BUILT, or the answer degrades with "still building" and
	// carries no part positions for a different reason than the one under test.
	deadline := time.After(30 * time.Second)
	for {
		_, _, embedded, failed, _, _ := x.s.VectorCounters()
		if embedded >= 2 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("timeout waiting for the deterministic embedder: embedded=%d failed=%d", embedded, failed)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": fruit, "mode": "hybrid",
	})
	require.NotEqual(t, true, out["degraded"], "the arm is only meaningful undegraded: %v", out)

	note := rowFor(t, out, "2026-02-02-note.md")
	off, present := note["chunk_offset"]
	require.True(t, present,
		"a row whose best part WAS determined carries the part's start line: %v", note)
	assert.EqualValues(t, 0, off,
		"the best part starts at line 0 — and it is SENT as 0, which is the whole point: "+
			"present-and-zero and absent are different answers")

	// window_offset (docs/contracts/mcp-v1.md#clause-search-window-offset, 2026-09-02):
	// present exactly when chunk_offset is, and 0 for a part the embedder took whole —
	// which every part of this two-line document is.
	woff, wpresent := note["window_offset"]
	require.True(t, wpresent,
		"a row whose best part WAS determined carries where within it the passage begins: %v", note)
	assert.EqualValues(t, 0, woff, "a one-window part is SENT as 0, not omitted")

	t.Run("absence is not line 0", func(t *testing.T) {
		// The same query in EXACT mode, where the best part is never consulted. The
		// field is absent, and the row it is absent from is the same row that carried
		// chunk_offset: 0 above — so absent cannot be read as 0.
		exact := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": fruit})
		same := rowFor(t, exact, "2026-02-02-note.md")
		_, present := same["chunk_offset"]
		assert.False(t, present,
			"exact mode determines no part position, and says so by omitting the field rather "+
				"than by sending the line number that a determined position could legitimately "+
				"have: %v", same)
		_, wpresent := same["window_offset"]
		assert.False(t, wpresent, "and no window offset either, on the same terms: %v", same)
	})
}

// --- resembles: docs/contracts/mcp-v1.md#clause-search-resembles -------------

// quarantineEmbedder is the deterministic hash with one refusal in it: a document
// holding the marker cannot be embedded, so the project's index ends one document
// short of its corpus while everything else indexes normally. It is the shape Z
// measured on a real backend — 112 embedded, 1 failed — with the endpoint replaced
// by a function.
type quarantineEmbedder struct{ hashEmbedder }

func (q quarantineEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	if strings.Contains(text, "quarantine") {
		return nil, fmt.Errorf("the endpoint refused this text")
	}
	return q.hashEmbedder.Embed(ctx, text)
}

// waitIndexed blocks until this project's index build is over and returns how many of
// its documents the index does not hold — the store's own answer, through the same
// method a deployment's waiter uses.
func (x *searchSession) waitIndexed(t *testing.T) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	short, err := x.s.WaitVectorReady(ctx, "ns", "proj")
	require.NoError(t, err, "the index build never concluded")
	return short
}

// clause-search-unindexed, on the wire: a project whose index is short SAYS so, in a
// field that is not `degraded` — because both halves of the derivation ran.
func TestMCP_SearchFiles_UnindexedOnTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_UnindexedOnTheWire")()
	x := newSessionIndexedAfterTheCorpus(t, quarantineEmbedder{})
	x.write(t, "2026-02-02-note.md", "the opening line names "+fruit+"\nand a second line follows\n")
	x.write(t, "2026-02-03-other.md", "an unrelated document about "+fruit+" trees\n")
	x.write(t, "2026-02-04-held.md", "quarantine: this document names "+fruit+" and cannot be embedded\n")
	x.settle(t)
	x.index(t)
	require.Equal(t, 1, x.waitIndexed(t), "the fixture did not leave the index one document short")

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": fruit, "mode": "hybrid",
	})

	assert.EqualValues(t, 1, out["unindexed"],
		"the answer does not say the index is short: a client cannot tell this corpus "+
			"from a whole one without reading the server's log (%v)", out)
	assert.NotEqual(t, true, out["degraded"],
		"a short index was sent as `degraded`, whose every notice ends \"returning exact and "+
			"term matches only\" — false of an answer whose two halves both ran (%v)", out)
	_, hasNotice := out["notice"]
	assert.False(t, hasNotice, "a short index wrote a degraded notice: %v", out)
	require.NotEmpty(t, rows(t, out), "the answer is empty, so nothing about it is observed")
}

// clause-search-unindexed: absent when the index holds every document. The complement,
// so present-and-1 is a statement rather than a field that is always there.
func TestMCP_SearchFiles_UnindexedAbsentWhenTheIndexIsWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_UnindexedAbsentWhenTheIndexIsWhole")()
	x := newSessionIndexedAfterTheCorpus(t, &hashEmbedder{})
	x.write(t, "2026-02-02-note.md", "the opening line names "+fruit+"\nand a second line follows\n")
	x.write(t, "2026-02-03-other.md", "an unrelated document about "+fruit+" trees\n")
	x.settle(t)
	x.index(t)
	require.Zero(t, x.waitIndexed(t), "the fixture did not index the whole corpus")

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": fruit, "mode": "hybrid",
	})
	_, present := out["unindexed"]
	assert.False(t, present, "a whole index sent `unindexed`: absent is what says it is whole (%v)", out)
}

// markerEmbedder embeds by counting three marker words, so the cosine between
// two documents is exactly computable from their texts: two documents with the
// same marker profile are a restatement pair (cosine 1), and one with a
// disjoint profile is orthogonal to both (cosine 0). Deterministic, offline.
type markerEmbedder struct{}

func (markerEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	low := strings.ToLower(text)
	v := make([]float64, 3)
	for i, m := range []string{"apple", "banana", "cherry"} {
		v[i] = float64(strings.Count(low, m))
	}
	if v[0]+v[1]+v[2] == 0 {
		v = []float64{0.001, 0.001, 0.001} // the constructor refuses all-zero
	}
	return vector.New(v)
}

func newMarkerSession(t *testing.T) *searchSession {
	t.Helper()
	ctx := context.Background()
	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "proj"))
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: markerEmbedder{}, Model: "marker-3", Dimensions: 3})
	storagetest.StartVectorWorker(t, s, 0)

	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-test", Version: "0.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "search_files", Description: "search"}, tools.SearchFilesHandler(s))
	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })
	return &searchSession{sess: sess, s: s}
}

// TestMCP_SearchFiles_ResemblesOnTheWire is the boundary pin for
// #clause-search-resembles, asserted on the bytes a client decodes: each row
// after the first carries `resembles` naming an EARLIER row and the cosine
// against it; a restatement reads near 1 and a distinct row's measured 0 is
// still PRESENT (measured is not absent); the first row and every degraded or
// exact row carry nothing.
func TestMCP_SearchFiles_ResemblesOnTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_ResemblesOnTheWire")()
	x := newMarkerSession(t)
	// Two restatements of one profile (apple apple banana), one orthogonal
	// document (cherry only). Every text contains the query word so all three
	// are retrieved; the twins outrank the cherry document on the meaning axis.
	x.write(t, "2026-01-01-original.md", "apple apple banana kumquat\n")
	x.write(t, "2026-01-02-restated.md", "apple apple banana kumquat too\n")
	x.write(t, "2026-01-03-other.md", "cherry cherry cherry kumquat\n")
	x.settle(t)
	// The index must be BUILT, or the answer degrades with "still building" and
	// the field is absent for a different reason than the one under test.
	deadline := time.After(30 * time.Second)
	for {
		_, _, embedded, _, _, _ := x.s.VectorCounters()
		if embedded >= 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("timeout waiting for the deterministic embedder: embedded=%d", embedded)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": "apple kumquat", "mode": "hybrid",
	})
	got := rows(t, out)
	require.Len(t, got, 3)

	t.Run("the first row carries nothing", func(t *testing.T) {
		_, present := got[0]["resembles"]
		assert.False(t, present, "no earlier row exists, so nothing was measured: %v", got[0])
	})

	t.Run("every later row points backward at an earlier row", func(t *testing.T) {
		seen := map[string]int{"": -1}
		for i, r := range got {
			if res, present := r["resembles"]; present {
				obj, ok := res.(map[string]any)
				require.True(t, ok, "resembles is %T, not an object", res)
				at, known := seen[obj["path"].(string)]
				assert.True(t, known && at < i,
					"row %d resembles %q, which is not an earlier row of this answer", i, obj["path"])
			}
			seen[r["path"].(string)] = i
		}
	})

	t.Run("a restatement reads near 1 and names its original", func(t *testing.T) {
		twinRows := 0
		for i, r := range got {
			p := r["path"].(string)
			if p != "2026-01-01-original.md" && p != "2026-01-02-restated.md" {
				continue
			}
			if res, present := r["resembles"]; present {
				obj := res.(map[string]any)
				assert.Greater(t, obj["similarity"].(float64), 0.99,
					"the twins share one profile, and row %d says so", i)
				twinRows++
			}
		}
		assert.Equal(t, 1, twinRows, "exactly one of the pair is the later row; the other is somebody's original")
	})

	t.Run("a measured low value is present, not absent", func(t *testing.T) {
		other := rowFor(t, out, "2026-01-03-other.md")
		res, present := other["resembles"]
		require.True(t, present,
			"the cherry document was MEASURED against the rows above it; a measured 0 must not "+
				"serialize like the degraded route's absence: %v", other)
		obj := res.(map[string]any)
		assert.Less(t, obj["similarity"].(float64), 0.1, "and the value says it resembles nothing above it")
	})

	t.Run("exact mode never carries it", func(t *testing.T) {
		exact := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": "kumquat"})
		for _, r := range rows(t, exact) {
			_, present := r["resembles"]
			assert.False(t, present, "mode:\"exact\" never embeds, so nothing is measurable: %v", r)
		}
	})
}

// TestMCP_SearchFiles_ResemblesAbsentOnTheDegradedRoute: the degrade route has
// no cosines at all, and the field's ABSENCE — not a zero — is what crosses the
// wire, on every row.
func TestMCP_SearchFiles_ResemblesAbsentOnTheDegradedRoute(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_ResemblesAbsentOnTheDegradedRoute")()
	x := newSearchSession(t, nil) // no embedder at all
	seedDated(t, x)

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": fruit, "mode": "hybrid",
	})
	require.Equal(t, true, out["degraded"])
	require.NotEmpty(t, rows(t, out))
	for _, r := range rows(t, out) {
		_, present := r["resembles"]
		assert.False(t, present,
			"no vector exists on this route, so no pair was measured for any row — and absence "+
				"is the statement, not similarity 0: %v", r)
	}
}

// --- the answer's figure: docs/contracts/mcp-v1.md#clause-search-spread -------

// TestMCP_SearchFiles_SpreadOnTheWire: hybrid mode carries one figure for the
// whole answer — `spread`, the standard deviation of the `resembles` values the
// response's own rows carry — and it equals what those rows imply, computed
// here from the same serialized answer. Exact mode never carries it.
func TestMCP_SearchFiles_SpreadOnTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_SpreadOnTheWire")()
	x := newMarkerSession(t)
	x.write(t, "2026-01-01-original.md", "apple apple banana kumquat\n")
	x.write(t, "2026-01-02-restated.md", "apple apple banana kumquat too\n")
	x.write(t, "2026-01-03-other.md", "cherry cherry cherry kumquat\n")
	x.settle(t)
	deadline := time.After(30 * time.Second)
	for {
		_, _, embedded, _, _, _ := x.s.VectorCounters()
		if embedded >= 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("timeout waiting for the deterministic embedder: embedded=%d", embedded)
		default:
			time.Sleep(20 * time.Millisecond)
		}
	}

	out := x.call(t, map[string]any{
		"namespace": "ns", "project_name": "proj", "query": "apple kumquat", "mode": "hybrid",
	})
	got := rows(t, out)
	require.Len(t, got, 3)

	raw, present := out["spread"]
	require.True(t, present, "three rows, two carried values: the answer carries its figure: %v", out)
	sd, ok := raw.(float64)
	require.True(t, ok, "spread is %T, not a number", raw)

	// The figure the response's own rows imply — no other population in reach.
	var vals []float64
	for _, r := range got {
		if res, has := r["resembles"]; has {
			obj, isObj := res.(map[string]any)
			require.True(t, isObj)
			vals = append(vals, obj["similarity"].(float64))
		}
	}
	require.Len(t, vals, 2, "the first row carries nothing; the other two carry one value each")
	mean := (vals[0] + vals[1]) / 2
	exp := math.Sqrt(((vals[0]-mean)*(vals[0]-mean) + (vals[1]-mean)*(vals[1]-mean)) / 2)
	assert.InDelta(t, exp, sd, 1e-9,
		"`spread` is the standard deviation of the `resembles` values this same answer carries")

	t.Run("exact mode never carries it", func(t *testing.T) {
		exact := x.call(t, map[string]any{"namespace": "ns", "project_name": "proj", "query": "kumquat"})
		_, has := exact["spread"]
		assert.False(t, has, "mode:\"exact\" never embeds, so no row carries a value to measure: %v", exact)
	})
}

// TestMCP_SearchFiles_SpreadAbsentWhenNothingWasMeasured: absence carries
// absence — a degraded answer and a one-row answer serialize NO `spread` key,
// which is not a spread of 0.0.
func TestMCP_SearchFiles_SpreadAbsentWhenNothingWasMeasured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_SpreadAbsentWhenNothingWasMeasured")()
	t.Run("the degraded route", func(t *testing.T) {
		x := newSearchSession(t, nil) // no embedder at all
		seedDated(t, x)
		out := x.call(t, map[string]any{
			"namespace": "ns", "project_name": "proj", "query": fruit, "mode": "hybrid",
		})
		require.Equal(t, true, out["degraded"])
		require.NotEmpty(t, rows(t, out))
		_, present := out["spread"]
		assert.False(t, present,
			"no vector exists on this route, so no row carries a value and the answer has no figure: %v", out)
	})

	t.Run("a one-row answer", func(t *testing.T) {
		x := newMarkerSession(t)
		x.write(t, "2026-01-01-alone.md", "apple apple banana kumquat\n")
		x.settle(t)
		deadline := time.After(30 * time.Second)
		for {
			_, _, embedded, _, _, _ := x.s.VectorCounters()
			if embedded >= 1 {
				break
			}
			select {
			case <-deadline:
				t.Fatalf("timeout waiting for the deterministic embedder: embedded=%d", embedded)
			default:
				time.Sleep(20 * time.Millisecond)
			}
		}
		out := x.call(t, map[string]any{
			"namespace": "ns", "project_name": "proj", "query": "apple kumquat", "mode": "hybrid",
		})
		require.Len(t, rows(t, out), 1)
		_, present := out["spread"]
		assert.False(t, present,
			"a single row carries no value, so there is nothing to measure a spread of — "+
				"a phantom zero for the first row would be a measurement nobody took: %v", out)
	})
}
