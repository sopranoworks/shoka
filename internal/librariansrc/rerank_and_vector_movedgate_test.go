package librariansrc_test

// It moved to the external test package on 2026-08-28, with the live cross-encoder gate it
// shares `expectedJudgedOrder`, `recordingCrossEncoder`, `gateTFEmbedder` and `matchPaths`
// with. `rerank_arith_gate_test.go`'s header has the whole reason; the short of it is that
// the live gate's ladder head had to reach the test configuration's reader, the reader
// cannot be in `package librariansrc` (an import cycle through `libbench`), and copying the
// shared arithmetic across the boundary would have destroyed the one guarantee it exists for
// — that the live gate and this one cannot assert two different spellings of the stage's
// rule. Nothing about either test changed in the move except `corpus_test.go`'s three
// helpers, which are inlined at their call sites here.
//
// The cross-encoder gate's and the semantic gate's our-code halves, off the ladder (the
// 2026-08-26 directives "the ten that are left" §2 and "ask_the_librarian answers, end
// to end, here" §3).
//
// # What each of the two live gates is, and what is left of it here
//
// TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder already runs almost entirely
// offline: its store, its corpus and its retrieval are local, and it says so — "the only
// live surface in this gate is the judge". What it asks of the deployment is that the
// CONFIGURED judge's verdicts reach the order unmangled through the real door. What it
// asks of Shoka is that a judge installed on the store is asked exactly once, is shown
// the whole pre-judge order, and has its scores turned into an order by the stage's rule.
// The second half needs no endpoint: it needs verdicts, and verdicts can be supplied.
//
// TestSearch_SemanticMatch_Integration is the deployment's embedder making a
// semantically-related document reachable from a query sharing none of its words. The
// MEANING is the embedder's and stays there. The path the meaning travels — the vector
// config, the worker, the index, the corpus adapter, and a hit arriving with a cosine and
// a retrieval name attached — is ours, and a hash function drives all of it.
//
// # Neither of these chooses a model
//
// The judge here returns numbers computed from the passage list's own shape; the embedder
// is gateTFEmbedder, feature-hashed term frequency, the same stand-in the live
// cross-encoder gate already uses for its store. No endpoint is dialled and no model name
// is written down.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// reversingJudge is a stand-in cross-encoder: it scores the passages it is shown by
// their POSITION, LAST first, so its verdicts and the retrieval order are opposites.
//
// It is not a model and it is not a model's stand-in — it is a source of verdicts. The
// gate never asserts that these verdicts are good; it computes the expected order FROM
// them, through the same expectedJudgedOrder the live gate uses, and asserts the door
// produced that. Opposing the retrieval order is deliberate: a judge whose verdicts
// happen to agree with the ranking would leave a gate green that never installed it.
type reversingJudge struct{}

func (reversingJudge) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	out := make([]float64, len(passages))
	for i := range passages {
		out[i] = float64(i)
	}
	return out, nil
}

var _ llm.Ranker = reversingJudge{}

// TestGate_TheOrderOutOfTheDoorIsTheJudgesScoresOrder is
// TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder's our-code half.
//
// Three things are asserted and they are three different claims:
//
//	the judge is ASKED, exactly once, by the shipped search path;
//	it is SHOWN the whole pre-judge order, one passage per row;
//	the order that comes out is ITS SCORES' ORDER under the stage's rule, at every
//	position.
//
// The first two are what an offline arithmetic test beside the stage cannot say — a test
// that calls the stage cannot observe whether the door calls it. The third is the same
// arithmetic the live gate checks, and it is computed here by the same function, so the
// two cannot drift into asserting different rules.
//
// What is left on the ladder afterwards is the sentence the live gate already uses for
// itself: that the DEPLOYMENT'S configured cross-encoder, over HTTP, returns one score
// per passage in passage order. That is the endpoint's behaviour and the client's, and
// nothing here stands in for it.
func TestGate_TheOrderOutOfTheDoorIsTheJudgesScoresOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheOrderOutOfTheDoorIsTheJudgesScoresOrder")()
	// corpus_test.go's newStore/project/write, inlined (see the header).
	s, serr := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, serr, "NewFSGitStorage")
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "rerankmoved"), "CreateProject")
	// The live gate's own six documents, so the two gates rank the same corpus.
	docs := map[string]string{
		"notes/lunch.md":        "The cafeteria rotates its lunch menu weekly, repository of soups and layout of trays decided by the kitchen.",
		"notes/colours.md":      "The office walls are painted in bare neutral colours, stored decision from the facilities survey.",
		"notes/travel.md":       "Travel bookings are stored in the shared calendar, and the layout of the itinerary is decided per trip.",
		"notes/naming.md":       "Service naming follows the repository conventions; a bare name is rejected by the linter.",
		"notes/backup.md":       "Backups are stored nightly; the repository layout of the backup volume is decided by the operators.",
		"design/repo-layout.md": "GitCote repositories are stored bare, and that is decided in the storage layer's repository layout, documented here.",
	}
	for path, content := range docs {
		_, werr := s.WriteFileVersioned("ns", "rerankmoved", path, content, "")
		require.NoError(t, werr, path)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: gateTFEmbedder{dims: 256}, Model: "gate-tf-256"})
	storagetest.StartVectorWorker(t, s, 0)

	const question = "Are GitCote repositories stored bare, and where is that decided?"
	deadline := time.Now().Add(60 * time.Second)
	var before storage.HybridSearchResult
	for {
		var err error
		before, err = s.SearchFilesHybrid(context.Background(), "ns", "rerankmoved", question, "content", 10, "", "")
		require.NoError(t, err)
		if !before.Degraded {
			break
		}
		require.False(t, time.Now().After(deadline), "the offline vector index did not become ready")
		time.Sleep(100 * time.Millisecond)
	}
	pre := matchPaths(before.Matches)
	t.Logf("retrieval order before the judge: %v", pre)
	require.GreaterOrEqual(t, len(pre), 3, "enough rows for an order to be a subject at all")

	rec := &recordingCrossEncoder{ce: reversingJudge{}}
	s.SetRerankJudge(search.Sending(rec))
	defer s.SetRerankJudge(search.Sending(nil))

	after, err := s.SearchFilesHybrid(context.Background(), "ns", "rerankmoved", question, "content", 10, "", "")
	require.NoError(t, err)
	got := matchPaths(after.Matches)

	require.Equal(t, 1, rec.calls, "the judge was asked exactly once, by the shipped search path")
	require.NoError(t, rec.err)
	require.Len(t, rec.scores, len(rec.gotPass), "one score per passage, in passage order")
	require.Len(t, rec.gotPass, len(pre),
		"this corpus fits the judge's pool, so the judge was shown the whole pre-judge order")

	want := expectedJudgedOrder(pre, rec.scores)
	for i, p := range pre {
		t.Logf("  score %+.4f  %s", rec.scores[i], p)
	}
	// The fixture's own property, stated before the assertion rests on it: these
	// verdicts REORDER. A judge that agreed with the retrieval would make the assertion
	// below true whether or not it was ever installed.
	require.NotEqual(t, pre, want,
		"FIXTURE: the stand-in's verdicts must produce an order different from the retrieval's, "+
			"or this gate passes on a judge that was never consulted")
	require.Equal(t, want, got,
		"the order out of the door is the judge's own scores' order under the stage's rule, at every position")
	t.Logf("order after the judge: %v", got)
}

// TestGate_AVectorHitCarriesItsCosineThroughTheCorpusAdapter is
// TestSearch_SemanticMatch_Integration's our-code half.
//
// The live gate's subject is whether a real embedder puts semantically-near text near.
// That is the embedder's and it stays on the ladder. Everything the meaning has to travel
// through to become a hit is ours, and none of it needs meaning to be exercised:
//
//	the vector config is accepted and the worker embeds every document;
//	the search stops reporting itself degraded once the index is built;
//	the corpus adapter, given the store's vector search, returns a hit whose row says
//	which retrieval found it and carries the cosine that retrieval computed.
//
// The last one is the part nothing else observes end to end. `Hit.Match` and
// `Hit.Similarity` did not cross the corpus boundary until 2026-08-26; before that, past
// that type nothing could say by which retrieval a document arrived. A hit arriving with
// neither is the adapter dropping a fact the path already had.
func TestGate_AVectorHitCarriesItsCosineThroughTheCorpusAdapter(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_AVectorHitCarriesItsCosineThroughTheCorpusAdapter")()
	ctx := context.Background()
	// corpus_test.go's newStore/project/write, inlined (see the header).
	s, serr := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, serr, "NewFSGitStorage")
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "vecmoved"), "CreateProject")

	// Three documents on unrelated subjects, as the live gate has.
	for path, content := range map[string]string{
		"cooking.md":     "Recipe for chocolate cake: mix flour, sugar, cocoa, eggs, and butter. Bake at 350F for 30 minutes.",
		"programming.md": "Go's goroutines provide lightweight concurrency. Use channels for communication between goroutines.",
		"gardening.md":   "Plant tomatoes in spring after the last frost. Water regularly and provide full sunlight.",
	} {
		_, werr := s.WriteFileVersioned("ns", "vecmoved", path, content, "")
		require.NoError(t, werr, path)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: gateTFEmbedder{dims: 256}, Model: "gate-tf-256"})
	storagetest.StartVectorWorker(t, s, 0)

	// Every document embedded — the worker's own counters, not an inference from a
	// search result.
	deadline := time.Now().Add(60 * time.Second)
	for {
		_, _, embedded, failed, _, _ := s.VectorCounters()
		if embedded >= 3 {
			t.Logf("embedded=%d failed=%d", embedded, failed)
			break
		}
		require.False(t, time.Now().After(deadline), "timeout waiting for embeddings (embedded=%d failed=%d)",
			embedded, failed)
		time.Sleep(50 * time.Millisecond)
	}

	corpus := librariansrc.NewCorpus(s, "ns", "vecmoved").WithVectorSearch(s)
	// The query is the cooking document's own vocabulary. With a hash embedder that is
	// the only kind of nearness there is, and it is deliberately NOT called semantic:
	// what is under test is that the cosine is computed, carried and attached, not that
	// the embedder understood anything.
	hits, err := corpus.Search(ctx, "chocolate cake flour sugar cocoa butter", 10)
	require.NoError(t, err)
	require.NotEmpty(t, hits, "the fused search returned nothing at all")

	var target *librarian.Hit
	for i := range hits {
		t.Logf("  hit %d: path=%s match=%q similarity=%v lexical=%v",
			i+1, hits[i].Path, hits[i].Match, fmtPtr(hits[i].Similarity), fmtPtr(hits[i].Lexical))
		if hits[i].Path == "cooking.md" {
			target = &hits[i]
		}
	}
	require.NotNil(t, target, "the document whose own words were queried was not retrieved at all")
	require.NotEmpty(t, target.Match,
		"the row said which retrieval found this document and the adapter did not carry it")
	require.NotNil(t, target.Similarity,
		"the document has a stored vector and the query was compared to it, so the cosine is a fact "+
			"the path computed; a nil here is the adapter dropping it")
	require.Contains(t, []string{"semantic", "both", "exact", "lexical", "lexical_semantic"}, target.Match,
		"Match is one of the five names search.Match defines")
}

// fmtPtr renders an optional float for a log line without asserting anything about it.
func fmtPtr(p *float64) any {
	if p == nil {
		return "nil"
	}
	return *p
}
