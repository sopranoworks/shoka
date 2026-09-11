package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Is the embedder's bit-stability position-independence, or identical-batch-composition?
// (2026-08-10 directive "embedder stability and diversity", §1)
//
// d6dab38 recorded 1636 embedding hashes identical across processes while the chat model
// flipped and the judge's scores moved with the position of a pair in its request. But
// Shoka sends every corpus in the SAME batch compositions every run (chunks per file, 16
// per request, deterministic order) — so the recorded stability is consistent with two
// different properties: a path with no position sensitivity at all, or a path exactly as
// position-sensitive as the judge whose batches simply never vary. This probe separates
// them: the same text alone, at the first, middle and last index of a 16-batch, beside
// two different companion sets, duplicated twice in one batch, sixteen copies in one
// batch, and alone again after unrelated traffic — all through the SHIPPED EmbedBatch
// path, vectors compared bit-for-bit.
//
// INERT unless SHOKA_EMBPOS is set. Needs ollama; run nothing else against it.
//
//	SHOKA_EMBPOS=1 SHOKA_DIAG_DATA=/path/to/copy SHOKA_DIAG_NOVEC=1 \
//	  go test ./internal/librariansrc/ -run TestEmbedderPosition -v -count=1 -timeout 15m

import (
	"context"
	"fmt"
	"math"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

func TestEmbedderPosition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedderPosition")()
	if os.Getenv("SHOKA_EMBPOS") == "" {
		t.Skip("SHOKA_EMBPOS unset — endpoint measurement, not part of the gate")
	}
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()

	// Realistic chunk-sized texts from the corpus the vector index actually embeds.
	s, corpus, _, _ := slotDiagCorpus(t)
	defer s.Close()
	hits, herr := corpus.Search(ctx, slotEnv("SHOKA_CEINDEP_QUERY", "Handler"), 30)
	require.NoError(t, herr)
	require.GreaterOrEqual(t, len(hits), 17, "need a field of companion texts")
	field := make([]string, 0, 32)
	for _, h := range hits {
		field = append(field, landPassage(ctx, corpus, h))
	}
	under := field[0]
	companionsA := field[1:16] // 15 companions -> batch of 16 with `under`
	companionsB := field[16:31]
	t.Logf("text under test: %d bytes; companion sets: %d + %d", len(under), len(companionsA), len(companionsB))

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	batcher, ok := emb.(llm.BatchEmbedder)
	require.True(t, ok, "the shipped embedder implements EmbedBatch")

	maxDiff := func(a, b *vector.EvaluationVector) float64 {
		require.Equal(t, len(a.Values()), len(b.Values()))
		d := 0.0
		for i := range a.Values() {
			d = math.Max(d, math.Abs(a.Values()[i]-b.Values()[i]))
		}
		return d
	}
	batchAt := func(companions []string, idx int) *vector.EvaluationVector {
		docs := make([]string, 0, len(companions)+1)
		docs = append(docs, companions[:idx]...)
		docs = append(docs, under)
		docs = append(docs, companions[idx:]...)
		vs, berr := batcher.EmbedBatch(ctx, docs)
		require.NoError(t, berr)
		return vs[idx]
	}

	// 1. Single input, repeated.
	alone1, err := emb.Embed(ctx, under)
	require.NoError(t, err)
	alone2, err := emb.Embed(ctx, under)
	require.NoError(t, err)
	t.Logf("1. alone x2:                 sha %s / %s  identical=%v", vecSha(alone1), vecSha(alone2), vecSha(alone1) == vecSha(alone2))

	// 2. Position within one companion set (first, middle, last of 16).
	p0 := batchAt(companionsA, 0)
	p7 := batchAt(companionsA, 7)
	p15 := batchAt(companionsA, 15)
	t.Logf("2. batch-16 idx 0/7/15:      sha %s / %s / %s  identical=%v  (maxdiff 0-7 %.3e, 0-15 %.3e)",
		vecSha(p0), vecSha(p7), vecSha(p15), vecSha(p0) == vecSha(p7) && vecSha(p7) == vecSha(p15),
		maxDiff(p0, p7), maxDiff(p0, p15))

	// 3. Different companions entirely.
	q0 := batchAt(companionsB, 0)
	t.Logf("3. other companions idx 0:   sha %s  same-as-2 %v  (maxdiff %.3e)", vecSha(q0), vecSha(q0) == vecSha(p0), maxDiff(q0, p0))

	// 4. Alone vs in a batch — the 2f988cf interchangeability claim, re-measured.
	t.Logf("4. alone vs batch idx 0:     identical=%v  (maxdiff %.3e)", vecSha(alone1) == vecSha(p0), maxDiff(alone1, p0))

	// 5. The same text twice in ONE batch (the judge fails its analogue of this).
	dup := append([]string{under}, companionsA...)
	dup = append(dup, under)
	dv, err := batcher.EmbedBatch(ctx, dup)
	require.NoError(t, err)
	t.Logf("5. same text twice in one batch: idx0 %s idx%d %s  identical=%v  (maxdiff %.3e)",
		vecSha(dv[0]), len(dup)-1, vecSha(dv[len(dup)-1]), vecSha(dv[0]) == vecSha(dv[len(dup)-1]), maxDiff(dv[0], dv[len(dup)-1]))

	// 6. Sixteen copies in one request.
	rep := make([]string, 16)
	for i := range rep {
		rep[i] = under
	}
	rv, err := batcher.EmbedBatch(ctx, rep)
	require.NoError(t, err)
	distinct := map[string]int{}
	for _, v := range rv {
		distinct[vecSha(v)]++
	}
	t.Logf("6. 16 copies, one request:   %d distinct vector(s)", len(distinct))
	for sha, c := range distinct {
		t.Logf("     %s x%d", sha, c)
	}

	// 7. State: alone again after all of the traffic above.
	alone3, err := emb.Embed(ctx, under)
	require.NoError(t, err)
	t.Logf("7. alone after traffic:      sha %s  same-as-1 %v", vecSha(alone3), vecSha(alone3) == vecSha(alone1))

	summary := fmt.Sprintf("position-independent=%v duplicate-consistent=%v alone-vs-batch=%v state-independent=%v",
		vecSha(p0) == vecSha(p7) && vecSha(p7) == vecSha(p15) && vecSha(q0) == vecSha(p0),
		len(distinct) == 1, vecSha(alone1) == vecSha(p0), vecSha(alone3) == vecSha(alone1))
	t.Logf("\nSUMMARY %s", summary)
}
