package librariansrc_test

// Where the index build's time actually goes (2026-08-30 directive
// "where-the-build-spends-its-time").
//
// b2c20aaa §4 reported a cold build of the 157-document generated corpus reaching 119
// documents in the 180 seconds libbench.waitEmbeddings allows — about 1.5 s a document,
// against an endpoint that answers a one-word embedding in under a third of one. Neither
// the endpoint's one-word latency nor the queue's bound of two explains that, and nobody
// had measured our own path. This does, with every interval RECORDED rather than averaged:
//
//   - the corpus write (one WriteFileVersioned per document, each a git commit) and the
//     WAL drain;
//   - the embedding calls, one record per request: when it was issued, when its response
//     came back, how many texts it carried and how many bytes;
//   - the completion of each document, from the store's own counter polled every
//     millisecond, so the time between two completions less the requests inside it is
//     what our side spent on that document;
//   - the readiness wait (hybrid search until it stops reporting Degraded);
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
//   - TestDiagBuildTime_StandIn — hermetic. libbench.HashEmbedder behind the same wrappers
//     the fused-reach gate uses (an array surface, the recorder, libbench.CachingEmbedder).
//     It cannot say what the endpoint costs; it says what our side costs with the endpoint
//     removed — the floor of the out-of-call time.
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
// Nothing here changes a constant, a batch size, a worker count or the queue's bound; it
// measures, and it asserts nothing about a number.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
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
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

const (
	buildtimeCase = "generated-compound"
	buildtimeNS   = "buildtime"
	buildtimeProj = "corpus"
)

// buildtimeRequest is one embedding request as the worker issued it. Offsets are from the
// recorder's origin — set just before the probe — so requests lie on the same axis as the
// document completions.
type buildtimeRequest struct {
	n     int
	start time.Duration
	end   time.Duration
	texts int
	bytes int
	key   string // over the texts in order; matches the census's per-batch keys
	err   error
}

func (r buildtimeRequest) wall() time.Duration { return r.end - r.start }

func buildtimeKey(texts []string) string {
	h := sha256.New()
	for _, t := range texts {
		h.Write([]byte(t))
		h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// buildtimeRecorder times every request BELOW the cache and ABOVE the client. What it
// records is a request that was actually issued — a cache miss — from the call into the
// embedder to its return: for the live arm that is the queue's hand-off plus the provider's
// round trip, for the stand-in it is the hash and nothing else.
type buildtimeRecorder struct {
	inner  llm.Embedder
	mu     sync.Mutex
	origin time.Time
	reqs   []buildtimeRequest
}

func (r *buildtimeRecorder) setOrigin(at time.Time) {
	r.mu.Lock()
	r.origin = at
	r.mu.Unlock()
}

func (r *buildtimeRecorder) record(start, end time.Time, texts []string, err error) {
	n := 0
	for _, t := range texts {
		n += len(t)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reqs = append(r.reqs, buildtimeRequest{
		n: len(r.reqs) + 1, start: start.Sub(r.origin), end: end.Sub(r.origin),
		texts: len(texts), bytes: n, key: buildtimeKey(texts), err: err,
	})
}

func (r *buildtimeRecorder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	start := time.Now()
	v, err := r.inner.Embed(ctx, text)
	r.record(start, time.Now(), []string{text}, err)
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
	r.record(start, time.Now(), texts, err)
	return v, err
}

func (r *buildtimeRecorder) snapshot() []buildtimeRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]buildtimeRequest(nil), r.reqs...)
}

// buildtimeBatchHash gives the stand-in the array surface the live embedder has, so the
// worker takes the same branch of embedChunks in both arms — a request of up to sixteen
// texts, not sixteen requests of one.
type buildtimeBatchHash struct{ libbench.HashEmbedder }

func (h buildtimeBatchHash) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	out := make([]*vector.EvaluationVector, 0, len(texts))
	for _, t := range texts {
		v, err := h.Embed(ctx, t)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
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
// derived max_bytes, and the key of each request embedChunks will send for it — batches of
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

func buildtimeCensus(files map[string][]byte, maxBytes, batch int) ([]buildtimeDoc, map[string]buildtimeBatchRef) {
	docs := make([]buildtimeDoc, 0, len(files))
	byKey := make(map[string]buildtimeBatchRef)
	for path, content := range files {
		chunks := chunking.SplitHeadings(string(content), maxBytes)
		d := buildtimeDoc{path: path, bytes: len(content), chunks: len(chunks)}
		nb := (len(chunks) + batch - 1) / batch
		for start := 0; start < len(chunks); start += batch {
			end := min(start+batch, len(chunks))
			texts := make([]string, 0, end-start)
			for _, ch := range chunks[start:end] {
				texts = append(texts, ch.Text)
			}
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

// vectorEmbedBatch is storage's constant, repeated here only to simulate the split for
// matching requests to documents; the census's batch count is checked against what the
// worker actually sent, so a divergence is reported rather than assumed away.
const buildtimeBatch = 16

// buildtimeMeasure is the build, with the stopwatch at every seam. e is what the store is
// configured with (the caching wrapper, as in the gate); rec is the recorder beneath it.
func buildtimeMeasure(t *testing.T, ctx context.Context, arm string, e llm.Embedder, rec *buildtimeRecorder, cache *libbench.VectorCache, model string, budget time.Duration) {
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
	require.True(t, s.WaitForWAL(120*time.Second), "WAL drain timeout")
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
	t.Logf("[%s] configured: model %q, derived max_bytes %d, model identity %q", arm, model, status.MaxBytes, status.ModelIdentity)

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
		"embedChunks will send %d requests (batches of %d per FILE, %d file(s) need more than one); chunks per doc: %s",
		arm, len(docs), totalBytes, totalChunks, status.MaxBytes, expectedReqs, buildtimeBatch, over, strings.Join(hist, ", "))

	// 4. The build: StartVectorWorker, then the store's own counter polled every
	//    millisecond, so each document's completion is on the record.
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	buildStart := time.Now()
	buildOff := buildStart.Sub(rec.origin)
	s.StartVectorWorker(wctx, 0)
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

	// 5. The readiness wait, as waitVectorReady: a hybrid search every 200ms until it stops
	//    reporting Degraded.
	readyStart := time.Now()
	readyErr := error(nil)
	readyPolls := 0
	for {
		readyPolls++
		res, serr := s.SearchFilesHybrid(wctx, buildtimeNS, buildtimeProj, "readiness probe", "content", 1, "", "")
		if serr == nil && !res.Degraded {
			break
		}
		readyErr = serr
		if time.Since(readyStart) > 120*time.Second {
			readyErr = fmt.Errorf("still degraded after 120s (last error %v)", serr)
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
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
	var inCall time.Duration
	var walls []time.Duration
	batchHist := map[int]int{}
	reqBytes := 0
	unmatched := 0
	for _, r := range buildReqs {
		inCall += r.wall()
		walls = append(walls, r.wall())
		batchHist[r.texts]++
		reqBytes += r.bytes
		if _, ok := byKey[r.key]; !ok {
			unmatched++
		}
	}
	buildWall := buildEnd.Sub(buildStart)
	t.Logf("[%s] BUILD: %d of %d documents embedded, %d failed, in %s (the worker was started at +%s on the request axis; %d polls at 1ms)",
		arm, embedded, target, failed, buildWall.Round(time.Millisecond), buildOff.Round(time.Millisecond), polls)
	t.Logf("[%s] IN-CALL: %d requests, %d texts, %d bytes; summed wall inside the embedding call %s = %.1f%% of the build; per request %s",
		arm, len(buildReqs), func() int {
			n := 0
			for _, r := range buildReqs {
				n += r.texts
			}
			return n
		}(), reqBytes, inCall.Round(time.Millisecond), 100*float64(inCall)/float64(buildWall), buildtimeQuantiles(walls))
	t.Logf("[%s] OUT-OF-CALL: %s = %.1f%% of the build — everything the build did that was not inside an embedding request",
		arm, (buildWall - inCall).Round(time.Millisecond), 100*float64(buildWall-inCall)/float64(buildWall))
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
	t.Logf("[%s] READY: hybrid search undegraded after %s (%d probe(s) at 200ms; err=%v)", arm, readyEnd.Sub(readyStart).Round(time.Millisecond), readyPolls, readyErr)
	hits, misses, entries := cache.Stat()
	t.Logf("[%s] CACHE: %d hits, %d misses, %d distinct vectors (hit rate %.3f) — the probe is one miss", arm, hits, misses, entries, cache.HitRate())
	if len(probeReqs) > 0 {
		t.Logf("[%s] PROBE request(s) before the build: %d, wall %s", arm, len(probeReqs), buildtimeMS(probeReqs[0].wall()))
	}

	// Per document: the interval between consecutive completions, the requests that fell
	// inside it, and the remainder. The worker is one goroutine and embedChunks is
	// sequential, so the requests between two completions are the later document's.
	t.Logf("[%s] PER DOCUMENT (completion order — the worker's map-walk order, not path order):", arm)
	t.Logf("[%s]   %4s %10s %9s %9s %9s %4s %5s %7s  %s", arm, "#", "at", "interval", "in-call", "out", "reqs", "texts", "bytes", "path")
	prev := buildOff
	ri := 0
	var outs, intervals []time.Duration
	for i, cpl := range completions {
		if cpl.embedded == 0 && cpl.failed == 0 {
			continue
		}
		var in time.Duration
		n, texts, bytes := 0, 0, 0
		path := "?"
		for ri < len(buildReqs) && buildReqs[ri].end <= cpl.at {
			r := buildReqs[ri]
			in += r.wall()
			n++
			texts += r.texts
			bytes += r.bytes
			if ref, ok := byKey[r.key]; ok {
				if ref.of > 1 {
					path = fmt.Sprintf("%s [batch %d/%d]", ref.path, ref.batch, ref.of)
				} else {
					path = ref.path
				}
			}
			ri++
		}
		interval := cpl.at - prev
		out := interval - in
		outs = append(outs, out)
		intervals = append(intervals, interval)
		label := fmt.Sprintf("%d", cpl.embedded)
		if cpl.failed > 0 {
			label = fmt.Sprintf("%d+%dF", cpl.embedded, cpl.failed)
		}
		t.Logf("[%s]   %4s %10s %9s %9s %9s %4d %5d %7d  %s", arm, label, buildtimeMS(cpl.at-buildOff), buildtimeMS(interval), buildtimeMS(in), buildtimeMS(out), n, texts, bytes, path)
		prev = cpl.at
		_ = i
	}
	t.Logf("[%s] PER-DOCUMENT interval %s; out-of-call per document %s", arm, buildtimeQuantiles(intervals), buildtimeQuantiles(outs))
	if ri < len(buildReqs) {
		t.Logf("[%s] %d request(s) completed after the last recorded completion (a document the deadline cut off, or the probe of the readiness wait)", arm, len(buildReqs)-ri)
	}

	// Every request, on the record.
	t.Logf("[%s] PER REQUEST (all %d):", arm, len(buildReqs))
	t.Logf("[%s]   %4s %10s %9s %5s %7s  %s", arm, "#", "start", "wall", "texts", "bytes", "document")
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
		t.Logf("[%s]   %4d %10s %9s %5d %7d  %s%s", arm, r.n, buildtimeMS(r.start-buildOff), buildtimeMS(r.wall()), r.texts, r.bytes, path, errs)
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
		nChunks += len(chunking.SplitHeadings(string(content), status.MaxBytes))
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
	t.Logf("[%s] SEAMS (direct, %d files): walk+read %s; SplitHeadings ×%d files → %d chunks %s; sha256 ×%d %s; os.Stat ×%d (two per file, as vectorEmbed's presence guard) %s",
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

// TestDiagBuildTime_StandIn is the hermetic arm: the same build with the endpoint replaced
// by libbench.HashEmbedder, so the out-of-call figure is our side alone.
func TestDiagBuildTime_StandIn(t *testing.T) {
	rec := &buildtimeRecorder{inner: buildtimeBatchHash{}}
	cache := libbench.NewVectorCache()
	caching := libbench.NewCachingEmbedder(rec, cache)
	caching.SetIdentity("stand-in:" + libbench.HashEmbedderModel)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	buildtimeMeasure(t, ctx, "stand-in", caching, rec, cache, libbench.HashEmbedderModel, 10*time.Minute)
}

// TestDiagBuildTime_Live is the one live arm: the configured embedder through
// llm.NewEmbedder with the ceiling buildTrialEnv gives it, behind the same wrappers the
// fused-reach gate uses. Inert unless SHOKA_BUILDTIME_LIVE is set in the invocation.
func TestDiagBuildTime_Live(t *testing.T) {
	if os.Getenv("SHOKA_BUILDTIME_LIVE") == "" {
		t.Skip("SHOKA_BUILDTIME_LIVE unset — one live build-time measurement, declared in the invocation; not part of the gate")
	}
	const unchecked = "where a cold build of the generated corpus spends its time against the configured embedder"
	bcfg, source := testEmbedderBackend(t, unchecked)
	ceiling := bcfg.RequestTimeout
	if ceiling == 0 {
		// The resolution the gate applies (reach_fused_livegate_test.go's timedEmbedder) and
		// the server applies for an omitted key: the same declaration, here given to the
		// client so it starts at dispatch.
		ceiling = livecfg.DefaultRequestTimeout
	}
	built, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: bcfg.Provider, BaseURL: bcfg.BaseURL, Model: bcfg.EmbedModel, RequestTimeout: ceiling,
	})
	require.NoError(t, err)
	if c, ok := built.(io.Closer); ok {
		t.Cleanup(func() { _ = c.Close() })
	}
	t.Logf("[live] embedder: provider=%q model=%q at %s, from %s; request ceiling %s", bcfg.Provider, bcfg.EmbedModel, livecfg.Origin(bcfg.BaseURL), source, ceiling)
	rec := &buildtimeRecorder{inner: built}
	cache := libbench.NewVectorCache()
	caching := libbench.NewCachingEmbedder(rec, cache)
	caching.SetIdentity(fmt.Sprintf("%s:%s:%s:%s", source, bcfg.Provider, bcfg.BaseURL, bcfg.EmbedModel))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()
	buildtimeMeasure(t, ctx, "live", caching, rec, cache, bcfg.EmbedModel, 40*time.Minute)
}
