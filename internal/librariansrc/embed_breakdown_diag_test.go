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

// Where do the 808 seconds go? (2026-08-09)
//
// 9cfbdc7 measured embedding a 1000-document corpus at 807.9s — 1.2 docs/s, 830ms each,
// against a 323 MB model — with no breakdown. This harness produces the breakdown before
// anything is changed, because a guess about where the time goes, acted on, produces a
// change nobody can attribute.
//
// It separates the backend from everything else by running the SAME path twice over the
// SAME corpus: once with a null embedder that returns instantly, and once with the real
// one. The difference is the backend; the null run is read + chunk + store + walk. Nothing
// has to be estimated and no internal function has to be reached into.
//
// It then measures the backend directly on the corpus's OWN chunk texts: one request per
// chunk against one request carrying many, and a concurrency sweep. Those two answer
// whether the shape of Shoka's requests is costing anything, or whether the number is the
// backend's.
//
// INERT unless SHOKA_EMBREAK is set. It builds its own corpus in a temp directory and
// touches nothing that exists. It never loads, unloads or pulls a model — the embedder
// must already be resident, and residency is the operator's to check either side.
//
//	SHOKA_EMBREAK=1 go test ./internal/librariansrc/ -run TestEmbedBreakdown \
//	  -v -count=1 -timeout 90m
//
// SHOKA_EMBREAK_DOCS overrides the corpus size; SHOKA_EMBREAK_SEED pins it.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// countingEmbedder wraps an Embedder and records every REQUEST: its wall time, the bytes it
// carried and how many texts were in it. A claim about how many requests were made is then
// evidence rather than a description.
//
// It forwards EmbedBatch when the wrapped embedder has it. That is not a convenience: a
// wrapper exposing only Embed would HIDE the batch surface from the type assertion in the
// indexer, and the harness would then measure the old path while reporting the new one.
type countingEmbedder struct {
	inner llm.Embedder

	mu     sync.Mutex
	walls  []time.Duration
	bytes  []int
	counts []int
	texts  int
	total  time.Duration
}

func (c *countingEmbedder) record(d time.Duration, byteCount, textCount int) {
	c.mu.Lock()
	c.walls = append(c.walls, d)
	c.bytes = append(c.bytes, byteCount)
	c.counts = append(c.counts, textCount)
	c.texts += textCount
	c.total += d
	c.mu.Unlock()
}

func (c *countingEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	start := time.Now()
	v, err := c.inner.Embed(ctx, text)
	c.record(time.Since(start), len(text), 1)
	return v, err
}

func (c *countingEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	b, ok := c.inner.(llm.BatchEmbedder)
	if !ok {
		return nil, fmt.Errorf("wrapped embedder does not batch")
	}
	total := 0
	for _, t := range texts {
		total += len(t)
	}
	start := time.Now()
	v, err := b.EmbedBatch(ctx, texts)
	c.record(time.Since(start), total, len(texts))
	return v, err
}

type embreakStat struct {
	requests int
	texts    int
	total    time.Duration
	walls    []time.Duration
	bytes    []int
	counts   []int
}

func (c *countingEmbedder) stat() embreakStat {
	c.mu.Lock()
	defer c.mu.Unlock()
	return embreakStat{
		requests: len(c.walls),
		texts:    c.texts,
		total:    c.total,
		walls:    append([]time.Duration(nil), c.walls...),
		bytes:    append([]int(nil), c.bytes...),
		counts:   append([]int(nil), c.counts...),
	}
}

// nullEmbedder returns a fixed vector immediately. Running the real path with it isolates
// everything that is NOT the backend: the working-tree walk, the file reads, the chunker
// and the store writes.
type nullEmbedder struct{ dims int }

func (n nullEmbedder) Embed(context.Context, string) (*vector.EvaluationVector, error) {
	return vector.New(make([]float64, n.dims))
}

// embreakRun writes a corpus into a fresh store, indexes it with the given embedder, and
// returns the wall time from "start the worker" to "hybrid search stops reporting
// Degraded" — the same definition 9cfbdc7 used, so the numbers are comparable.
func embreakRun(t *testing.T, corpus *libbench.GenCorpus, e llm.Embedder, model string) (time.Duration, *storage.FSGitStorage, func()) {
	t.Helper()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	const ns, proj = "embreak", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk), "WAL drain timed out")

	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Minute)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: model})
	start := time.Now()
	storagetest.StartVectorWorker(t, s, 0)

	// One wait, asking the store (WaitVectorReady, 9b0fbc1d): the per-project flag the
	// sweep sets when this project's index is built, woken by its broadcast — no search,
	// no interval, nothing sent. The measured quantity is unchanged: this still returns the
	// wall from "start the worker" to "the index is built", which is what the search-based
	// wait was standing in for. The two loops it replaced polled the counter and then ran a
	// hybrid search every 200ms until it stopped reporting Degraded; that door embeds the
	// query, so the second could have sent 22,500 embedding requests (75min / 200ms) into
	// the endpoint this build has just saturated. The bound is the deadline this function
	// already has.
	deadline := time.Now().Add(75 * time.Minute)
	wctx, wcancel := context.WithDeadline(ctx, deadline)
	defer wcancel()
	_, readyErr := s.WaitVectorReady(wctx, ns, proj)
	require.NoError(t, readyErr)
	return time.Since(start), s, func() { cancel(); s.Close() }
}

func TestEmbedBreakdown(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedBreakdown")()
	if os.Getenv("SHOKA_EMBREAK") == "" {
		t.Skip("SHOKA_EMBREAK unset — embedding-path breakdown, not part of the gate")
	}
	spec := libbench.DefaultSpec()
	if v := os.Getenv("SHOKA_EMBREAK_DOCS"); v != "" {
		n, err := strconv.Atoi(v)
		require.NoError(t, err)
		spec.Documents = n
		// Hold the default's 25-documents-per-question ratio, so a smaller smoke run is
		// the same corpus shape rather than a differently-proportioned one. The generator
		// refuses a corpus too small for its own planted documents, which is how this was
		// noticed rather than silently measured.
		spec.Questions = n / 25
		if spec.Questions < 2 {
			spec.Questions = 2
		}
	}
	if v := os.Getenv("SHOKA_EMBREAK_SEED"); v != "" {
		n, err := strconv.ParseUint(v, 16, 64)
		require.NoError(t, err)
		spec.Seed = n
	}
	corpus, err := libbench.Generate(spec)
	require.NoError(t, err)
	t.Logf("corpus seed %016x — %d documents, %.2f MiB",
		corpus.Seed, len(corpus.Docs), float64(corpus.Bytes)/(1<<20))

	base := embreakEnv("SHOKA_EMBREAK_BASE", diagBase())
	model := embreakEnv("SHOKA_EMBREAK_EMBED", diagEmbed())

	// --- 1. Everything that is NOT the backend -------------------------------------
	nullWall, _, closeNull := embreakRun(t, corpus, nullEmbedder{dims: 768}, model)
	closeNull()
	t.Logf("NULL EMBEDDER   %.1fs for %d documents — this is the walk, the reads, the "+
		"chunker and the store, with the backend removed", nullWall.Seconds(), len(corpus.Docs))

	// --- 2. The real path, with every request timed ---------------------------------
	real, rerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: base, Model: model})
	require.NoError(t, rerr)
	ce := &countingEmbedder{inner: real}
	realWall, s, closeReal := embreakRun(t, corpus, ce, model)
	defer closeReal()

	st := ce.stat()
	t.Logf("REAL            %.1fs total", realWall.Seconds())
	t.Logf("  requests      %d for %d documents (%.2f per document), carrying %d chunks (%.2f per request)",
		st.requests, len(corpus.Docs), float64(st.requests)/float64(len(corpus.Docs)),
		st.texts, float64(st.texts)/float64(st.requests))
	t.Logf("  in backend    %.1fs (%.1f%% of the run)",
		st.total.Seconds(), 100*st.total.Seconds()/realWall.Seconds())
	t.Logf("  outside it    %.1fs (%.1f%%), of which the null run accounts for %.1fs",
		(realWall - st.total).Seconds(),
		100*(realWall-st.total).Seconds()/realWall.Seconds(), nullWall.Seconds())

	// --- 3. Distributions, not means -------------------------------------------------
	t.Logf("  per-request wall: %s", embreakQuantiles(st.walls))
	t.Logf("  per-request bytes: %s", embreakIntQuantiles(st.bytes))
	t.Logf("  chunks per request: %s", embreakIntQuantiles(st.counts))

	chunkTexts := embreakChunks(corpus, s)
	t.Logf("  chunks per document: %s", embreakIntQuantiles(embreakChunkCounts(corpus, s)))
	t.Logf("  total chunks: %d (embedder saw %d — these must agree)", len(chunkTexts), st.texts)

	// --- 4. What the BACKEND costs, on this corpus's own chunk texts -----------------
	sample := chunkTexts
	if len(sample) > 128 {
		sample = sample[:128]
	}
	t.Logf("BACKEND, %d real chunk texts:", len(sample))

	one := embreakPostAll(t, base, model, sample, 1, 1)
	t.Logf("  one per request, serial          %6.2fs  %5.1f chunks/s", one.Seconds(), float64(len(sample))/one.Seconds())
	for _, batch := range []int{4, 8, 16, 32} {
		w := embreakPostAll(t, base, model, sample, batch, 1)
		t.Logf("  %2d per request, serial           %6.2fs  %5.1f chunks/s", batch, w.Seconds(), float64(len(sample))/w.Seconds())
	}
	for _, conc := range []int{2, 4, 8} {
		w := embreakPostAll(t, base, model, sample, 1, conc)
		t.Logf("  one per request, %2d in flight     %6.2fs  %5.1f chunks/s", conc, w.Seconds(), float64(len(sample))/w.Seconds())
	}
	w := embreakPostAll(t, base, model, sample, 16, 4)
	t.Logf("  16 per request,  4 in flight     %6.2fs  %5.1f chunks/s", w.Seconds(), float64(len(sample))/w.Seconds())
}

// embreakChunks re-derives the corpus's embedded texts with the SAME splitter and the SAME
// index rule at the SAME derived width the indexer used, so the backend measurement is on
// the real payloads: since 2026-09-06 what is sent is a chunk's indexes, not the chunk.
func embreakChunks(corpus *libbench.GenCorpus, s *storage.FSGitStorage) []string {
	maxBytes := s.VectorStatus().MaxBytes
	var out []string
	for _, d := range corpus.Docs {
		for _, ch := range chunking.SplitHeadings(d.Text()) {
			for _, w := range chunking.Indexes(ch.Text, maxBytes) {
				out = append(out, ch.Text[w.Off:w.End()])
			}
		}
	}
	return out
}

func embreakChunkCounts(corpus *libbench.GenCorpus, s *storage.FSGitStorage) []int {
	maxBytes := s.VectorStatus().MaxBytes
	out := make([]int, 0, len(corpus.Docs))
	for _, d := range corpus.Docs {
		n := 0
		for _, ch := range chunking.SplitHeadings(d.Text()) {
			n += len(chunking.Indexes(ch.Text, maxBytes))
		}
		out = append(out, n)
	}
	return out
}

// embreakPostAll sends every text through /v1/embeddings with the given batch size and
// concurrency, and returns the wall time. It is the endpoint measured directly, with no
// Shoka code between the texts and the socket.
func embreakPostAll(t *testing.T, base, model string, texts []string, batch, conc int) time.Duration {
	t.Helper()
	var groups [][]string
	for i := 0; i < len(texts); i += batch {
		end := i + batch
		if end > len(texts) {
			end = len(texts)
		}
		groups = append(groups, texts[i:end])
	}
	client := &http.Client{Timeout: 20 * time.Minute, Transport: testspan.Transport(t, "embed", nil)}
	var next int
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := time.Now()
	for w := 0; w < conc; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				if next >= len(groups) {
					mu.Unlock()
					return
				}
				g := groups[next]
				next++
				mu.Unlock()
				if err := embreakPost(client, base, model, g); err != nil {
					t.Errorf("embeddings post: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	return time.Since(start)
}

func embreakPost(client *http.Client, base, model string, texts []string) error {
	body, err := json.Marshal(map[string]any{"model": model, "input": texts})
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, base+"/embeddings", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer embreak")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %.200s", resp.StatusCode, raw)
	}
	var out struct {
		Data []struct {
			Embedding []float64 `json:"embedding"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return err
	}
	if len(out.Data) != len(texts) {
		return fmt.Errorf("asked for %d embeddings, got %d", len(texts), len(out.Data))
	}
	return nil
}

func embreakEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func embreakQuantiles(ds []time.Duration) string {
	if len(ds) == 0 {
		return "(none)"
	}
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	q := func(p float64) time.Duration {
		return sorted[int(math.Min(float64(len(sorted)-1), p*float64(len(sorted))))]
	}
	var sum time.Duration
	for _, d := range sorted {
		sum += d
	}
	return fmt.Sprintf("min %v p50 %v p90 %v p99 %v max %v mean %v",
		sorted[0].Round(time.Millisecond), q(0.5).Round(time.Millisecond),
		q(0.9).Round(time.Millisecond), q(0.99).Round(time.Millisecond),
		sorted[len(sorted)-1].Round(time.Millisecond),
		(sum / time.Duration(len(sorted))).Round(time.Millisecond))
}

func embreakIntQuantiles(ns []int) string {
	if len(ns) == 0 {
		return "(none)"
	}
	sorted := append([]int(nil), ns...)
	sort.Ints(sorted)
	q := func(p float64) int { return sorted[int(math.Min(float64(len(sorted)-1), p*float64(len(sorted))))] }
	sum := 0
	for _, n := range sorted {
		sum += n
	}
	return fmt.Sprintf("min %d p50 %d p90 %d p99 %d max %d mean %.1f",
		sorted[0], q(0.5), q(0.9), q(0.99), sorted[len(sorted)-1],
		float64(sum)/float64(len(sorted)))
}
