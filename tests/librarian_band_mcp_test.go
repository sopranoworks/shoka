package tests

// --- band: docs/contracts/mcp-v1.md#clause-ask-band ---------------------------
//
// The caller's coarse choice of how far from the question the librarian gathers,
// asserted through a real MCP session: absent is normal, loose gathers what strong does
// not, and a fourth value is an error on the wire.
//
// # It was search_files' and it is the librarian's (2026-09-04, open.md BB)
//
// This file is tests/search_files_band_mcp_test.go moved, and it asserts the same three
// things it asserted there — the default, the strict direction, and the refusal — at the
// other door. The band was put on `search_files` on 2026-09-04 and taken off it the same
// day: that tool RETURNS ROWS, and a caller looking at every row's score and provenance
// needs nothing from the product to help it ignore one. `ask_the_librarian`'s reader
// never sees a row. Candidates go to the judge, the judge's order goes to a model, and
// prose comes back, so nothing downstream can tell that a weak candidate was in the set
// — which is the case for letting the caller say how wide to gather, and it is why the
// parameter is here.
//
// The one assertion that did NOT move is at the bottom: `search_files` takes no band, and
// a request naming one is refused rather than ignored.
//
// # No model, no endpoint, no network
//
// The chat backend is libbench.ServedReader — it issues one search and answers out of
// what that search served — and the embedder is the marked one below, a pure function of
// its input. The transport is a pair of in-process pipes. What is observed is which
// documents the retrieval put in front of the backend, which is what a band decides.

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// markedEmbedder answers a text by the MARKER it carries — a vector per marker word, and
// a default for a text carrying none — so a document's cosine to the query is the
// fixture's to state rather than a hash's to produce. The query carries the first
// marker's vector.
type markedEmbedder struct {
	marks map[string][]float64
	other []float64
}

func (m markedEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	for mark, v := range m.marks {
		if strings.Contains(text, mark) {
			return vector.New(v)
		}
	}
	return vector.New(m.other)
}

const bandQuery = "beacon"

// bandCorpus is the fixture: four documents at four cosines to the query — 1.0, 0.6, 0.3
// and 0.0 — plus two more at 0.0 so the project is not a handful. None contains the query
// as a substring and none shares a term with it, so every candidate is the meaning half's
// and the band is the only thing deciding it.
//
// The three bands cut it in three places, and the librarian reads the top
// librarian.AutoReadPlaces() of what it is given:
//
//	strong (floor above 0.6) → on.md alone
//	normal (floor above 0.3) → on.md, mid.md
//	loose  (no floor)        → every document; three of them take the read places
//
// So the read set grows strictly with the band, which is the property under test.
//
// MEASURED, not predicted: at loose the third place goes to off.md and not to low.md,
// which sits above it on cosine. low.md's vector is a near-copy of mid.md's (0.943
// between them), and declining a near-copy in favour of something the selection does not
// already hold is what MMR is for (search.mmrLambda). The assertions below are therefore
// written as set relations and a strict growth, never as a predicted third document.
// Only strong's set is named outright, because at strong there is one candidate.
var bandCorpus = []struct{ path, body string }{
	{"on.md", "ONMARK the very topic, restated in its own words\n"},
	{"mid.md", "MIDMARK a neighbouring matter, related but not the same\n"},
	{"low.md", "LOWMARK a distant subject with a passing connection\n"},
	{"off.md", "nothing whatsoever about anything nearby\n"},
	{"other-1.md", "an unrelated note about a different afternoon\n"},
	{"other-2.md", "another unrelated note about a different week\n"},
}

func bandEmbedder() markedEmbedder {
	return markedEmbedder{
		marks: map[string][]float64{
			bandQuery: {1, 0, 0, 0, 0, 0, 0, 0},
			"ONMARK":  {1, 0, 0, 0, 0, 0, 0, 0},
			"MIDMARK": {0.6, 0.8, 0, 0, 0, 0, 0, 0},
			"LOWMARK": {0.3, 0.9539392, 0, 0, 0, 0, 0, 0},
		},
		other: []float64{0, 0, 0, 1, 0, 0, 0, 0},
	}
}

// bandSession is one MCP session over the fixture project, with the production
// ask_the_librarian handler over the production librarian and the stand-in as its
// backend.
type bandSession struct {
	sess *mcp.ClientSession
	s    *storage.FSGitStorage
}

func newBandSession(t *testing.T) *bandSession {
	t.Helper()
	ctx := context.Background()
	at := time.Now().Truncate(time.Second)

	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "proj"))
	// One instant for every document, so recency ties everywhere and the tie-break falls
	// to the path — the same reason the stand-in builder fixes it.
	s.SetCommitClock(func() time.Time { return at })
	for _, d := range bandCorpus {
		_, werr := s.WriteFileVersioned("ns", "proj", d.path, d.body, "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	emb := bandEmbedder()
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: "marked-8", Dimensions: 8})
	s.StartVectorWorker(ctx, 0)
	short, werr := s.WaitVectorReady(t.Context(), "ns", "proj")
	require.NoError(t, werr)
	require.Zero(t, short, "FIXTURE: every document must be indexed")

	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-band", Version: "0.0.0"}, nil)
	lib := librarian.New(&libbench.ServedReader{Query: bandQuery, Limit: 10}, standInSteps)
	mcp.AddTool(srv, &mcp.Tool{Name: "ask_the_librarian"}, tools.AskTheLibrarianHandler(s, lib, nil))
	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "band-client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	return &bandSession{sess: sess, s: s}
}

// gathered is the documents the librarian READ into its answer, at the given band, as the
// client decoded them from the wire. Each band gets its own session, because the stand-in
// holds the turn counter for one ask.
func gathered(t *testing.T, band string) []string {
	t.Helper()
	x := newBandSession(t)
	args := map[string]any{
		"namespace": "ns", "project_name": "proj",
		"question": "What does this project say about the topic named in its documents?",
	}
	if band != "" {
		args["band"] = band
	}
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "ask_the_librarian", Arguments: args})
	require.NoError(t, err, "the MCP call itself")
	require.False(t, res.IsError, "ask_the_librarian returned an error result: %+v", res.Content)
	out, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok, "structured content is %T, not an object", res.StructuredContent)
	got := pathsOf(t, objects(t, out, "sources"))
	sort.Strings(got)
	return got
}

// TestMCP_AskTheLibrarian_BandOnTheWire: the band the caller names reaches the
// librarian's own search, and loose gathers a document strong does not.
func TestMCP_AskTheLibrarian_BandOnTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_AskTheLibrarian_BandOnTheWire")()
	absent := gathered(t, "")
	normal := gathered(t, "normal")
	strong := gathered(t, "strong")
	loose := gathered(t, "loose")
	t.Logf("absent=%v normal=%v strong=%v loose=%v", absent, normal, strong, loose)

	require.Equal(t, normal, absent, "a request that names no band is a request at normal")
	require.Subset(t, normal, strong, "a document strong gathers, normal gathers")
	require.Subset(t, loose, normal, "a document normal gathers, loose gathers")
	require.Greater(t, len(normal), len(strong), "normal gathers a document strong does not")
	require.Greater(t, len(loose), len(normal), "loose gathers a document normal does not")
	require.Equal(t, []string{"on.md"}, strong, "strong narrows to the document on the question")

	// A fourth value is an error result on the wire, never silently the default.
	x := newBandSession(t)
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ask_the_librarian",
		Arguments: map[string]any{
			"namespace": "ns", "project_name": "proj", "question": "anything at all", "band": "stronk",
		},
	})
	require.NoError(t, err, "the MCP call itself")
	require.True(t, res.IsError, "band %q must be an error result, not an ask at normal: %+v", "stronk", res.Content)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Contains(t, text.Text, "band", "the error names the parameter: %s", text.Text)
}

// TestMCP_SearchFiles_TakesNoBand is the other half of the move: the parameter is gone
// from `search_files`, and a request that names one is REFUSED rather than ignored.
//
// It is refused by the tool's own input schema, which the SDK infers from
// tools.SearchFilesInput and which forbids additional properties — so the refusal is a
// consequence of the field not existing, not a check somebody remembered to write. That
// is the answer to "refused or ignored": a caller that sends a band is told, and never
// left believing a search was narrowed when it was not.
func TestMCP_SearchFiles_TakesNoBand(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_SearchFiles_TakesNoBand")()
	x := newSearchSession(t, hashEmbedder{})
	x.write(t, "one.md", "a document about "+fruit+"\n")
	x.settle(t)

	base := map[string]any{
		"project_name": "proj", "namespace": "ns", "query": fruit,
		"mode": "hybrid", "search_in": "content", "limit": 10,
	}
	// FIXTURE: the same call without the band is an ordinary answer, so what fails below
	// is the band and not the request.
	x.call(t, base)

	withBand := map[string]any{"band": "loose"}
	for k, v := range base {
		withBand[k] = v
	}
	res, err := x.sess.CallTool(context.Background(), &mcp.CallToolParams{Name: "search_files", Arguments: withBand})
	require.NoError(t, err, "the MCP call itself")
	require.True(t, res.IsError, "search_files must refuse a band, not ignore it; it answered: %v", res.StructuredContent)
	text, ok := res.Content[0].(*mcp.TextContent)
	require.True(t, ok)
	require.Contains(t, text.Text, "band", "the refusal names the property it refused: %s", text.Text)
	t.Logf("search_files refused a band: %s", text.Text)
}
