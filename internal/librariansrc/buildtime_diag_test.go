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

// Where the index build's time actually goes, and whether anything overlaps (2026-08-30
// directives "where-the-build-spends-its-time" and "dispatch-the-work").
//
// 414f690c §4 reported a cold build of the 157-document generated corpus reaching 119
// documents in the 180 seconds libbench.waitEmbeddings allows — about 1.5 s a document,
// against an endpoint that answers a one-word embedding in under a third of one. This
// measured it, with every interval RECORDED rather than averaged, and found (7b09146a) that
// 99.3% of the build is inside the embedding call and that the in-flight count was ONE for
// the whole build: the sweep waited for each file's vectors before handing in the next, so
// the queue's bound of two bounded nothing. The sweep now hands a file's chunks in and goes
// on (internal/storage, reconcileProjectVectors; llm.Dispatcher), and this instrument's
// question is whether anything overlaps: the PEAK number of requests in flight at once.
//
// What is recorded:
//
//   - the corpus write (one WriteFileVersioned per document, each a git commit) and the
//     WAL drain;
//   - the embedding requests, one record per request: when it LEFT for the endpoint (the
//     handle's Started), when its response came back (Done), how long its caller waited
//     before it left (the door and the owner's hand), how many texts and bytes;
//   - the completion of each document, from the store's own counter polled every
//     millisecond;
//   - the readiness wait (hybrid search until it stops reporting Degraded);
//   - the peak in flight, from the recorded intervals; and in the hermetic arm, the same
//     peak counted AT the endpoint by the endpoint;
//   - and then each seam of the worker's own work, measured DIRECTLY on the same inputs
//     with the same functions: the working-tree walk and read, the chunker, the content
//     hash, the presence stat, and the bbolt write of every file's chunks.
//
// The build is the one buildTrialEnv (libbench/bench.go) performs, step for step — a fresh
// FSGitStorage in a temp directory, CreateProject, the case's Build through a StoreWriter,
// WaitForWAL, a one-word probe, SetVectorConfig with the embedder and the model and nothing
// else, StartVectorWorker(ctx, 0), then the wait — with the difference that the wait here
// records WHEN each document completed instead of only whether all of them did within a
// constant. The fixture clock (SetCommitClock) is not set: it decides which documents tie
// on recency and nothing about how long they take to index.
//
// Two arms, and which to read for what:
//
//   - TestDiagBuildTime_StandIn — hermetic. The endpoint is a loopback httptest server
//     speaking the OpenAI embeddings shape, answering every request after a FIXED delay
//     with libbench.HashEmbedder's vectors and counting how many requests it has inside at
//     once. The embedder is llm.NewEmbedder over it — the real client, the real queue, the
//     real wire — behind the same wrappers the fused-reach gate uses (the recorder,
//     libbench.CachingEmbedder). It cannot say what a real endpoint costs; it says whether
//     the shipped path overlaps requests, deterministically, with no model and no
//     credential. (Until this directive the stand-in was the hash embedder called
//     directly, with no queue between; that measured our side's floor and could not
//     overlap anything.)
//   - TestDiagBuildTime_Live — the configured endpoint, through llm.NewEmbedder (the
//     queue, the ceiling) exactly as buildTrialEnv builds one. INERT unless
//     SHOKA_BUILDTIME_LIVE is set: it is one live run, declared in the invocation. It walks
//     the embedder ladder (the test configuration, the credential rung, residency before
//     and after), and `manifest/never.md`'s Stopping applies — an endpoint that does not
//     answer the probe ends the run.
//
//	go test ./internal/librariansrc/ -run '^TestDiagBuildTime_StandIn$' -v -count=1
//	SHOKA_BUILDTIME_LIVE=1 go test ./internal/librariansrc/ -run '^TestDiagBuildTime_Live$' \
//	  -v -count=1 -timeout 60m
//
// Nothing here changes a constant, a batch size, a consumer count or the queue's bound; it
// measures, and it asserts nothing about a number.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

const (
	buildtimeCase = "generated-compound" // the 157-document generated corpus 414f690c §4 measured
	buildtimeNS   = "buildtime"
	buildtimeProj = "corpus"
)

// buildtimeStandInDelay is how long the hermetic arm's endpoint takes to answer any
// request. It is a fixture, not a measurement of anything: long against the few
// milliseconds our side spends per file, so that overlap — or its absence — is visible in
// the wall clock and not only in the count, and short enough that a corpus of them is
// seconds.
const buildtimeStandInDelay = 20 * time.Millisecond

// buildtimeRequest is one embedding request as the recorder saw it: when it left for the
// endpoint and when its answer came back, both relative to the recorder's origin; how long
// its caller had waited before it left; what it carried.
type buildtimeRequest struct {
	n          int
	start, end time.Duration
	waited     time.Duration // from the hand-in to the start: the door, and the owner's hand
	texts      int
	bytes      int
	key        string
	err        error
	unobserved bool // the recorder did not see the start (the request had finished before it looked); wall is unknown and recorded as zero
}

func (r buildtimeRequest) wall() time.Duration { return r.end - r.start }

// buildtimeKey identifies a request by exactly what it carried, so the census can say which
// document (and which batch of it) a request was.
func buildtimeKey(texts []string) string {
	h := sha256.New()
	for _, t := range texts {
		h.Write([]byte(t))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// buildtimeRecorder times every request BELOW the cache and ABOVE the client. What it
// records is a request that was actually issued — a cache miss — from the moment it left
// (the handle's Started, which the queue's worker closes when it begins the request) to the
// moment its answer was in (Done). For the synchronous surfaces, which the probe and the
// readiness wait use, that is the call's own span.
//
// It forwards Submit when the inner embedder is a dispatcher, because the sweep hands
// files in through Submit and a recorder without it would measure a build that waits for
// each file — not the shipped one.
type buildtimeRecorder struct {
	inner  llm.Embedder
	mu     sync.Mutex
	origin time.Time
	reqs   []buildtimeRequest
	wg     sync.WaitGroup // one per submission whose record is still to be written
}

func (r *buildtimeRecorder) setOrigin(at time.Time) {
	r.mu.Lock()
	r.origin = at
	r.mu.Unlock()
}

func (r *buildtimeRecorder) record(start, end time.Time, waited time.Duration, texts []string, err error, unobserved bool) {
	n := 0
	for _, t := range texts {
		n += len(t)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, buildtimeRequest{
		n: len(r.reqs) + 1, start: start.Sub(r.origin), end: end.Sub(r.origin), waited: waited,
		texts: len(texts), bytes: n, key: buildtimeKey(texts), err: err, unobserved: unobserved,
	})
}

func (r *buildtimeRecorder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	start := time.Now()
	v, err := r.inner.Embed(ctx, text)
	r.record(start, time.Now(), 0, []string{text}, err, false)
	return v, err
}

// EmbedBatch forwards the array surface when the inner embedder has it — dropping it would
// turn the worker's one request per sixteen chunks into sixteen requests of one, which is a
// different build (phasetimer.go's timedEmbedder says the same). Without it, one record per
// text, which is what the worker would then be sending.
func (r *buildtimeRecorder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	b, ok := r.inner.(llm.BatchEmbedder)
	if !ok {
		out := make([]*vector.EvaluationVector, 0, len(texts))
		for _, t := range texts {
			v, err := r.Embed(ctx, t)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, nil
	}
	start := time.Now()
	v, err := b.EmbedBatch(ctx, texts)
	r.record(start, time.Now(), 0, texts, err, false)
	return v, err
}

// Submit forwards the dispatcher surface and watches the handle from beside it: a goroutine
// waits for Started, stamps the moment, waits for Done, stamps that, and writes the record.
// A handle whose Done closes with Started still open was never sent (dropped at the door or
// with the owner) and is recorded as such. If both were already closed when the watcher
// first looked — a request faster than a goroutine's scheduling — the start is unknown and
// the record says so rather than inventing one.
func (r *buildtimeRecorder) Submit(ctx context.Context, texts []string) llm.Pending {
	d, ok := r.inner.(llm.Dispatcher)
	if !ok {
		return llm.Resolved(r.EmbedBatch(ctx, texts))
	}
	submitted := time.Now()
	p := d.Submit(ctx, texts)
	r.wg.Add(1)
	go func() {
		defer r.wg.Done()
		var start time.Time
		select {
		case <-p.Started():
			start = time.Now()
		case <-p.Done():
		}
		<-p.Done()
		end := time.Now()
		_, err := p.Resolve(context.Background())
		sent := false
		select {
		case <-p.Started():
			sent = true
		default:
		}
		switch {
		case !sent:
			r.record(end, end, end.Sub(submitted), texts, fmt.Errorf("never sent: %w", err), false)
		case start.IsZero():
			r.record(end, end, 0, texts, err, true)
		default:
			r.record(start, end, start.Sub(submitted), texts, err, false)
		}
	}()
	return p
}

// snapshot returns every record, after every submission still being watched has written
// its own. Call it only once nothing is in flight.
func (r *buildtimeRecorder) snapshot() []buildtimeRequest {
	r.wg.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]buildtimeRequest(nil), r.reqs...)
}

// buildtimeEndpoint is the hermetic arm's endpoint: an OpenAI-shaped /embeddings handler
// that answers after a fixed delay with libbench.HashEmbedder's vectors, and counts how many
// requests it has inside at once. That count is the peak measured AT the endpoint, by the
// endpoint, which is the number the directive asks for; the recorder's is the same number
// seen from our side, and the two are reported beside each other.
type buildtimeEndpoint struct {
	delay  time.Duration
	mu     sync.Mutex
	inside int
	peak   int
	total  int
	texts  int
}

func (e *buildtimeEndpoint) stat() (peak, total, texts int) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.peak, e.total, e.texts
}

func (e *buildtimeEndpoint) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/embeddings") {
		http.Error(w, "the stand-in answers POST …/embeddings only", http.StatusNotFound)
		return
	}
	var body struct {
		Input json.RawMessage `json:"input"`
		Model string          `json:"model"`
	}
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var texts []string
	var one string
	if err := json.Unmarshal(body.Input, &one); err == nil {
		texts = []string{one}
	} else if err := json.Unmarshal(body.Input, &texts); err != nil {
		http.Error(w, "input is neither a string nor an array of strings", http.StatusBadRequest)
		return
	}
	e.mu.Lock()
	e.inside++
	if e.inside > e.peak {
		e.peak = e.inside
	}
	e.total++
	e.texts += len(texts)
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.inside--
		e.mu.Unlock()
	}()
	select {
	case <-time.After(e.delay):
	case <-req.Context().Done():
		return
	}
	type datum struct {
		Object    string    `json:"object"`
		Index     int       `json:"index"`
		Embedding []float64 `json:"embedding"`
	}
	data := make([]datum, 0, len(texts))
	for i, t := range texts {
		v, err := libbench.HashEmbedder{}.Embed(req.Context(), t)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		data = append(data, datum{Object: "embedding", Index: i, Embedding: v.Values()})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"object": "list", "data": data, "model": body.Model,
		"usage": map[string]int{"prompt_tokens": 0, "total_tokens": 0},
	})
}

// buildtimeWalk reads the project's working tree the way the worker's workingTreeFiles
// does: every regular file, skipping the .git/.shoka/.drafts directories and .tmp-write-*
// files. The filter is spelled here because storage's is unexported; it is the same three
// names and one prefix.
func buildtimeWalk(root string) (map[string][]byte, error) {
	files := make(map[string][]byte)
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".shoka", ".drafts":
				if p != root {
					return filepath.SkipDir
				}
			}
			return nil
		}
		if strings.HasPrefix(d.Name(), ".tmp-write-") {
			return nil
		}
		rel, rerr := filepath.Rel(root, p)
		if rerr != nil {
			return nil
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	return files, err
}

// buildtimeDoc is one document as the worker will see it: its bytes, its chunks under the
// derived max_bytes, and the key of each request the worker will send for it — batches of
// sixteen chunks in order, exactly the split vector_store.go performs.
type buildtimeDoc struct {
	path   string
	bytes  int
	chunks int
	keys   []string
}

type buildtimeBatchRef struct {
	path  string
	batch int
	of    int
}

// buildtimeBatch is storage's vectorEmbedBatch, repeated here only to simulate the split for
// matching requests to documents; the census's batch count is checked against what the
// worker actually sent, so a divergence is reported rather than assumed away.
const buildtimeBatch = 16

func buildtimeCensus(files map[string][]byte, maxBytes, batch int) ([]buildtimeDoc, map[string]buildtimeBatchRef) {
	docs := make([]buildtimeDoc, 0, len(files))
	byKey := make(map[string]buildtimeBatchRef)
	for path, content := range files {
		// The texts the worker sends: each chunk's indexes at the width (since
		// 2026-09-06 a chunk is not sized to the width; its indexes are).
		var sent []string
		for _, ch := range chunking.SplitHeadings(string(content)) {
			for _, w := range chunking.Indexes(ch.Text, maxBytes) {
				sent = append(sent, ch.Text[w.Off:w.End()])
			}
		}
		d := buildtimeDoc{path: path, bytes: len(content), chunks: len(sent)}
		nb := (len(sent) + batch - 1) / batch
		for start := 0; start < len(sent); start += batch {
			end := min(start+batch, len(sent))
			texts := make([]string, 0, end-start)
			texts = append(texts, sent[start:end]...)
			k := buildtimeKey(texts)
			d.keys = append(d.keys, k)
			byKey[k] = buildtimeBatchRef{path: path, batch: start/batch + 1, of: nb}
		}
		docs = append(docs, d)
	}
	sort.Slice(docs, func(i, j int) bool { return docs[i].path < docs[j].path })
	return docs, byKey
}

type buildtimeCompletion struct {
	at       time.Duration
	embedded int64
	failed   int64
}

func buildtimeMS(d time.Duration) string { return fmt.Sprintf("%.1fms", float64(d)/1e6) }

func buildtimeQuantiles(ds []time.Duration) string {
	if len(ds) == 0 {
		return "n=0"
	}
	s := append([]time.Duration(nil), ds...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	q := func(f float64) time.Duration { return s[int(f*float64(len(s)-1))] }
	return fmt.Sprintf("n=%d min=%s p50=%s p90=%s max=%s", len(s),
		buildtimeMS(s[0]), buildtimeMS(q(0.5)), buildtimeMS(q(0.9)), buildtimeMS(s[len(s)-1]))
}

// buildtimeOverlap walks the recorded intervals as a sweep line and returns the peak number
// in flight at once and the time during which at least one was in flight (the endpoint's
// busy time). Requests whose start was not observed are excluded and counted.
func buildtimeOverlap(reqs []buildtimeRequest) (peak int, busy time.Duration, excluded int) {
	type edge struct {
		at    time.Duration
		delta int
	}
	var edges []edge
	for _, r := range reqs {
		if r.unobserved || r.end <= r.start {
			excluded++
			continue
		}
		edges = append(edges, edge{r.start, +1}, edge{r.end, -1})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].at != edges[j].at {
			return edges[i].at < edges[j].at
		}
		return edges[i].delta < edges[j].delta // an end before a start at the same instant: touching is not overlapping
	})
	cur := 0
	var busyFrom time.Duration
	for _, e := range edges {
		if cur == 0 && e.delta > 0 {
			busyFrom = e.at
		}
		cur += e.delta
		if cur > peak {
			peak = cur
		}
		if cur == 0 && e.delta < 0 {
			busy += e.at - busyFrom
		}
	}
	return peak, busy, excluded
}

// buildtimeMeasure is the build, with the stopwatch at every seam. e is what the store is
// configured with (the caching wrapper, as in the gate); rec is the recorder beneath it;
// endpoint is the hermetic arm's stand-in, or nil on the live arm.
func buildtimeMeasure(t *testing.T, ctx context.Context, arm string, e llm.Embedder, rec *buildtimeRecorder, cache *libbench.VectorCache, endpoint *buildtimeEndpoint, model string, budget time.Duration) {
	t.Helper()
	c, ok := libbench.Cases[buildtimeCase]
	require.Truef(t, ok, "no case %q in the registry", buildtimeCase)

	dir := t.TempDir()
	s, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	require.NoError(t, s.CreateProject(buildtimeNS, buildtimeProj))
	t.Logf("[%s] store at %s (TMPDIR=%q)", arm, dir, os.Getenv("TMPDIR"))

	// 1. The corpus write, as buildCorpusStore does it: one WriteFileVersioned per document.
	w := libbench.NewStoreWriter(s, buildtimeNS, buildtimeProj)
	wStart := time.Now()
	require.NoError(t, c.Build(ctx, w))
	wBuilt := time.Now()
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk), "WAL drain timeout")
	wDrained := time.Now()
	target := w.Count()
	manifest := w.Manifest()
	t.Logf("[%s] WRITE: %d Write calls (%d distinct paths, corpus %s) in %s — %s per write; WAL drained after a further %s",
		arm, target, manifest.Docs, manifest.Hash[:12], wBuilt.Sub(wStart).Round(time.Millisecond),
		buildtimeMS(wBuilt.Sub(wStart)/time.Duration(max(target, 1))), wDrained.Sub(wBuilt).Round(time.Millisecond))

	// 2. The probe and the configuration, as buildTrialEnv: a one-word Embed through the
	//    same embedder the store is then configured with. Stopping: a probe that is not
	//    answered ends the run here, and the report is that.
	rec.setOrigin(time.Now())
	pStart := time.Now()
	if _, perr := e.Embed(ctx, "probe"); perr != nil {
		t.Fatalf("[%s] STOP: the embedder did not answer a one-word probe (%s waited): %v — "+
			"nothing further was run", arm, time.Since(pStart).Round(time.Millisecond), perr)
	}
	t.Logf("[%s] PROBE: one-word embedding answered in %s", arm, time.Since(pStart).Round(time.Millisecond))
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: model})
	status := s.VectorStatus()
	_, isDispatcher := e.(llm.Dispatcher)
	t.Logf("[%s] configured: model %q, derived max_bytes %d, model identity %q; the store's embedder is a dispatcher: %v", arm, model, status.MaxBytes, status.ModelIdentity, isDispatcher)

	// 3. The census: the same files, the same chunker, the same split into requests, run
	//    here so every request the worker sends can be matched to its document.
	projectDir, err := s.ProjectPath(buildtimeNS, buildtimeProj)
	require.NoError(t, err)
	files, err := buildtimeWalk(projectDir)
	require.NoError(t, err)
	docs, byKey := buildtimeCensus(files, status.MaxBytes, buildtimeBatch)
	totalBytes, totalChunks, expectedReqs, over := 0, 0, 0, 0
	chunkHist := map[int]int{}
	for _, d := range docs {
		totalBytes += d.bytes
		totalChunks += d.chunks
		expectedReqs += len(d.keys)
		chunkHist[d.chunks]++
		if d.chunks > buildtimeBatch {
			over++
		}
	}
	hk := make([]int, 0, len(chunkHist))
	for k := range chunkHist {
		hk = append(hk, k)
	}
	sort.Ints(hk)
	var hist []string
	for _, k := range hk {
		hist = append(hist, fmt.Sprintf("%d chunks×%d docs", k, chunkHist[k]))
	}
	t.Logf("[%s] CENSUS: %d files in the working tree, %d bytes, %d chunks under max_bytes %d; "+
		"the worker will send %d requests (batches of %d per FILE, %d file(s) need more than one); chunks per doc: %s",
		arm, len(docs), totalBytes, totalChunks, status.MaxBytes, expectedReqs, buildtimeBatch, over, strings.Join(hist, ", "))

	// 4. The build: StartVectorWorker, then the store's own counter polled every
	//    millisecond, so each document's completion is on the record.
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	buildStart := time.Now()
	buildOff := buildStart.Sub(rec.origin)
	s.StartVectorWorker(wctx, 0)
	storagetest.JoinAtCleanup(t, s, wcancel)
	var completions []buildtimeCompletion
	deadline := buildStart.Add(budget)
	lastE, lastF := int64(-1), int64(-1)
	polls := 0
	for {
		_, _, embedded, failed, _, _ := s.VectorCounters()
		polls++
		if embedded != lastE || failed != lastF {
			completions = append(completions, buildtimeCompletion{at: time.Since(rec.origin), embedded: embedded, failed: failed})
			lastE, lastF = embedded, failed
		}
		if int(embedded+failed) >= target || failed > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	buildEnd := time.Now()
	_, _, embedded, failed, _, _ := s.VectorCounters()

	// 5. The readiness wait: the store's own per-project flag (WaitVectorReady, f097dd4e),
	//    woken by the sweep's broadcast. It asks the store and SENDS NOTHING. The wait this
	//    replaced ran a hybrid search every 200ms until it stopped reporting Degraded, and
	//    that door embeds the query — so on the live arm it could have sent 600 embedding
	//    requests (120s / 200ms) into the endpoint this build has just saturated, after
	//    every run.
	//
	//    The bound is the deadline the BUILD already has. This half is the same build's
	//    tail — the sweep's last writes and its prune — so what is left of the arm's budget
	//    bounds it, and no number of its own does.
	readyStart := time.Now()
	rctx, rcancel := context.WithDeadline(wctx, deadline)
	readyShort, readyErr := s.WaitVectorReady(rctx, buildtimeNS, buildtimeProj)
	_ = readyShort
	rcancel()
	readyEnd := time.Now()

	// 6. The record.
	reqs := rec.snapshot()
	var probeReqs, buildReqs []buildtimeRequest
	for _, r := range reqs {
		if r.start < buildOff {
			probeReqs = append(probeReqs, r)
		} else {
			buildReqs = append(buildReqs, r)
		}
	}
	var inCall, waitedSum time.Duration
	var walls, waits []time.Duration
	batchHist := map[int]int{}
	reqBytes, reqTexts := 0, 0
	unmatched, errored := 0, 0
	for _, r := range buildReqs {
		inCall += r.wall()
		walls = append(walls, r.wall())
		waits = append(waits, r.waited)
		waitedSum += r.waited
		batchHist[r.texts]++
		reqBytes += r.bytes
		reqTexts += r.texts
		if _, ok := byKey[r.key]; !ok {
			unmatched++
		}
		if r.err != nil {
			errored++
		}
	}
	buildWall := buildEnd.Sub(buildStart)
	peak, busy, excluded := buildtimeOverlap(buildReqs)
	t.Logf("[%s] BUILD: %d of %d documents embedded, %d failed, in %s (the worker was started at +%s on the request axis; %d polls at 1ms)",
		arm, embedded, target, failed, buildWall.Round(time.Millisecond), buildOff.Round(time.Millisecond), polls)
	t.Logf("[%s] IN-FLIGHT: peak %d request(s) at the endpoint at once, from the recorded intervals (%d request(s) excluded: start not observed); "+
		"the endpoint was busy (at least one in flight) for %s = %.1f%% of the build; %.2f requests per second. "+
		"The recorder stamps from beside the handle, so a stamp can lag its event by the scheduler's wake-up latency and two requests of a few "+
		"milliseconds can read as overlapping when they touched; where the endpoint counts for itself (the hermetic arm, next line) its count is exact",
		arm, peak, excluded, busy.Round(time.Millisecond), 100*float64(busy)/float64(buildWall), float64(len(buildReqs))/buildWall.Seconds())
	if endpoint != nil {
		ePeak, eTotal, eTexts := endpoint.stat()
		t.Logf("[%s] IN-FLIGHT AT THE ENDPOINT, counted by the endpoint: peak %d, %d requests, %d texts (the probe and the readiness query included)", arm, ePeak, eTotal, eTexts)
	}
	t.Logf("[%s] IN-CALL: %d requests (%d with an error), %d texts, %d bytes; summed wall inside the embedding requests %s = %.1f%% of the build (over 100%% is overlap); per request %s",
		arm, len(buildReqs), errored, reqTexts, reqBytes, inCall.Round(time.Millisecond), 100*float64(inCall)/float64(buildWall), buildtimeQuantiles(walls))
	t.Logf("[%s] WAITED BEFORE LEAVING: per request %s, summed %s — the caller's wait from the hand-in to the request leaving (the door, and the owner's hand); it is the caller's time, not the endpoint's",
		arm, buildtimeQuantiles(waits), waitedSum.Round(time.Millisecond))
	t.Logf("[%s] OUT-OF-CALL: %s = %.1f%% of the build — the build's wall clock with no request in flight",
		arm, (buildWall - busy).Round(time.Millisecond), 100*float64(buildWall-busy)/float64(buildWall))
	bk := make([]int, 0, len(batchHist))
	for k := range batchHist {
		bk = append(bk, k)
	}
	sort.Ints(bk)
	var bh []string
	for _, k := range bk {
		bh = append(bh, fmt.Sprintf("%d texts×%d", k, batchHist[k]))
	}
	t.Logf("[%s] BATCHES observed: %s (census expected %d requests; %d request(s) matched no census batch)", arm, strings.Join(bh, ", "), expectedReqs, unmatched)
	t.Logf("[%s] READY: the store reported %s/%s ready after %s (no request sent; err=%v)",
		arm, buildtimeNS, buildtimeProj, readyEnd.Sub(readyStart).Round(time.Millisecond), readyErr)
	hits, misses, entries := cache.Stat()
	t.Logf("[%s] CACHE: %d hits, %d misses, %d distinct vectors (hit rate %.3f) — the probe is one miss", arm, hits, misses, entries, cache.HitRate())
	if len(probeReqs) > 0 {
		t.Logf("[%s] PROBE request(s) before the build: %d, wall %s", arm, len(probeReqs), buildtimeMS(probeReqs[0].wall()))
	}

	// Per document, by the census key of each request — not by the interval between two
	// completions, which attributed requests to documents only while the sweep sent one
	// document's requests at a time and does not now.
	type docRow struct {
		first, last         time.Duration
		in, waited          time.Duration
		reqs, texts, bytes  int
		unobserved, errored int
	}
	rows := map[string]*docRow{}
	for _, r := range buildReqs {
		ref, ok := byKey[r.key]
		if !ok {
			continue
		}
		row := rows[ref.path]
		if row == nil {
			row = &docRow{first: r.start, last: r.end}
			rows[ref.path] = row
		}
		if r.start < row.first {
			row.first = r.start
		}
		if r.end > row.last {
			row.last = r.end
		}
		row.in += r.wall()
		row.waited += r.waited
		row.reqs++
		row.texts += r.texts
		row.bytes += r.bytes
		if r.unobserved {
			row.unobserved++
		}
		if r.err != nil {
			row.errored++
		}
	}
	t.Logf("[%s] PER DOCUMENT (path order; 'left' and 'back' are the first request's start and the last request's end on the build axis):", arm)
	t.Logf("[%s]   %10s %10s %9s %9s %4s %5s %7s  %s", arm, "left", "back", "in-call", "waited", "reqs", "texts", "bytes", "path")
	var spans []time.Duration
	for _, d := range docs {
		row := rows[d.path]
		if row == nil {
			t.Logf("[%s]   %10s %10s %9s %9s %4d %5d %7d  %s  (no request recorded)", arm, "-", "-", "-", "-", 0, d.chunks, d.bytes, d.path)
			continue
		}
		flag := ""
		if row.unobserved > 0 {
			flag = fmt.Sprintf("  (%d start(s) not observed)", row.unobserved)
		}
		if row.errored > 0 {
			flag += fmt.Sprintf("  (%d ERR)", row.errored)
		}
		spans = append(spans, row.last-row.first)
		t.Logf("[%s]   %10s %10s %9s %9s %4d %5d %7d  %s%s", arm, buildtimeMS(row.first-buildOff), buildtimeMS(row.last-buildOff), buildtimeMS(row.in), buildtimeMS(row.waited), row.reqs, row.texts, row.bytes, d.path, flag)
	}
	t.Logf("[%s] PER-DOCUMENT span (first request's start to last request's end) %s", arm, buildtimeQuantiles(spans))

	// The completions, as the counter reported them: when each document became a written
	// file. Which document each one was is not in the counter, and is not guessed.
	t.Logf("[%s] COMPLETIONS (%d, from the store's counter): first at %s, last at %s on the build axis", arm, len(completions),
		func() string {
			for _, c := range completions {
				if c.embedded+c.failed > 0 {
					return buildtimeMS(c.at - buildOff)
				}
			}
			return "-"
		}(),
		func() string {
			if len(completions) == 0 {
				return "-"
			}
			return buildtimeMS(completions[len(completions)-1].at - buildOff)
		}())
	var gaps []time.Duration
	prev := buildOff
	for _, cpl := range completions {
		if cpl.embedded == 0 && cpl.failed == 0 {
			continue
		}
		gaps = append(gaps, cpl.at-prev)
		prev = cpl.at
	}
	t.Logf("[%s] COMPLETION interval %s", arm, buildtimeQuantiles(gaps))

	// Every request, on the record.
	t.Logf("[%s] PER REQUEST (all %d, in the order their records were written):", arm, len(buildReqs))
	t.Logf("[%s]   %4s %10s %9s %9s %5s %7s  %s", arm, "#", "left", "wall", "waited", "texts", "bytes", "document")
	sort.Slice(buildReqs, func(i, j int) bool { return buildReqs[i].start < buildReqs[j].start })
	for _, r := range buildReqs {
		path := "?"
		if ref, ok := byKey[r.key]; ok {
			path = ref.path
			if ref.of > 1 {
				path = fmt.Sprintf("%s [batch %d/%d]", ref.path, ref.batch, ref.of)
			}
		}
		errs := ""
		if r.err != nil {
			errs = " ERR " + r.err.Error()
		}
		if r.unobserved {
			errs += " (start not observed)"
		}
		t.Logf("[%s]   %4d %10s %9s %9s %5d %7d  %s%s", arm, r.n, buildtimeMS(r.start-buildOff), buildtimeMS(r.wall()), buildtimeMS(r.waited), r.texts, r.bytes, path, errs)
	}

	// 7. The wait loop's own cost: what one poll of the counters costs, and what the 200ms
	//    interval libbench.waitEmbeddings uses can add — at most one interval after the last
	//    completion, and one call of six atomic loads per interval.
	pollStart := time.Now()
	for i := 0; i < 10000; i++ {
		s.VectorCounters()
	}
	t.Logf("[%s] WAIT LOOP: 10000 VectorCounters() calls in %s (%s each); waitEmbeddings polls every 200ms, so it observes the last completion up to 200ms late and spends one such call per interval",
		arm, time.Since(pollStart).Round(time.Microsecond), (time.Since(pollStart) / 10000).Round(time.Nanosecond))

	// 8. The seams, measured directly on the same inputs with the same functions, after the
	//    worker is stopped so nothing runs beside them.
	wcancel()
	require.NoError(t, s.Close())
	t0 := time.Now()
	again, err := buildtimeWalk(projectDir)
	require.NoError(t, err)
	tWalk := time.Since(t0)
	t0 = time.Now()
	nChunks := 0
	for _, content := range again {
		for _, ch := range chunking.SplitHeadings(string(content)) {
			nChunks += len(chunking.Indexes(ch.Text, status.MaxBytes))
		}
	}
	tChunk := time.Since(t0)
	t0 = time.Now()
	for _, content := range again {
		_ = sha256.Sum256(content)
	}
	tHash := time.Since(t0)
	t0 = time.Now()
	for rel := range again {
		for i := 0; i < 2; i++ {
			_, _ = os.Stat(filepath.Join(projectDir, filepath.FromSlash(rel)))
		}
	}
	tStat := time.Since(t0)
	t.Logf("[%s] SEAMS (direct, %d files): walk+read %s; SplitHeadings ×%d files → %d chunks %s; sha256 ×%d %s; os.Stat ×%d (two per file, as the presence guard) %s",
		arm, len(again), tWalk.Round(time.Microsecond), len(again), nChunks, tChunk.Round(time.Microsecond), len(again), tHash.Round(time.Microsecond), 2*len(again), tStat.Round(time.Microsecond))

	// The bbolt write: every file's chunks, read back from the store the build wrote, put
	// into a fresh store in the same temp directory — one PutFileChunks per file, each timed.
	dbPath := filepath.Join(dir, buildtimeNS, "@"+buildtimeProj+".vector.db")
	src, oerr := vectorindex.Open(dbPath)
	if oerr != nil {
		t.Logf("[%s] SEAMS: the vector store at %s could not be opened for the bolt measurement: %v", arm, dbPath, oerr)
		return
	}
	defer src.Close()
	paths, err := src.FilePaths()
	require.NoError(t, err)
	dimsStr, _ := src.Dimensions()
	dims := 0
	fmt.Sscanf(dimsStr, "%d", &dims)
	dst, err := vectorindex.Create(filepath.Join(t.TempDir(), "@copy.vector.db"), buildtimeNS, buildtimeProj, model, dims)
	require.NoError(t, err)
	defer dst.Close()
	var puts []time.Duration
	storedChunks := 0
	for p := range paths {
		chunks, cerr := src.FileChunks(p)
		require.NoError(t, cerr)
		storedChunks += len(chunks)
		h := sha256.Sum256(again[p])
		t0 = time.Now()
		require.NoError(t, dst.PutFileChunks(p, h[:], chunks))
		puts = append(puts, time.Since(t0))
	}
	var putSum time.Duration
	for _, d := range puts {
		putSum += d
	}
	t.Logf("[%s] SEAMS: bbolt PutFileChunks ×%d files (%d chunks of %d dims) into a fresh store: sum %s, per put %s",
		arm, len(puts), storedChunks, dims, putSum.Round(time.Microsecond), buildtimeQuantiles(puts))

	if int(embedded) != target || failed != 0 {
		t.Errorf("[%s] the build did not complete: %d of %d embedded, %d failed, within %s — the measurement above is of what did run",
			arm, embedded, target, failed, budget)
	}
}

// TestDiagBuildTime_StandIn is the hermetic arm: the same build against a loopback endpoint
// that answers every request after a fixed delay and counts what it has inside, through
// llm.NewEmbedder — the queue with its default consumer count, the client, the wire — and
// the same wrappers the gate uses.
func TestDiagBuildTime_StandIn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagBuildTime_StandIn")()
	endpoint := &buildtimeEndpoint{delay: buildtimeStandInDelay}
	srv := httptest.NewServer(endpoint)
	t.Cleanup(srv.Close)
	// The SDK reads a key from the environment and sends it to whatever base URL it is
	// given. The endpoint is this test's own loopback server, which ignores it; the value
	// is the same inert placeholder the queue's own ceiling pin sets (embedqueue_test.go).
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	built, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: llm.ProviderOpenAI, BaseURL: srv.URL, Model: libbench.HashEmbedderModel,
		RequestTimeout: livecfg.DefaultRequestTimeout,
	})
	require.NoError(t, err)
	if c, ok := built.(io.Closer); ok {
		t.Cleanup(func() { _ = c.Close() })
	}
	t.Logf("[stand-in] endpoint: loopback %s answering after a fixed %s; embedder: llm.NewEmbedder over it with EmbedInFlight unset (the default, %d)", srv.URL, buildtimeStandInDelay, llm.DefaultEmbedInFlight)
	rec := &buildtimeRecorder{inner: built}
	cache := libbench.NewVectorCache()
	caching := libbench.NewCachingEmbedder(rec, cache)
	caching.SetIdentity("stand-in:" + libbench.HashEmbedderModel)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	buildtimeMeasure(t, ctx, "stand-in", caching, rec, cache, endpoint, libbench.HashEmbedderModel, 10*time.Minute)
}

// TestDiagBuildTime_Live is the one live arm: the configured embedder through
// llm.NewEmbedder with the ceiling buildTrialEnv gives it, behind the same wrappers the
// fused-reach gate uses. Inert unless SHOKA_BUILDTIME_LIVE is set in the invocation.
func TestDiagBuildTime_Live(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagBuildTime_Live")()
	if os.Getenv("SHOKA_BUILDTIME_LIVE") == "" {
		t.Skip("SHOKA_BUILDTIME_LIVE unset — one live build-time measurement, declared in the invocation; not part of the gate")
	}
	const unchecked = "where a cold build of the generated corpus spends its time against the configured embedder, and how many requests it has in flight"
	bcfg, source := testEmbedderBackend(t, unchecked)
	ceiling := bcfg.RequestTimeout
	if ceiling == 0 {
		// The resolution the gate applies (reach_fused_livegate_test.go's timedEmbedder) and
		// the server applies for an omitted key: the same declaration, here given to the
		// client so it starts at dispatch.
		ceiling = livecfg.DefaultRequestTimeout
	}
	built, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: bcfg.EmbedderProvider(), BaseURL: bcfg.EmbedderBaseURL(), Model: bcfg.EmbedModel, RequestTimeout: ceiling,
	})
	require.NoError(t, err)
	if c, ok := built.(io.Closer); ok {
		t.Cleanup(func() { _ = c.Close() })
	}
	t.Logf("[live] embedder: provider=%q model=%q at %s, from %s; request ceiling %s; EmbedInFlight unset (the default, %d)", bcfg.Provider, bcfg.EmbedModel, livecfg.Origin(bcfg.BaseURL), source, ceiling, llm.DefaultEmbedInFlight)
	rec := &buildtimeRecorder{inner: built}
	cache := libbench.NewVectorCache()
	caching := libbench.NewCachingEmbedder(rec, cache)
	caching.SetIdentity(fmt.Sprintf("%s:%s:%s:%s", source, bcfg.Provider, bcfg.BaseURL, bcfg.EmbedModel))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	buildtimeMeasure(t, ctx, "live", caching, rec, cache, nil, bcfg.EmbedModel, 40*time.Minute)
}
