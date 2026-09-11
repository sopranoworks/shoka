package librariansrc

// The shortfall reaches the librarian's answer (2026-09-03, AK).
//
// `4508a689` established one number — how many of a project's documents the chunk index
// does not hold, as of the pass that last concluded — and carried it to the search door,
// onto `search_files`' wire answer and into the contract. It stopped at THIS adapter: the
// librarian read the same result, took its rows and its term coverage, and dropped the
// field, so `ask_the_librarian` synthesised over a short corpus and said nothing.
//
// These are the two hermetic pins. Neither contacts anything: the store is real, the
// embedder is a stand-in that REFUSES one document, and the chat backend is a scripted
// client in this package. The third pin — the same fact through the MCP door — is
// tests/librarian_shortfall_mcp_test.go, because a Go struct field says nothing about
// what a caller received.
//
// What each holds:
//
//   - TestTheShortfallReachesTheLibrariansAnswer: a project one of whose documents the
//     embedder refuses answers with Trace.Unindexed equal to what the DOOR says, and the
//     door is asked separately so the number is proved carried rather than recounted.
//   - TestAWholeProjectCarriesNoShortfallToTheAnswer: the complement, so the first cannot
//     be satisfied by a field that is always set — the shape 4508a689's
//     TestAWholeProjectIsNotMarkedShort has.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// shortfallRefusal is the token whose document the stand-in embedder will not take. It is
// written into ONE document of the fixture and into nothing else, so the shortfall this
// fixture produces is exactly one.
const shortfallRefusal = "ZREFUSE"

// shortfallEmbedder is a bag-of-words embedder that refuses any text carrying `refuse`.
// It is the smallest thing that produces a real short index: the sweep embeds every other
// document, fails this one, concludes the pass, and the store counts what it left.
//
// `refuse` empty means it refuses nothing, which is the whole-project arm.
type shortfallEmbedder struct{ refuse string }

func (e shortfallEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	if e.refuse != "" && strings.Contains(text, e.refuse) {
		return nil, fmt.Errorf("the stand-in endpoint refused this text")
	}
	v := make([]float64, 64)
	any := false
	for _, w := range strings.Fields(strings.ToLower(text)) {
		if len(w) < 3 {
			continue
		}
		var h uint32 = 2166136261
		for i := 0; i < len(w); i++ {
			h ^= uint32(w[i])
			h *= 16777619
		}
		v[h%64]++
		any = true
	}
	if !any {
		v[0] = 1
	}
	return vector.New(v)
}

var _ llm.Embedder = shortfallEmbedder{}

// shortfallProject builds a small project, indexes it with an embedder that refuses
// `refuse`, and returns the store with the shortfall the store itself concluded.
//
// The shortfall is READ BACK from the store rather than assumed from the fixture: a
// fixture that believes it produced a short index while the sweep produced a whole one
// would make every assertion below vacuous, which is what the require on it is for.
func shortfallProject(t *testing.T, refuse string) (*storage.FSGitStorage, string, string, int) {
	t.Helper()
	const ns, proj = "ak", "short"
	s := newStore(t)
	project(t, s, ns, proj)

	write(t, s, ns, proj, "guide/routing.md",
		"# Routing\n\nThe router resolves an envelope to an office and hands it on.\n")
	write(t, s, ns, proj, "guide/receipts.md",
		"# Receipts\n\nA delivery receipt is written when the office accepts an envelope.\n")
	write(t, s, ns, proj, "guide/retries.md",
		"# Retries\n\nA refused envelope is retried on the outbox cursor's next pass.\n")
	// The one document the embedder will not take. It is ABOUT the same subject as the
	// others, so a search for that subject is a search whose meaning half is missing a
	// document it would otherwise have ranked.
	write(t, s, ns, proj, "guide/envelopes.md",
		"# Envelopes "+shortfallRefusal+"\n\nAn envelope carries the routing address, the "+
			"office it is bound for and the receipt it will produce.\n")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: shortfallEmbedder{refuse: refuse}, Model: "ak-shortfall-64", Dimensions: 64,
	})
	s.StartVectorWorker(context.Background(), 0)
	short, err := s.WaitVectorReady(t.Context(), ns, proj)
	require.NoError(t, err, "the offline vector index never concluded a pass")
	return s, ns, proj, short
}

// askOverShortfallProject drives one full Ask over the project through the production
// adapter and the production loop, with a scripted backend that searches once and answers.
func askOverShortfallProject(t *testing.T, s *storage.FSGitStorage, ns, proj, query string) librarian.Result {
	t.Helper()
	root, err := s.ProjectPath(ns, proj)
	require.NoError(t, err)

	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: "s1", Name: "search",
			Input: mustJSON(map[string]any{"query": query}),
		}}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "an answer"}}},
	}}

	res, err := librarian.New(client, 4).Ask(context.Background(), librarian.Request{
		Question: query,
		Root:     root,
		Corpus:   NewCorpus(s, ns, proj).WithVectorSearch(s),
	})
	require.NoError(t, err, "Ask")
	require.GreaterOrEqual(t, res.Trace.Searches, 1,
		"FIXTURE: the run issued no search, so there is no corpus for the answer to be short of")
	return res
}

// TestTheShortfallReachesTheLibrariansAnswer is the pin AK names: the librarian answering
// over a short project carries the shortfall to R.
//
// It asserts the number is the DOOR'S. The same question is put to
// SearchFilesForAnswer directly and the two are compared, so a consumer that counted
// documents for itself — the one thing never.md's *Shape* forbids here — would have to
// arrive at the same answer by a second route to pass, and a consumer that dropped the
// field cannot pass at all.
func TestTheShortfallReachesTheLibrariansAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheShortfallReachesTheLibrariansAnswer")()
	s, ns, proj, short := shortfallProject(t, shortfallRefusal)
	require.Equal(t, 1, short,
		"FIXTURE: the sweep was meant to leave exactly the refused document out, and left %d", short)

	const query = "envelope routing office receipt"

	// What the DOOR says, asked separately and first.
	door, err := s.SearchFilesForAnswer(context.Background(), ns, proj, query, "content", 10, "", "", search.BandNormal, 0, nil)
	require.NoError(t, err)
	require.Equal(t, short, door.Unindexed,
		"FIXTURE: the door must report the shortfall the store concluded")

	res := askOverShortfallProject(t, s, ns, proj, query)

	require.Equal(t, door.Unindexed, res.Trace.Unindexed,
		"the shortfall the door reported is the shortfall the answer carries — carried, not recounted")
	require.Equal(t, 1, res.Trace.Unindexed,
		"the answer says the corpus it was synthesised over was short by one document")

	// And the adapter's own capability answers the same, which is the boundary the fact
	// used to stop at.
	c := NewCorpus(s, ns, proj).WithVectorSearch(s)
	_, err = c.Search(context.Background(), query, 10)
	require.NoError(t, err)
	require.Equal(t, 1, c.UnindexedOfLastSearch(),
		"the adapter reports the last search's shortfall")
	var _ librarian.IndexShortfall = c
}

// TestAWholeProjectCarriesNoShortfallToTheAnswer is the complement, and it is what stops
// the pin above being satisfiable by a field that is always set: the same corpus, the same
// question, the same loop, and an embedder that refuses nothing.
func TestAWholeProjectCarriesNoShortfallToTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAWholeProjectCarriesNoShortfallToTheAnswer")()
	s, ns, proj, short := shortfallProject(t, "")
	require.Zero(t, short,
		"FIXTURE: nothing was refused, so the index holds every document; the store says %d", short)

	res := askOverShortfallProject(t, s, ns, proj, "envelope routing office receipt")
	require.Zero(t, res.Trace.Unindexed,
		"a whole project's answer carries no shortfall")
}
