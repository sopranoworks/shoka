package librariansrc

// TestCorpusRecordsTheDegradeCauseOfItsOwnSearch is open.md item CK: a fused route that
// degraded to the term derivation carried no cause anywhere a reader could see —
// HybridSearchResult had no field for it, and the corpus discarded its own "corpus search"
// log line wherever a real logger was not installed (item CM's other half, proved at the
// libbench trial level separately). Proved here at the seam CK's own closing line names:
// storage.HybridSearchResult carries the cause, and Corpus.hybridSearch notes it exactly
// the way it already notes truncation, spread and unindexed.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// questionFailingEmbedder answers every document normally (a real hash-based vector, so
// indexing succeeds and the vector build completes) but refuses one specific text — the
// query this test is about to ask — so the QUERY's own embedding fails at search time
// without the corpus ever failing to build. gateTFEmbedder-shaped, not reused from it: that
// one is in package librariansrc_test (the external package), which this file cannot import
// without the cycle rerank_and_vector_movedgate_test.go's own header explains.
type questionFailingEmbedder struct {
	refuse string
	err    error
	dims   int
}

func (e questionFailingEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	if text == e.refuse {
		return nil, e.err
	}
	vec := make([]float64, e.dims)
	for i := range vec {
		if i < len(text) {
			vec[i] = float64(text[i]) / 255.0
		}
	}
	return vector.New(vec)
}

func TestCorpusRecordsTheDegradeCauseOfItsOwnSearch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorpusRecordsTheDegradeCauseOfItsOwnSearch")()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "degrade"))

	for path, content := range map[string]string{
		"cooking.md":     "Recipe for chocolate cake: mix flour, sugar, cocoa, eggs, and butter.",
		"programming.md": "Go's goroutines provide lightweight concurrency and channels.",
	} {
		_, werr := s.WriteFileVersioned("ns", "degrade", path, content, "")
		require.NoError(t, werr, path)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))

	const query = "chocolate cake flour sugar cocoa butter"
	cause := errors.New("dial tcp 127.0.0.1:1: connect: connection refused")
	e := questionFailingEmbedder{refuse: query, err: cause, dims: 8}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: "question-failing"})
	ctx := context.Background()
	storagetest.StartVectorWorker(t, s, 0)

	deadline := time.Now().Add(30 * time.Second)
	for {
		_, _, embedded, failed, _, _ := s.VectorCounters()
		if embedded+failed >= 2 {
			require.Zero(t, failed, "the documents must index cleanly; only the QUERY should fail")
			break
		}
		require.False(t, time.Now().After(deadline), "timed out waiting for the corpus to index")
		// DERIVED: a poll interval, not a measurement: the 30s deadline above is the hang bound and this only sets how
		// often the hermetic two-document index is re-read for its counters.
		time.Sleep(20 * time.Millisecond)
	}

	corpus := NewCorpus(s, "ns", "degrade").WithVectorSearch(s)
	hits, serr := corpus.Search(ctx, query, 10)
	require.NoError(t, serr, "a degraded search is still a search, not an error")
	require.NotEmpty(t, hits, "the term half must still find the documents by their own words")

	degraded, notice, gotCause := corpus.DegradedLastSearch()
	require.True(t, degraded, "the query's own embedding failed; the search must record itself degraded")
	require.NotEmpty(t, notice, "a degraded search must carry a reader-facing notice")
	require.Error(t, gotCause, "the corpus must carry the derivation's own cause, not just that it degraded")
	require.Contains(t, gotCause.Error(), cause.Error(),
		"the recorded cause must be the embedder's own error, not a generic one")

	// A second search that does NOT touch the refused text finds no degrade at all —
	// proving this is per-search state, not stuck on from the first failure.
	_, serr = corpus.Search(ctx, "goroutines channels concurrency", 10)
	require.NoError(t, serr)
	degradedAgain, _, causeAgain := corpus.DegradedLastSearch()
	require.False(t, degradedAgain, "a search whose own embedding succeeded must not read as degraded")
	require.NoError(t, causeAgain, "an undegraded search must carry no cause")
}
