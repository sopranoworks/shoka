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

// What the generated corpus COSTS (2026-08-09), §2.6 of the build-the-generator directive.
//
// Three numbers an operator needs before pointing a matrix at a 1000-document corpus:
// how long it takes to generate, how much disk it occupies once committed to the store,
// and how long the embedder needs to index it. The first two are cheap; the third is the
// one that decides whether a generated matrix is affordable at all, and it cannot be
// measured without a live embedder.
//
// INERT unless SHOKA_GENCOST is set. It builds its own corpus in a temp directory and
// touches no existing data. It measures the INSTRUMENT, not any mechanism — no librarian
// is asked anything here.
//
//	SHOKA_GENCOST=1 go test ./internal/librariansrc/ -run TestGeneratedCorpusCost \
//	  -v -count=1 -timeout 60m
//
// SHOKA_GENCOST_DOCS overrides the size; SHOKA_GENCOST_NOVEC skips the embedding stage
// (the generation and disk numbers still print, and no backend is contacted).

import (
	"context"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

func TestGeneratedCorpusCost(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGeneratedCorpusCost")()
	if os.Getenv("SHOKA_GENCOST") == "" {
		t.Skip("SHOKA_GENCOST unset — instrument cost measurement, not part of the gate")
	}

	spec := libbench.DefaultSpec()
	if v := os.Getenv("SHOKA_GENCOST_DOCS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		spec.Documents = n
	}

	// 1. Generation.
	genStart := time.Now()
	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)
	genWall := time.Since(genStart)

	st := corpus.Stats()
	t.Logf("seed %016x", corpus.Seed)
	t.Logf("GENERATE   %d documents, %d questions (%d answerable, %d not-found), %d superseded",
		st.Documents, st.Questions, st.Answerable, st.NotFound, st.Superseded)
	t.Logf("           %.3fs wall, %.2f MiB of markdown, %d distinct shapes, mean %.1f lines/doc",
		genWall.Seconds(), float64(st.Bytes)/(1<<20), st.DistinctShapes, st.MeanDocLines)

	// 2. Into the store — a fresh temp FSGitStorage, one commit per write, exactly as a
	// trial builds it.
	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	defer s.Close()
	const ns, proj = "gencost", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))

	writeStart := time.Now()
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk), "WAL drain timed out")
	writeWall := time.Since(writeStart)

	onDisk, err := dirBytes(dir)
	require.NoError(t, err)
	t.Logf("WRITE      %.1fs wall for %d commits (%.0f docs/s), %.2f MiB on disk including git",
		writeWall.Seconds(), len(corpus.Docs),
		float64(len(corpus.Docs))/writeWall.Seconds(), float64(onDisk)/(1<<20))

	if os.Getenv("SHOKA_GENCOST_NOVEC") != "" {
		t.Log("EMBED      skipped (SHOKA_GENCOST_NOVEC)")
		return
	}

	// 3. Embedding. The model must already be resident — this never pulls or loads one.
	base := gencostEnv("SHOKA_GENCOST_BASE", diagBase())
	model := gencostEnv("SHOKA_GENCOST_EMBED", diagEmbed())
	e, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: base, Model: model})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	_, err = e.Embed(ctx, "probe")
	require.NoError(t, err, "the embedder must be up; this test never loads a model")

	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: model})
	embedStart := time.Now()
	storagetest.StartVectorWorker(t, s, 0)

	deadline := time.Now().Add(45 * time.Minute)
	var embedded, failed int64
	for time.Now().Before(deadline) {
		_, _, embedded, failed, _, _ = s.VectorCounters()
		if int(embedded+failed) >= len(corpus.Docs) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	countWall := time.Since(embedStart)

	// The count reaching the target is not the same as the project being READY: the sweep
	// still has its last writes and its prune to do, and that gap is what made an earlier
	// harness record "unmeasurable" for every trial. Ask the store (WaitVectorReady,
	// f097dd4e) rather than searching: the wait this replaced ran a hybrid search every
	// 500ms for ten minutes, and that door embeds the query — 1,200 embedding requests at
	// worst into the endpoint this test has just saturated. The bound is this test's own
	// ctx, which already bounds the counter loop above.
	_, readyErr := s.WaitVectorReady(ctx, ns, proj)
	ready := readyErr == nil
	readyWall := time.Since(embedStart)

	t.Logf("EMBED      %d embedded, %d failed in %.1fs (%.1f docs/s) with %s @ %s",
		embedded, failed, countWall.Seconds(),
		float64(embedded)/countWall.Seconds(), model, base)
	t.Logf("READY      the store reported %s/%s ready after %.1fs (ready=%v, err=%v)",
		ns, proj, readyWall.Seconds(), ready, readyErr)
	t.Logf("TOTAL      %.1fs from Generate() to a searchable %d-document corpus",
		genWall.Seconds()+writeWall.Seconds()+readyWall.Seconds(), len(corpus.Docs))
}

// TestGeneratedCorpusCost_StandIn is open.md item E's arm: the same instrument
// TestGeneratedCorpusCost measures, run to completion with no endpoint at all, the way
// buildtime_diag_test.go's hermetic arm already runs beside its own live one. It is not
// gated on SHOKA_GENCOST — it needs nothing live to run — and it is deliberately a tiny
// corpus: what is under test is that the generate/write/embed/ready pipeline itself
// completes and reports a cost, not what a real embedder's numbers are.
func TestGeneratedCorpusCost_StandIn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGeneratedCorpusCost_StandIn")()

	spec := libbench.DefaultSpec()
	spec.Documents = 8
	spec.Questions = 2

	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)
	require.Len(t, corpus.Docs, spec.Documents)

	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	defer s.Close()
	const ns, proj = "gencost-standin", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk), "WAL drain timed out")

	endpoint := &buildtimeEndpoint{}
	srv := httptest.NewServer(endpoint)
	defer srv.Close()
	e, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: llm.ProviderOpenAI, BaseURL: srv.URL, Model: libbench.HashEmbedderModel,
	})
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: libbench.HashEmbedderModel})
	storagetest.StartVectorWorker(t, s, 0)

	_, readyErr := s.WaitVectorReady(ctx, ns, proj)
	require.NoError(t, readyErr, "the stand-in instrument must reach ready with no endpoint")

	_, _, embedded, failed, _, _ := s.VectorCounters()
	peak, total, texts := endpoint.stat()
	require.EqualValues(t, spec.Documents, embedded, "every generated document must be embedded")
	require.Zero(t, failed)
	t.Logf("STAND-IN   %d documents, %d embed requests (%d texts), peak %d in flight",
		spec.Documents, total, texts, peak)
}

func gencostEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func dirBytes(root string) (int64, error) {
	var total int64
	err := filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			total += info.Size()
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("walk %s: %w", root, err)
	}
	return total, nil
}
