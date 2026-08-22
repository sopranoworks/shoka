package librariansrc

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAnswerer is a searcher that ANSWERS, which is the only kind this adapter has:
// it hands back a whole storage.HybridSearchResult, exactly as the path does.
//
// It replaced a fake that returned a semantic HALF, for which the adapter used to run
// the lexical half and merge the two itself. That merge is gone, so a fake of a half
// has nothing to be a half OF — and a test injecting one would be exercising a route no
// deployment ever took.
type fakeAnswerer struct {
	res       storage.HybridSearchResult
	err       error
	calls     int
	gotLimit  int
	gotPlaces int
	gotServed []string
}

func (f *fakeAnswerer) SearchFilesForAnswer(_ context.Context, _, _, _, _ string, limit int, _, _ string, places int, alreadyRead []string) (storage.HybridSearchResult, error) {
	f.calls++
	f.gotLimit = limit
	f.gotPlaces, f.gotServed = places, alreadyRead
	return f.res, f.err
}

// answered is a path's answer, as the rows it holds. The rows are given in the order the
// path ranked them, because that IS the answer's order and the adapter must not have one
// of its own.
func answered(ms ...storage.SearchMatch) storage.HybridSearchResult {
	return storage.HybridSearchResult{Answer: storage.Answer{Matches: ms}}
}

func TestSearch_WithoutVector_FulltextOnly(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "readme.md", "hello world from the readme file")
	if !s.WaitForWAL(10 * time.Second) {
		t.Fatal("WAL drain")
	}

	corpus := NewCorpus(s, "ns", "proj")
	// No vector searcher attached

	hits, err := corpus.Search(context.Background(), "hello world", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "readme.md", hits[0].Path)
}

// TestSearch_ReadsWhatThePathAnswered: with a searcher attached, ONE call answers the
// whole search and every row of it reaches the librarian. There is no second half run
// here and nothing to merge — a document no substring walk could have found reaches the
// model because the ANSWER holds it, not because this adapter put it there.
//
// The dedup this test's predecessor also covered (a file found by both halves appearing
// once) is the gate's and is pinned where the merge happens:
// internal/storage/search/exact_test.go's TestThenIsTheGatesOwnMerge.
func TestSearch_ReadsWhatThePathAnswered(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "a.md", "hello world exact match")
	write(t, s, "ns", "proj", "b.md", "totally different content no keyword overlap")
	if !s.WaitForWAL(10 * time.Second) {
		t.Fatal("WAL drain")
	}

	hs := &fakeAnswerer{res: answered(
		storage.SearchMatch{Path: "b.md", Match: "semantic", Similarity: sim(0.85), Snippet: "no overlap"},
		storage.SearchMatch{Path: "a.md", Match: "both", Similarity: sim(0.70), Snippet: "hello world exact match"},
	)}

	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)
	hits, err := corpus.Search(context.Background(), "hello world", 10)
	require.NoError(t, err)
	assert.Equal(t, 1, hs.calls, "one call answers the search")

	assert.Equal(t, []string{"b.md", "a.md"}, paths(hits),
		"the answer's order is the answer's; nothing here re-ranks it")
}

// TestSearch_ADegradedAnswerIsStillAnAnswer: the semantic backend being unavailable
// must not make the librarian's search fail or return nothing. The path degrades rather
// than failing — the answer is the exact and term matches, with Degraded set — and this
// adapter reads it like any other answer.
//
// Its predecessor asserted the same guarantee against the deleted route, where an
// unavailable vector searcher was caught here and the lexical half returned alone. The
// guarantee is the path's now, and this is what it looks like from the reader's side.
func TestSearch_ADegradedAnswerIsStillAnAnswer(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "x.md", "findable content here")
	if !s.WaitForWAL(10 * time.Second) {
		t.Fatal("WAL drain")
	}

	hs := &fakeAnswerer{res: storage.HybridSearchResult{
		Answer: storage.Answer{
			Matches: []storage.SearchMatch{{Path: "x.md", Match: "exact", Snippet: "findable content here"}},
			Terms:   storage.TermCoverage{Present: []string{"findable"}, Known: true},
		},
		Degraded: true,
		Notice:   "Semantic search backend is unavailable; returning exact and term matches only.",
	}}

	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)
	hits, err := corpus.Search(context.Background(), "findable content", 10)
	require.NoError(t, err, "a degraded search must not propagate as a failure")
	require.Len(t, hits, 1)
	assert.Equal(t, "x.md", hits[0].Path)
	assert.False(t, corpus.CoverageOfLastSearch().Known,
		"a degraded search reports UNKNOWN coverage whatever its answer's Terms say — "+
			"the refusal must never fire on a measurement the degradation invalidated")
}

// TestSearch_ResultLimit: the librarian's own bound, which is the one thing this adapter
// still applies to an answer — it has a context window to fit and the path does not.
// TestSearch_ResultLimit is now about where the limit is APPLIED, which is the door.
func TestSearch_ResultLimit(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	for i := 0; i < 5; i++ {
		write(t, s, "ns", "proj", fmt.Sprintf("file%d.md", i), "common keyword")
	}
	if !s.WaitForWAL(10 * time.Second) {
		t.Fatal("WAL drain")
	}

	rows := make([]storage.SearchMatch, 0, 5)
	for i := 0; i < 5; i++ {
		rows = append(rows, storage.SearchMatch{
			Path: fmt.Sprintf("file%d.md", i), Match: "exact", Snippet: "common keyword",
		})
	}
	hs := &fakeAnswerer{res: answered(rows...)}

	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)
	hits, err := corpus.Search(context.Background(), "common keyword", 3)
	require.NoError(t, err)
	// The limit is the PATH's to apply — it is part of the question
	// (search.Q.BoundingTheAnswer) — so what this asserts is that it arrives there
	// unchanged and that the adapter hands back what came out. A fake door that answers
	// five rows to a limit of three is a door that ignored its instruction, and the
	// adapter repairing that would be the adapter deciding what an answer offers.
	assert.Equal(t, 3, hs.gotLimit, "the caller's limit reaches the path unchanged")
	assert.Len(t, hits, len(hs.res.Matches), "and the adapter returns what the path answered")
}

// TestSearch_SemanticMatch_Integration tests with a REAL embedding service: the
// one the deployment configures under librarian.classifier, read from the
// server's own config file. It named LM Studio's
// `text-embedding-nomic-embed-text-v1.5` at localhost:1234 until 2026-08-20 — a
// backend this deployment does not run, which meant the test had been skipping
// silently for as long as the environment has used ollama.
//
// # It is on the ladder (2026-08-21)
//
// It had EIGHT t.Skipf preconditions and not one of them was a declared opt-out:
// an unresolvable config, no embedding model, no endpoint, no credential, an
// unreadable endpoint, a non-resident model, a constructor error, and an embedder
// that did not answer. Any one of them and the test reported nothing — beside
// passes, in a green run, indistinguishable from a confirmation. The other five
// live tests in this package were converted on 2026-08-20; this was the one left,
// and the gap it left is the whole of semantic search: whether the deployment's
// embedder makes a document reachable from a query sharing none of its words.
//
// The preconditions now route through livegate. A missing one FAILS, naming what
// was missing and what consequently went unchecked; an operator who declares
// SHOKA_GATE_ALLOW_SKIP=1 in the invocation gets a skip that still says what it did
// not check. Nothing here sets that variable.
//
// # Two rungs are failures rather than unmet preconditions
//
// A constructor that errors and an embedder that does not answer are reached only
// AFTER the endpoint was found reachable and the model found resident. They are not
// preconditions the run lacked; they are the subject failing, which is what a live
// gate exists to find. They fail outright, and an opt-out does not rescue them —
// the same distinction pkg/librarian's wire-capture gate draws when a backend goes
// away mid-call.
//
// Residency is read before any embedding and is never satisfied by one: a gate that
// loads a model has evicted whatever the deployment was serving.
func TestSearch_SemanticMatch_Integration(t *testing.T) {
	const unchecked = "that the deployment's configured embedder makes a semantically related " +
		"document reachable from a query that shares none of its words — the whole path from " +
		"the embedding call through the vector index to the librarian's corpus adapter"

	backend, cerr := livecfg.Resolve()
	if cerr != nil {
		livegate.Unmet(t, fmt.Sprintf("no configured librarian backend (%v)", cerr), unchecked)
	}
	emb := backend.Classifier
	if emb.Model == "" {
		livegate.Unmet(t, fmt.Sprintf("%s configures no classifier embedding_model", backend.Source), unchecked)
	}
	if strings.TrimSpace(emb.BaseURL) == "" {
		livegate.Unmet(t, fmt.Sprintf(
			"%s configures no endpoint for the embedder, so provider %q would be called at ITS OWN "+
				"hosted endpoint; this gate calls local endpoints only, and issued no request",
			backend.Source, emb.Provider), unchecked)
	}
	if present, names := (livecfg.Backend{Provider: emb.Provider}).KeyPresent(); !present {
		livegate.Unmet(t, fmt.Sprintf(
			"no credential in the environment for provider %q (the SDK reads %s; Shoka never handles "+
				"a key, so the environment IS the key's configuration)",
			emb.Provider, strings.Join(names, " or ")), unchecked)
	}

	ctx := context.Background()
	loaded, known, perr := livecfg.Resident(ctx, emb.BaseURL, emb.Model)
	if perr != nil {
		livegate.Unmet(t, fmt.Sprintf(
			"residency at %s could not be read: %v — so whether a run would LOAD the deployment's "+
				"embedder is unknown, and a gate must not find that out by loading one",
			livecfg.Origin(emb.BaseURL), perr), unchecked)
	}
	if known && !loaded {
		livegate.Unmet(t, fmt.Sprintf(
			"the configured embedder %q is not resident at %s (it holds %v); a gate must not be the "+
				"thing that loads a model — a run of it must not evict what the deployment is serving",
			emb.Model, livecfg.Origin(emb.BaseURL), livecfg.ResidentNames(ctx, emb.BaseURL)), unchecked)
	}

	embedCfg := llm.LLMConfig{
		Provider: emb.Provider,
		BaseURL:  emb.BaseURL,
		Model:    emb.Model,
	}
	// Past this line every precondition held. What follows is the subject, and the
	// subject failing is a FAILING GATE — not a run that could not happen.
	embedder, err := llm.NewEmbedder(embedCfg)
	if err != nil {
		t.Fatalf("LIVE GATE FAIL: the configured embedder (provider=%q model=%q from %s) could not "+
			"be constructed: %v", emb.Provider, emb.Model, backend.Source, err)
	}
	if _, embedErr := embedder.Embed(ctx, "test"); embedErr != nil {
		t.Fatalf("LIVE GATE FAIL: the configured embedder %q at %s was reachable and resident and "+
			"then did not answer a one-word embedding: %v — the classifier cannot work without it",
			emb.Model, livecfg.Origin(emb.BaseURL), embedErr)
	}

	// Set up storage with vector config
	s := newStore(t)
	project(t, s, "ns", "proj")

	// Write documents with specific semantic content
	write(t, s, "ns", "proj", "cooking.md", "Recipe for chocolate cake: mix flour, sugar, cocoa, eggs, and butter. Bake at 350F for 30 minutes.")
	write(t, s, "ns", "proj", "programming.md", "Go's goroutines provide lightweight concurrency. Use channels for communication between goroutines.")
	write(t, s, "ns", "proj", "gardening.md", "Plant tomatoes in spring after the last frost. Water regularly and provide full sunlight.")
	if !s.WaitForWAL(10 * time.Second) {
		t.Fatal("WAL drain")
	}

	// Configure vector index and embed all files
	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: embedder,
		Model:    emb.Model,
	})
	s.StartVectorWorker(ctx, 0)

	// Write again to trigger vectorization (the first writes happened before config)
	write(t, s, "ns", "proj", "cooking.md", "Recipe for chocolate cake: mix flour, sugar, cocoa, eggs, and butter. Bake at 350F for 30 minutes.")
	write(t, s, "ns", "proj", "programming.md", "Go's goroutines provide lightweight concurrency. Use channels for communication between goroutines.")
	write(t, s, "ns", "proj", "gardening.md", "Plant tomatoes in spring after the last frost. Water regularly and provide full sunlight.")

	// Wait for embeddings to complete
	deadline := time.After(30 * time.Second)
	for {
		_, _, embedded, _, _, _ := s.VectorCounters()
		if embedded >= 3 {
			break
		}
		select {
		case <-deadline:
			_, _, emb, fail, _, _ := s.VectorCounters()
			t.Fatalf("timeout waiting for embeddings: embedded=%d failed=%d", emb, fail)
		default:
			time.Sleep(100 * time.Millisecond)
		}
	}

	// Now search with semantic query (different words than document content)
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(s)

	// "How to bake a dessert" should find cooking.md even though "dessert" and
	// "bake" (as used here) don't appear as exact substrings in the same phrase
	hits, err := corpus.Search(ctx, "how to bake a dessert", 10)
	require.NoError(t, err)

	// Vector search should find cooking.md as semantically relevant
	foundCooking := false
	for _, h := range hits {
		if h.Path == "cooking.md" {
			foundCooking = true
			break
		}
	}
	assert.True(t, foundCooking, "semantic search should find cooking.md for dessert query; hits: %+v", hits)
}
