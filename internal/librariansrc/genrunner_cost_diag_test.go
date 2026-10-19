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

// The build-once runner against a live backend (2026-08-09).
//
// Two harnesses, both INERT unless their env var is set, both building their own corpus in
// a temp directory and touching nothing that exists. Neither loads, unloads or pulls a
// model.
//
//  1. TestGenVectorCacheLive — §2.2 and §2.3. The same corpus indexed twice against the
//     REAL embedder, once cold and once with the cache warm, comparing what a search
//     returns: same paths, same scores, same spans, same order. Byte-identical, not within
//     a tolerance. Reports the hit rate and the time saved.
//
//     SHOKA_GENCACHE=1 go test ./internal/librariansrc/ -run TestGenVectorCacheLive \
//       -v -count=1 -timeout 60m
//
//  2. TestGenMatrixCostLive — §4.4. A 40-question × 3-trial run over 1000 documents through
//     the build-once runner, with the wall clock split into generate, write, index and
//     inference, against the arithmetic it replaces.
//
//     SHOKA_GENMATRIX=1 go test ./internal/librariansrc/ -run TestGenMatrixCostLive \
//       -v -count=1 -timeout 600m

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// genIndexOnce writes a corpus into a fresh store and indexes it with the given embedder,
// returning the store and the index wall time.
func genIndexOnce(t *testing.T, corpus *libbench.GenCorpus, e llm.Embedder, model, identity string) (*storage.FSGitStorage, time.Duration) {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	const ns, proj = "gencache", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk), "WAL drain timed out")

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	t.Cleanup(cancel)
	start := time.Now()
	s.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder: e, Model: model, Provider: "openai",
		BaseURL: embreakEnv("SHOKA_GENCACHE_BASE", diagBase()),
	})
	if setter, ok := e.(*libbench.CachingEmbedder); ok && identity == "" {
		setter.SetIdentity(s.VectorStatus().ModelIdentity)
	}
	s.StartVectorWorker(ctx, 0)

	// One wait, asking the store (WaitVectorReady, 9b0fbc1d): the per-project flag the
	// sweep sets when this project's index is built, woken by its broadcast — no search,
	// no interval, nothing sent. The two loops this replaced polled the counter and then
	// ran a hybrid search every 200ms until it stopped reporting Degraded; that door
	// embeds the query, so the second one could have sent 13,500 embedding requests
	// (45min / 200ms) into the endpoint this build has just saturated. The bound is the
	// deadline this function already has.
	deadline := time.Now().Add(45 * time.Minute)
	wctx, wcancel := context.WithDeadline(ctx, deadline)
	defer wcancel()
	_, readyErr := s.WaitVectorReady(wctx, ns, proj)
	require.NoError(t, readyErr)
	return s, time.Since(start)
}

func TestGenVectorCacheLive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenVectorCacheLive")()
	if os.Getenv("SHOKA_GENCACHE") == "" {
		t.Skip("SHOKA_GENCACHE unset — live vector-cache check, not part of the gate")
	}
	spec := libbench.DefaultSpec()
	spec.Documents = 120
	spec.Questions = 4
	if v := os.Getenv("SHOKA_GENCACHE_DOCS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		spec.Documents = n
		spec.Questions = max(2, n/25)
	}
	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)
	t.Logf("corpus seed %016x — %d documents", corpus.Seed, len(corpus.Docs))

	base := embreakEnv("SHOKA_GENCACHE_BASE", diagBase())
	model := embreakEnv("SHOKA_GENCACHE_EMBED", diagEmbed())
	real, rerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: base, Model: model})
	require.NoError(t, rerr)

	cache := libbench.NewVectorCache()

	cold := libbench.NewCachingEmbedder(real, cache)
	coldStore, coldWall := genIndexOnce(t, corpus, cold, model, "")
	coldHits, coldMisses, entries := cache.Stat()
	t.Logf("COLD    %.1fs — %d computed, %d served, %d vectors held",
		coldWall.Seconds(), coldMisses, coldHits, entries)

	warm := libbench.NewCachingEmbedder(real, cache)
	warmStore, warmWall := genIndexOnce(t, corpus, warm, model, "")
	hits2, misses2, _ := cache.Stat()
	t.Logf("WARM    %.1fs — %d computed, %d served (hit rate %.1f%% on this pass)",
		warmWall.Seconds(), misses2-coldMisses, hits2-coldHits,
		100*float64(hits2-coldHits)/float64((hits2-coldHits)+(misses2-coldMisses)))
	t.Logf("SAVED   %.1fs (%.1f%%)", (coldWall - warmWall).Seconds(),
		100*(coldWall-warmWall).Seconds()/coldWall.Seconds())

	// The index the cache built must be the index the backend built: same paths, same
	// scores, same spans, same order.
	ctx := context.Background()
	queries := []string{"readiness probe", corpus.Lexicon.Topics[0].Subject}
	for _, q := range corpus.Questions {
		queries = append(queries, q.Text)
	}
	for _, q := range queries {
		want, werr := coldStore.VectorSearch(ctx, "gencache", "corpus", q, 10)
		require.NoError(t, werr)
		got, gerr := warmStore.VectorSearch(ctx, "gencache", "corpus", q, 10)
		require.NoError(t, gerr)
		require.Equal(t, want, got,
			"query %q: the cached index must return the same results, scores, spans and order", q)
	}
	t.Logf("SEARCH  %d queries identical between the computed and the cached index", len(queries))

	// And the times the generator chose are what the librarian reads, live.
	assert.NotEmpty(t, corpus.SameSecondGroups(), "the corpus must contain a same-second group")
}

func TestGenMatrixCostLive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenMatrixCostLive")()
	if os.Getenv("SHOKA_GENMATRIX") == "" {
		t.Skip("SHOKA_GENMATRIX unset — live matrix cost measurement, not part of the gate")
	}
	spec := libbench.DefaultSpec()
	if v := os.Getenv("SHOKA_GENMATRIX_DOCS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		spec.Documents = n
		spec.Questions = max(2, n/25)
	}
	trials := 3
	if v := os.Getenv("SHOKA_GENMATRIX_TRIALS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		trials = n
	}
	// A pinned seed, so the SAME corpus can be run before and after a change. Without it a
	// before/after comparison is two different corpora and the difference is unattributable.
	// It is not a fixed seed in the sense the generator warns about: nothing is tuned to it,
	// and a fix is required to hold across several of them.
	if v := os.Getenv("SHOKA_GENMATRIX_SEED"); v != "" {
		n, err := strconv.ParseUint(v, 0, 64)
		require.NoError(t, err)
		spec.Seed = n
	}

	cfg := defaultBenchConfig(t)
	cfg.Vector = true
	cfg.EmbedModel = embreakEnv("SHOKA_GENMATRIX_EMBED", diagEmbed())
	if os.Getenv("OPENAI_API_KEY") == "" {
		diagKey(t)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 9*time.Hour)
	defer cancel()

	done := 0
	rep, err := libbench.RunGenerated(ctx, cfg, spec, trials, libbench.GenRunOptions{
		Cache:      libbench.NewVectorCache(),
		AskTimeout: 15 * time.Minute,
		Progress: func(row libbench.GenRow) {
			done++
			// The error is logged because an EXCLUDED row is neither right nor wrong, and a
			// run that reports "excluded 1" without naming the failure leaves the one row
			// that behaved differently from the other 119 unexplained.
			t.Logf("  [%3d] trial %d %s answerable=%v correct=%v %dms%s",
				done, row.Trial, row.QuestionID, row.Answerable, row.Correct, row.WallMS,
				excludedNote(row))
		},
	})
	require.NoError(t, err)

	t.Logf("SEED    %016x", rep.Seed)
	t.Logf("CORPUS  %d documents, %d questions, %d trials -> %d rows",
		rep.Documents, rep.Questions, rep.Trials, len(rep.Rows))
	t.Logf("BUILDS  %d, INDEX PASSES %d, documents written %d, embeddings computed %d",
		rep.Builds, rep.IndexPasses, rep.DocumentsWritten, rep.EmbedComputed)
	t.Logf("WALL    generate %.2fs, write %.1fs, index %.1fs, inference %.1fs, total %.1fs",
		rep.GenerateWall.Seconds(), rep.WriteWall.Seconds(), rep.IndexWall.Seconds(),
		rep.InferWall.Seconds(), rep.TotalWall.Seconds())

	// What the same matrix would have cost with a per-trial rebuild: the build and index
	// once per row instead of once per run.
	perBuild := rep.WriteWall + rep.IndexWall + rep.GenerateWall
	wouldHave := perBuild*time.Duration(len(rep.Rows)) + rep.InferWall
	t.Logf("REPLACES %.1fs (%.1fh) — one build+index per row (%d rows x %.1fs) plus the same inference",
		wouldHave.Seconds(), wouldHave.Hours(), len(rep.Rows), perBuild.Seconds())
	t.Logf("SAVED   %.1fh", (wouldHave - rep.TotalWall).Hours())

	// The RECORDING, written before anything is summarised. Manifest plus answers is
	// everything a grading rule needs, so a run can be re-graded offline instead of repeated
	// — which is the only honest way to compare two rubrics on the same answers.
	if out := os.Getenv("SHOKA_GENMATRIX_OUT"); out != "" {
		blob, mErr := json.MarshalIndent(rep, "", "  ")
		require.NoError(t, mErr)
		require.NoError(t, os.WriteFile(out, blob, 0o600))
		t.Logf("RECORDED %s (%d bytes, %d rows, %d manifest entries)",
			out, len(blob), len(rep.Rows), len(rep.Manifest))
	}

	ac, at, dec, nf, exc := rep.Summary()
	t.Logf("GRADES  answerable %d/%d, not-found declined %d/%d, excluded %d", ac, at, dec, nf, exc)

	// §2.1 and §2.3: the census of the ONE corpus, and the same rows read by every
	// condition it carries. No second corpus and no second index pass exists for any of
	// these; the assertions below are that there was exactly one of each.
	for axis, vals := range rep.Conditions {
		t.Logf("COND    %-16s %v", axis, vals)
	}
	for _, line := range rep.SliceAll() {
		t.Logf("SLICE   %s", line)
	}

	require.Equal(t, 1, rep.Builds)
	require.Equal(t, 1, rep.IndexPasses)
	require.Equal(t, rep.Documents, rep.DocumentsWritten)
	require.Equal(t, rep.Questions*trials, len(rep.Rows))
}

// excludedNote names the failure on a row that was excluded, and says nothing at all on the
// rows that were not.
func excludedNote(row libbench.GenRow) string {
	if !row.Excluded {
		return ""
	}
	return " EXCLUDED: " + row.Error
}
