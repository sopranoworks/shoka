package tests

// `ask_the_librarian` tells its own reader the corpus was short (2026-09-03, AK §3).
//
// This is the third of AK's pins and the only one that reads the WIRE. The other two are
// hermetic tests of Result.Trace in internal/librariansrc; a Go struct field with a value
// in it says nothing about what a caller received, and the whole of this item is about
// what a caller is told. Every assertion below reads res.StructuredContent — the object
// the CLIENT SESSION decoded from bytes that crossed an MCP transport — which is the
// discipline librarian_standin_mcp_test.go and search_files_mcp_test.go already apply to
// their own contract clauses.
//
// # No model, no endpoint, no network
//
// The store is real and the handler is the production handler. The chat backend is
// libbench.ServedReader, which answers out of what the search served. The embedder is a
// bag-of-words stand-in that REFUSES one document, which is what makes the index short —
// no ollama, no probe, no build against anything. The transport is
// mcp.NewInMemoryTransports, so this file does not open a socket at all.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

const (
	shortfallNS      = "ns"
	shortfallProject = "shortfall"
	// shortfallQuery is the one search the stand-in backend issues, and it is about the
	// subject every document of the fixture shares — including the one the embedder
	// refuses, so the meaning half is missing a document it would otherwise rank.
	shortfallQuery = "envelope routing office receipt"
	// shortfallRefusalToken is written into exactly one document.
	shortfallRefusalToken = "ZREFUSE"
)

// refusingHashEmbedder is libbench.HashEmbedder with one document taken away from it.
// Refusing on the TEXT rather than on a path is what the real backend does: it is handed
// a chunk and answers, or does not.
type refusingHashEmbedder struct{ refuse string }

func (e refusingHashEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	if e.refuse != "" && strings.Contains(text, e.refuse) {
		return nil, fmt.Errorf("the stand-in endpoint refused this text")
	}
	return libbench.HashEmbedder{}.Embed(ctx, text)
}

var _ llm.Embedder = refusingHashEmbedder{}

// newShortfallSession builds a project whose chunk index is short by `refuse`'s one
// document (or whole, when refuse is ""), wires the production handler over the
// production librarian, and returns the client session with the shortfall the STORE
// concluded — read back rather than assumed, so a fixture that produced the wrong index
// fails as a fixture instead of as an assertion.
func newShortfallSession(t *testing.T, refuse string) (*mcp.ClientSession, int) {
	t.Helper()
	ctx := context.Background()

	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject(shortfallNS, shortfallProject))

	write := func(path, body string) {
		_, werr := s.WriteFileVersioned(shortfallNS, shortfallProject, path, body, "")
		require.NoError(t, werr)
	}
	write("guide/routing.md",
		"# Routing\n\nThe router resolves an envelope to an office and hands it on.\n")
	write("guide/receipts.md",
		"# Receipts\n\nA delivery receipt is written when the office accepts an envelope.\n")
	write("guide/retries.md",
		"# Retries\n\nA refused envelope is retried on the outbox cursor's next pass.\n")
	write("guide/envelopes.md",
		"# Envelopes "+shortfallRefusalToken+"\n\nAn envelope carries the routing address, "+
			"the office it is bound for and the receipt it will produce.\n")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder:   refusingHashEmbedder{refuse: refuse},
		Model:      libbench.HashEmbedderModel,
		Dimensions: libbench.HashEmbedderDims,
	})
	s.StartVectorWorker(ctx, 0)
	short, err := s.WaitVectorReady(t.Context(), shortfallNS, shortfallProject)
	require.NoError(t, err, "the offline vector index never concluded a pass")

	lib := librarian.New(&libbench.ServedReader{Query: shortfallQuery, Limit: 10}, standInSteps)
	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-shortfall", Version: "0.0.0"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "ask_the_librarian"}, tools.AskTheLibrarianHandler(s, lib, nil))

	ct, st := mcp.NewInMemoryTransports()
	_, err = srv.Connect(ctx, st, nil)
	require.NoError(t, err)
	client := mcp.NewClient(&mcp.Implementation{Name: "shortfall-client", Version: "0"}, nil)
	sess, err := client.Connect(ctx, ct, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = sess.Close() })

	return sess, short
}

// askShortfall issues one ask_the_librarian call and returns the answer as the CLIENT
// decoded it from the wire.
func askShortfall(t *testing.T, sess *mcp.ClientSession) map[string]any {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ask_the_librarian",
		Arguments: map[string]any{
			"namespace":    shortfallNS,
			"project_name": shortfallProject,
			"question":     shortfallQuery,
		},
	})
	require.NoError(t, err, "the MCP call itself")
	require.False(t, res.IsError, "ask_the_librarian returned an error result: %+v", res.Content)
	out, ok := res.StructuredContent.(map[string]any)
	require.True(t, ok, "structured content is %T, not an object", res.StructuredContent)
	return out
}

// TestMCP_AskTheLibrarian_UnindexedOnTheWire is what §2 decided the loop does, asserted
// through the door: a caller who is handed prose and never sees the corpus is told, in a
// field they can branch on, that the corpus was short.
//
// docs/contracts/mcp-v1.md#clause-ask-unindexed.
func TestMCP_AskTheLibrarian_UnindexedOnTheWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_AskTheLibrarian_UnindexedOnTheWire")()
	sess, short := newShortfallSession(t, shortfallRefusalToken)
	require.Equal(t, 1, short,
		"FIXTURE: the sweep was meant to leave exactly the refused document out, and left %d", short)

	out := askShortfall(t, sess)

	// The answer is still an answer: this field describes the CORPUS, not a failure.
	answer, ok := out["answer"].(string)
	require.True(t, ok, "answer is %T, not a string", out["answer"])
	require.NotEmpty(t, strings.TrimSpace(answer), "a short corpus still produces an answer")

	raw, ok := out["unindexed"]
	require.True(t, ok, "the answer over a short project carries `unindexed`; the caller got: %+v", out)
	n, ok := raw.(float64)
	require.True(t, ok, "unindexed is %T, not a JSON number", raw)
	require.Equal(t, float64(short), n,
		"the count on the wire is the one the store concluded")

	// And it is not reported as a not-found, which is the neighbouring field it must
	// never be folded into: the corpus was short AND the question was answered.
	require.NotEqual(t, true, out["searched_and_not_found"],
		"a short corpus is not a not-found verdict")
}

// TestMCP_AskTheLibrarian_UnindexedAbsentWhenTheIndexIsWhole is the complement at the
// door, so the field above cannot be satisfied by something always present: the same
// fixture with nothing refused omits the key entirely.
func TestMCP_AskTheLibrarian_UnindexedAbsentWhenTheIndexIsWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMCP_AskTheLibrarian_UnindexedAbsentWhenTheIndexIsWhole")()
	sess, short := newShortfallSession(t, "")
	require.Zero(t, short,
		"FIXTURE: nothing was refused, so the index holds every document; the store says %d", short)

	out := askShortfall(t, sess)
	_, present := out["unindexed"]
	require.False(t, present,
		"a whole index sends no `unindexed` key; the caller got: %+v", out)
}
