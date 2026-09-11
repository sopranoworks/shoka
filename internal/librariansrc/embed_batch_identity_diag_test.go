package librariansrc_test

// Is the batched index the same index? (2026-08-09)
//
// The hermetic tests in internal/storage prove the PATH stores exactly what the embedder
// returned, in chunk order, whichever surface it used. What they cannot prove is the other
// half: that a real embedder returns the same vector for a text whether that text arrived
// alone or in an array. Only the backend can answer that, so this asks it.
//
// Two things are checked against a live embedder, on a real generated corpus:
//
//  1. the vectors themselves, compared EXACTLY — not within a tolerance, because "close
//     enough" is how a re-ranked search result gets explained away later;
//  2. the search results, by building the same corpus twice — once through an embedder
//     whose batch surface is hidden, once through the real one — and comparing what a
//     query returns, in order.
//
// INERT unless SHOKA_EMBIDENT is set. It builds its own corpus in a temp directory, and
// never loads, unloads or pulls a model.
//
//	SHOKA_EMBIDENT=1 go test ./internal/librariansrc/ -run TestEmbedBatchIdentity \
//	  -v -count=1 -timeout 60m

import (
	"context"
	"os"
	"strconv"
	"testing"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// singleOnly hides an embedder's batch surface, so the same real backend can be driven
// down the fallback path. Wrapping is the only honest way to compare the two paths: both
// arms then talk to the same model on the same machine at the same time.
type singleOnly struct{ inner llm.Embedder }

func (s singleOnly) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	return s.inner.Embed(ctx, text)
}

func TestEmbedBatchIdentity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBatchIdentity")()
	if os.Getenv("SHOKA_EMBIDENT") == "" {
		t.Skip("SHOKA_EMBIDENT unset — live batch-identity check, not part of the gate")
	}
	spec := libbench.DefaultSpec()
	spec.Documents = 120
	spec.Questions = 4
	if v := os.Getenv("SHOKA_EMBIDENT_DOCS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		spec.Documents = n
		spec.Questions = max(2, n/25)
	}
	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)
	t.Logf("corpus seed %016x — %d documents", corpus.Seed, len(corpus.Docs))

	base := embreakEnv("SHOKA_EMBIDENT_BASE", diagBase())
	model := embreakEnv("SHOKA_EMBIDENT_EMBED", diagEmbed())
	real, rerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: base, Model: model})
	require.NoError(t, rerr)
	batcher, ok := real.(llm.BatchEmbedder)
	require.True(t, ok, "the openai embedder must offer batch embedding")

	ctx := context.Background()

	// --- 1. The vectors, on this corpus's own chunk texts ---------------------------
	var texts []string
	for _, d := range corpus.Docs {
		for _, ch := range chunking.SplitHeadings(d.Text()) {
			for _, w := range chunking.Indexes(ch.Text, 5529) {
				texts = append(texts, ch.Text[w.Off:w.End()])
			}
			if len(texts) >= 64 {
				break
			}
		}
		if len(texts) >= 64 {
			break
		}
	}
	require.GreaterOrEqual(t, len(texts), 32, "need a real sample of chunk texts")

	batched, berr := batcher.EmbedBatch(ctx, texts)
	require.NoError(t, berr)
	require.Len(t, batched, len(texts))
	identical := 0
	for i, text := range texts {
		single, serr := real.Embed(ctx, text)
		require.NoError(t, serr)
		require.Equal(t, single.Width(), batched[i].Width())
		assert.Equal(t, single.Values(), batched[i].Values(),
			"chunk %d (%d bytes) embedded differently in a batch than alone", i, len(text))
		if assert.ObjectsAreEqual(single.Values(), batched[i].Values()) {
			identical++
		}
	}
	t.Logf("VECTORS   %d of %d chunk texts byte-identical between the batched and single paths",
		identical, len(texts))

	// --- 2. The search results, over the same corpus indexed both ways ---------------
	singleWall, singleStore, closeSingle := embreakRun(t, corpus, singleOnly{inner: real}, model)
	defer closeSingle()
	batchWall, batchStore, closeBatch := embreakRun(t, corpus, real, model)
	defer closeBatch()
	t.Logf("INDEX     one-per-request %.1fs, batched %.1fs over %d documents",
		singleWall.Seconds(), batchWall.Seconds(), len(corpus.Docs))

	queries := []string{"readiness probe", "the section that follows"}
	for _, q := range corpus.Questions {
		queries = append(queries, q.Text)
	}
	for _, q := range queries {
		want, werr := singleStore.VectorSearch(ctx, "embreak", "corpus", q, 10)
		require.NoError(t, werr)
		got, gerr := batchStore.VectorSearch(ctx, "embreak", "corpus", q, 10)
		require.NoError(t, gerr)
		require.Equal(t, want, got,
			"query %q must return the same results, in the same order, with the same scores", q)
	}
	t.Logf("SEARCH    %d queries returned identical results in identical order", len(queries))
}
