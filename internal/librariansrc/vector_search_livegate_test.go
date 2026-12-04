package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, because that is the only thing about a live model
// this repository gets to bound. One model round trip is capped by `librarian.request_timeout`,
// which resolves to pkg/librarian/livecfg's DefaultRequestTimeout — 90 s, itself derived
// from how long the CALLER waits and not from how fast a model is. A row's budget is
// therefore counted in ceilings: at 300 s it is three and a third of them, at 600 s six and
// two thirds, at 900 s ten. A row that has spent that many consecutive full ceilings is not
// a slow model, it is one that has stopped answering — and a gate's budget is never raised
// to find out which.
//

// TestSearch_SemanticMatch_Integration, here rather than in vector_search_test.go.
//
// # Why it moved packages, which is the only thing about it that changed
//
// Its ladder head had to come off `livecfg` — the deployment's config file, which
// a test must not read — and onto the repository's own test
// configuration, `testdata/embedder.yaml`. That reader is `testconfig_test.go`, and it
// CANNOT live in `package librariansrc`: it uses `libbench.LoadConfigs`, and `libbench`
// imports `librariansrc`, so an in-package test file importing it is an import cycle. The
// external test package is where Go puts exactly this, and it is where the fused-route
// reach gate already is.
//
// So the gate came to the reader rather than the reader being written twice. Nothing else
// moved: the same three documents, the same query sharing none of the answer's words, the
// same assertion. The three helpers it used from `corpus_test.go` (`newStore`, `write`,
// `project`) are in `package librariansrc` and are not reachable from here either; they are
// four lines each over `storage`'s exported API, and they are inlined below rather than
// duplicated under their old names, so nothing here can drift from them unnoticed.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestSearch_SemanticMatch_Integration tests with a REAL embedding service: the one the
// REPOSITORY'S TEST CONFIGURATION names, read by `testEmbedderBackend`.
//
// It now reads `testdata/embedder.yaml`,
// through the same ladder the fused-route reach gate walks.
//
// # It is on the ladder
//
// It has preconditions: a resolvable config, an embedding model, an endpoint, a
// credential, a readable endpoint, a resident model, a working constructor, and an
// embedder that answers. A silent skip on any one of them would report nothing — beside
// passes, in a green run, indistinguishable from a confirmation — and leave unchecked the
// whole of semantic search: whether the deployment's embedder makes a document reachable
// from a query sharing none of its words.
//
// The preconditions route through livegate. A missing one FAILS, naming what was missing
// and what consequently went unchecked; an operator who declares SHOKA_GATE_ALLOW_SKIP=1 in
// the invocation gets a skip that still says what it did not check. Nothing here sets that
// variable.
//
// # Two rungs are failures rather than unmet preconditions
//
// A constructor that errors and an embedder that does not answer are reached only AFTER the
// endpoint was found reachable and the model found resident. They are not preconditions the
// run lacked; they are the subject failing, which is what a live gate exists to find. They
// fail outright, and an opt-out does not rescue them — the same distinction pkg/librarian's
// wire-capture gate draws when a backend goes away mid-call.
//
// Residency is read before any embedding and is never satisfied by one: a gate that loads a
// model has evicted whatever the deployment was serving.
func TestSearch_SemanticMatch_Integration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_SemanticMatch_Integration")()
	const unchecked = "that the configured embedder makes a semantically related document " +
		"reachable from a query that shares none of its words — the whole path from the " +
		"embedding call through the vector index to the librarian's corpus adapter"

	// This row's subject IS one embedder's geometry: whether "how to bake a dessert"
	// reaches a chocolate-cake recipe is a fact about the model that embedded it, and the
	// fixture was chosen against the one the registry names. Asked of a different
	// embedder, a red here would say only "these three documents are not arranged that way
	// under this model", which is true, is not a defect, and cannot be told apart from
	// one. So it is a rung (calibration_test.go), not an assertion.
	st := requireCalibrated(t, libbench.RoleEmbedder, unchecked)

	bcfg, source := testEmbedderBackend(t, unchecked)

	ctx := context.Background()

	// Past this line every precondition held. What follows is the subject, and the subject
	// failing is a FAILING GATE — not a run that could not happen.
	embedder, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: bcfg.EmbedderProvider(),
		BaseURL:  bcfg.EmbedderBaseURL(),
		Model:    bcfg.EmbedModel,
	})
	if err != nil {
		t.Fatalf("LIVE GATE FAIL: the embedder %s names (provider=%q model=%q) could not be "+
			"constructed: %v", source, bcfg.Provider, bcfg.EmbedModel, err)
	}
	if _, embedErr := embedder.Embed(ctx, "test"); embedErr != nil {
		t.Fatalf("LIVE GATE FAIL: the embedder %q at %s cleared every rung this ladder could "+
			"evaluate (a listener answered the dial; residency is not read) and then did "+
			"not answer a one-word embedding: %v — the embedding role cannot work without it",
			bcfg.EmbedModel, livecfg.Origin(bcfg.BaseURL), embedErr)
	}

	s, serr := storage.NewFSGitStorage(t.TempDir())
	if serr != nil {
		t.Fatalf("NewFSGitStorage: %v", serr)
	}
	t.Cleanup(func() { _ = s.Close() })
	if perr := s.CreateProject("ns", "proj"); perr != nil {
		t.Fatalf("CreateProject: %v", perr)
	}

	docs := map[string]string{
		"cooking.md":     "Recipe for chocolate cake: mix flour, sugar, cocoa, eggs, and butter. Bake at 350F for 30 minutes.",
		"programming.md": "Go's goroutines provide lightweight concurrency. Use channels for communication between goroutines.",
		"gardening.md":   "Plant tomatoes in spring after the last frost. Water regularly and provide full sunlight.",
	}
	writeAll := func() {
		t.Helper()
		for path, content := range docs {
			if _, werr := s.WriteFileVersioned("ns", "proj", path, content, ""); werr != nil {
				t.Fatalf("write %s: %v", path, werr)
			}
		}
	}

	writeAll()
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}

	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: bcfg.EmbedModel})
	storagetest.StartVectorWorker(t, s, 0)

	// Write again to trigger vectorization (the first writes happened before config).
	writeAll()

	deadline := time.After(30 * time.Second)
	for {
		_, _, embedded, _, _, _ := s.VectorCounters()
		if embedded >= int64(len(docs)) {
			break
		}
		select {
		case <-deadline:
			_, _, done, fail, _, _ := s.VectorCounters()
			t.Fatalf("timeout waiting for embeddings: embedded=%d failed=%d", done, fail)
		default:
			time.Sleep(100 * time.Millisecond)
		}
	}

	corpus := librariansrc.NewCorpus(s, "ns", "proj").WithVectorSearch(s)

	// "How to bake a dessert" should find cooking.md even though "dessert" and "bake" (as
	// used here) don't appear as exact substrings in the same phrase.
	hits, err := corpus.Search(ctx, "how to bake a dessert", 10)
	require.NoError(t, err)

	foundCooking := false
	for _, h := range hits {
		if h.Path == "cooking.md" {
			foundCooking = true
			break
		}
	}
	st.Claim(t, libbench.RoleEmbedder, "semantic-reach/cooking.md for the dessert query", foundCooking,
		fmt.Sprintf("semantic search should find cooking.md for dessert query; hits: %+v", hits))
}
