package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the multi-second `time.After` in every select is a HANG bound on an in-process
// handoff: a sweep goroutine reaching a channel, whose worst measured latency here is
// testspan.InProcessLatency (81µs under -race), after at most one WAL drain, whose worst
// measured value is storage.walDrainMeasured (9.581s, from 738 instrumented drains on
// 2026-09-11). It cannot be reached by a slow pass, only by one that stopped, and no
// recorded run has reached it.
//
// NOT A CEILING — a sub-second `time.After` that follows a negative check is how long the
// test is willing to say the thing did NOT happen. That number is part of the subject.

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeEmbedder is a test embedder that returns a deterministic vector.
type fakeEmbedder struct {
	mu         sync.Mutex
	calls      int
	failNext   bool
	failAll    bool
	dimensions int
	// onCall runs after each successful call count is recorded, holding the lock
	// released — so it may itself call back into the store (e.g. SetVectorConfig)
	// without deadlocking. Used by TestVector_ConfigClearedMidPass_LogsOnce to
	// clear the configuration partway through a pass (open.md item DR).
	onCall func(n int)
}

func newFakeEmbedder(dims int) *fakeEmbedder {
	return &fakeEmbedder{dimensions: dims}
}

func (f *fakeEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	// item AD's once-per-config probe (probeConfigOnce) calls Embed exactly as a chunk
	// does — but it is not a chunk, and this fixture's calls/onCall are a claim about
	// DOCUMENT traffic, so the probe is answered without joining either.
	if isTruncationProbeText(text) {
		vec := make([]float64, f.dimensions)
		for i := range vec {
			if i < len(text) {
				vec[i] = float64(text[i]) / 255.0
			}
		}
		return vector.New(vec)
	}
	f.mu.Lock()
	f.calls++
	n := f.calls
	onCall := f.onCall
	failAll := f.failAll
	failNext := f.failNext
	if failNext {
		f.failNext = false
	}
	f.mu.Unlock()

	if onCall != nil {
		onCall(n)
	}
	if failAll {
		return nil, errors.New("simulated persistent failure")
	}
	if failNext {
		return nil, context.DeadlineExceeded
	}
	vec := make([]float64, f.dimensions)
	for i := range vec {
		if i < len(text) {
			vec[i] = float64(text[i]) / 255.0
		}
	}
	return vector.New(vec)
}

func (f *fakeEmbedder) callCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func (f *fakeEmbedder) setFailNext() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.failNext = true
}

func setupVectorStore(t *testing.T) (*FSGitStorage, *fakeEmbedder) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	embedder := newFakeEmbedder(4)
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder:   embedder,
		Model:      "test-model",
		Dimensions: 4,
	})

	// Join the vector worker before t.TempDir() removes the directory it writes into.
	//
	// Registered AFTER newStore's own cleanups, so LIFO gives the order this needs:
	// the test's `defer cancel()` runs first, then this join, then s.Close(), then the
	// TempDir removal. Without it, cancel() only signals the loop and RemoveAll can catch
	// it mid-write — "directory not empty", which is what
	// TestVector_WriteEnqueuesAndWorkerProcesses hit once in a 30-run gate.
	//
	// Bounded rather than a bare Wait(): a test that starts the worker on a context it
	// never cancels would otherwise hang here, and a hang is a worse failure than a
	// message naming the goroutine that would not leave.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if !s.WaitVectorWorkerStopped(ctx) {
			t.Error("vector worker did not exit after its context was cancelled; " +
				"TempDir cleanup would race its writes")
		}
	})
	return s, embedder
}

// waitVecProgress blocks until pred(VectorCounters) is true, waking on each
// vector-worker progress signal (notifyVecProgress) rather than racing a fixed
// wall-clock deadline against goroutine scheduling. The timeout is only a
// hang-detection safety net, not the primary wait mechanism: under
// -race -count=30 the worker goroutine can be scheduled late, so we wait on the
// signal and fail only if the worker makes NO progress for a generous window.
//
// The current progress channel is captured BEFORE the counters are read, so a
// change that races the predicate check still delivers a wakeup on the captured
// channel — no update can be missed.
func waitVecProgress(t *testing.T, s *FSGitStorage, pred func(enq, drop, emb, fail, faildel, reb int64) bool, msg string) {
	t.Helper()
	const safetyNet = 60 * time.Second
	timeout := time.After(safetyNet)
	for {
		ch := s.vecProgressChan()
		if pred(s.VectorCounters()) {
			return
		}
		select {
		case <-ch:
			// A counter changed — re-check the predicate.
		case <-timeout:
			enq, drop, emb, fail, faildel, reb := s.VectorCounters()
			t.Fatalf("%s (safety-net timeout after %s; counters enq=%d drop=%d emb=%d fail=%d faildel=%d reb=%d sweepRuns=%d)",
				msg, safetyNet, enq, drop, emb, fail, faildel, reb, s.VectorSweepRuns())
		}
	}
}

// waitForSweep waits until at least n vector reconcile passes have fully
// COMPLETED (not merely started) — so the initial sweep's working-tree walk has
// finished before the caller writes, preventing a file being processed twice
// (once by the still-running sweep, once by the write queue).
func waitForSweep(t *testing.T, s *FSGitStorage, n int64) {
	t.Helper()
	waitVecProgress(t, s, func(_, _, _, _, _, _ int64) bool {
		return s.vecSweepsDone.Load() >= n
	}, fmt.Sprintf("timeout waiting for completed sweeps >= %d", n))
}

// waitForVectorEmbedded waits until at least n successful embeddings are stored.
func waitForVectorEmbedded(t *testing.T, s *FSGitStorage, n int) {
	t.Helper()
	waitVecProgress(t, s, func(_, _, emb, _, _, _ int64) bool {
		return int(emb) >= n
	}, fmt.Sprintf("timeout waiting for vector embeds >= %d", n))
}

// waitForVectorProcessed waits until at least n items have been processed
// (embedded + failed).
func waitForVectorProcessed(t *testing.T, s *FSGitStorage, n int) {
	t.Helper()
	waitVecProgress(t, s, func(_, _, emb, fail, _, _ int64) bool {
		return int(emb+fail) >= n
	}, fmt.Sprintf("timeout waiting for vector processed (embedded+failed) >= %d", n))
}

func TestVector_WriteEnqueuesAndWorkerProcesses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_WriteEnqueuesAndWorkerProcesses")()
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0) // no periodic sweep
	joinAtCleanup(t, s, cancel)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello world", nil)
	require.NoError(t, err)

	waitForVectorEmbedded(t, s, 1)

	// Verify vector was stored
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	chunks, err := st.FileChunks("a.md")
	require.NoError(t, err)
	require.NotEmpty(t, chunks)
	assert.Equal(t, 4, chunks[0].Vector().Width())
}

func TestVector_DeleteRemovesEntry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_DeleteRemovesEntry")()
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// Wait for the initial sweep to finish before writing, so its working-tree
	// walk cannot re-enqueue a.md and re-embed it AFTER the delete below (a
	// double-process race that flaked this test under -race -count=30). Mirrors
	// TestVector_MoveDeletesSourceEnqueuesDest.
	waitForSweep(t, s, 1)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "content", nil)
	require.NoError(t, err)
	waitForVectorEmbedded(t, s, 1)

	// Delete the file
	require.NoError(t, s.Delete(context.Background(), "sess", "ns", "proj", "a.md", nil))

	// vectorDelete is synchronous — verify immediately
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found, err := st.FileHash("a.md")
	require.NoError(t, err)
	assert.False(t, found)
}

func TestVector_MoveDeletesSourceEnqueuesDest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_MoveDeletesSourceEnqueuesDest")()
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// Wait for initial sweep to complete (empty project, fast)
	waitForSweep(t, s, 1)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "src.md", "body", nil)
	require.NoError(t, err)
	waitForVectorEmbedded(t, s, 1)

	_, _, err = s.Move(context.Background(), "sess", "ns", "proj", "src.md", "dst.md", nil)
	require.NoError(t, err)

	// Wait (on the worker's progress signal, not a wall-clock deadline) until the
	// moved dest file appears in the store — deterministic under -race -count=30,
	// where the old fixed 5s disk-poll could flake.
	waitVecProgress(t, s, func(_, _, _, _, _, _ int64) bool {
		st := s.vectorForRead("ns", "proj")
		if st == nil {
			return false
		}
		_, found, _ := st.FileHash("dst.md")
		return found
	}, "timeout waiting for dst.md to appear in vector index")

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)

	// Source should be gone (vectorDelete is synchronous, ran before enqueue)
	_, found, _ := st.FileHash("src.md")
	assert.False(t, found)

	// Dest confirmed above
	_, found, _ = st.FileHash("dst.md")
	assert.True(t, found)
}

func TestVector_NotConfigured_WritePathUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_NotConfigured_WritePathUnchanged")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	// No SetVectorConfig — vector indexing disabled

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)

	// No vector store should exist
	st := s.vectorForRead("ns", "proj")
	assert.Nil(t, st)
}

func TestVector_EmbedFailure_DoesNotCrash(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_EmbedFailure_DoesNotCrash")()
	s, embedder := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// Wait for initial sweep (empty project)
	waitForSweep(t, s, 1)

	// Baseline the failure counter BEFORE arming the failure and writing. Capturing
	// it after the write races the worker: under load it may already have processed
	// a.md and bumped vecFailedEmbed, so a post-write baseline would leave the wait
	// watching for a second bump that never comes (the real root cause of the
	// original -count=30 flake — a bigger timeout would not have fixed it).
	_, _, _, baseFailed, _, _ := s.VectorCounters()

	// RESTATED 2026-09-04 (narrow-and-retry, open.md BK). This used to arm a ONE-SHOT
	// failure, and a one-shot failure no longer fails the file: a request that comes back
	// an error is now retried at narrower widths (embedNarrowed), and the second request
	// succeeds. What this test is about is the WRITE surviving an embed that fails, so the
	// failure has to be one no retry can get past.
	embedder.mu.Lock()
	embedder.failAll = true
	embedder.mu.Unlock()
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)

	// Wait for the worker to process the write (embedding will fail). Wait on the
	// worker's progress signal, not a fixed wall-clock deadline, so CPU
	// starvation under -race -count=30 cannot produce a false timeout.
	waitVecProgress(t, s, func(_, _, _, failed, _, _ int64) bool {
		return failed > baseFailed
	}, "timeout waiting for embed failure")

	// The write succeeded even though embedding failed
	content, err := s.ReadFile("ns", "proj", "a.md")
	require.NoError(t, err)
	assert.Equal(t, "hello", content)

	// Vector entry should not exist (embed failed)
	st := s.vectorForRead("ns", "proj")
	if st != nil {
		_, found, _ := st.FileHash("a.md")
		assert.False(t, found)
	}
}

// TestVector_EmbedFailure_IsCountedOnceAndAWaiterTakingItsBaselineLateWaitsForever pins why
// TestVector_EmbedFailure_DoesNotCrash takes its baseline BEFORE it writes (bf926c0).
//
// The old shape took the baseline after the write. A test goroutine that ran late took it after
// the worker had already counted the failure, and then waited for a second failure that never
// came. That is not a race to repeat but a fact about the counter, held here by making the test
// goroutine as late as it can be: it does nothing until the worker has finished the file. Then
// (1) the counter moved by exactly one for the one failed write, and (2) a baseline taken now
// would already include that failure, so "failed > baseline" is false and stays false - the
// state the old shape waited in. A counter that did not count the failure, or counted it twice,
// fails (1).
func TestVector_EmbedFailure_IsCountedOnceAndAWaiterTakingItsBaselineLateWaitsForever(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_EmbedFailure_IsCountedOnceAndAWaiterTakingItsBaselineLateWaitsForever")()
	s, embedder := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)
	waitForSweep(t, s, 1)

	_, _, _, before, _, _ := s.VectorCounters()
	embedder.mu.Lock()
	embedder.failAll = true
	embedder.mu.Unlock()
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)

	// The test goroutine is "late": it waits for the worker to be done with the file first.
	waitVecProgress(t, s, func(_, _, _, failed, _, _ int64) bool { return failed > before }, "the failed embed was never counted")

	_, _, _, after, _, _ := s.VectorCounters()
	require.Equal(t, before+1, after, "one failed write must be counted exactly once")
	lateBaseline := after // what the old shape read, after the worker had finished
	_, _, _, now, _, _ := s.VectorCounters()
	require.False(t, now > lateBaseline, "a baseline taken after the failure has no failure left to wait for")
}

func TestVector_ModelChange_DiscardsStore(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_ModelChange_DiscardsStore")()
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// Wait for initial sweep to finish (empty project, fast)
	waitForSweep(t, s, 1)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)
	waitForVectorEmbedded(t, s, 1)

	// Verify it's stored with the correct model
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	require.NoError(t, st.CheckModel("test-model", 4))

	// Simulate model change: replace the store with one tagged "old-model"
	p := s.vectorPath("ns", "proj")
	s.removeVectorFile("ns", "proj")
	st2, err := vectorindex.Create(p, "ns", "proj", "old-model", 4)
	require.NoError(t, err)
	require.NoError(t, st2.PutFileChunks("a.md", []byte("h"),
		[]document.Chunk{mustStoredChunk(t, "z.md", 0, document.Span{}, []float64{1, 2, 3, 4})}))
	s.registerVectorStore("ns", "proj", st2)

	// Write again — the worker detects model mismatch and discards the store
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "b.md", "world", nil)
	require.NoError(t, err)

	// Wait on the worker's progress signal (not a wall-clock deadline) until the
	// rebuilds counter ticks — the worker bumps it AFTER discarding the store, so
	// once reb>=1 the on-disk file is already gone. This is deterministic under
	// -race -count=30 load, where the old fixed 5s disk-poll flaked.
	waitVecProgress(t, s, func(_, _, _, _, _, reb int64) bool { return reb >= 1 },
		"timeout waiting for model mismatch discard")

	_, openErr := vectorindex.Open(p)
	require.ErrorIs(t, openErr, vectorindex.ErrNotFound)
}

func TestVector_SiblingRegistered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_SiblingRegistered")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	paths := s.siblingDBPaths("ns", "proj")
	found := false
	for _, p := range paths {
		if p == s.vectorPath("ns", "proj") {
			found = true
			break
		}
	}
	assert.True(t, found, "vector.db must be in siblingDBPaths")
}

func TestVector_SetVectorConfig_ModelChange_DiscardsHandles(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_SetVectorConfig_ModelChange_DiscardsHandles")()
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// Let the initial sweep finish first so it cannot re-embed a.md after the
	// model swap below (double-process race under -race -count=30).
	waitForSweep(t, s, 1)

	// Write a file so the vector store is opened
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)
	waitForVectorEmbedded(t, s, 1)

	// Verify store is in memory
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)

	// Swap to a different model via SetVectorConfig
	newEmbedder := newFakeEmbedder(8)
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder:   newEmbedder,
		Model:      "new-model",
		Dimensions: 8,
	})

	// In-memory handles should be gone (discarded on model change)
	st2 := s.vectorForRead("ns", "proj")
	// The old store handle was closed; vectorForRead tries to open from disk but
	// the on-disk file has the old model — it opens fine but CheckModel will fail
	// when the sweep or next write hits it. The key point: the in-memory registry
	// was cleared.
	if st2 != nil {
		err = st2.CheckModel("new-model", 8)
		assert.ErrorIs(t, err, vectorindex.ErrModelMismatch,
			"old on-disk store should not match new model")
	}
}

func TestVector_SetVectorConfig_Deactivate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_SetVectorConfig_Deactivate")()
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// Wait for initial sweep + write embed to settle
	waitForSweep(t, s, 1)
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)
	waitForVectorEmbedded(t, s, 1)

	// Record embed count, then deactivate
	baseEnqueued, _, baseEmbedded, _, _, _ := s.VectorCounters()
	s.SetVectorConfig(nil)

	// Write should not enqueue anything. Enqueueing is synchronous in Write (vectorEnqueue), so
	// the counter is final when Write returns: nothing was queued, hence nothing for the worker
	// to process, however long it is given. (This used to sleep 50 ms and count embeds.)
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "b.md", "world", nil)
	require.NoError(t, err)

	enqueued, _, embedded, _, _, _ := s.VectorCounters()
	assert.Equal(t, baseEnqueued, enqueued, "a write after deactivation enqueues nothing")
	assert.Equal(t, baseEmbedded, embedded, "no new embeds after deactivation")
}

func TestVector_SetVectorConfig_Activate_OnReload(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_SetVectorConfig_Activate_OnReload")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	// Not configured at startup — write should not enqueue

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)

	// Now activate via SetVectorConfig + StartVectorWorker (as the reload would)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	embedder := newFakeEmbedder(4)
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder:   embedder,
		Model:      "test-model",
		Dimensions: 4,
	})
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	// The initial reconcile should vectorize the pre-existing "a.md"
	waitForVectorEmbedded(t, s, 1)

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found, _ := st.FileHash("a.md")
	assert.True(t, found, "pre-existing file should be vectorized by initial sweep")
}

func TestVector_InitialSweep_VectorizesPreExistingFiles(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_InitialSweep_VectorizesPreExistingFiles")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	// Write files BEFORE classifier is configured
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "doc1.md", "first document", nil)
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "doc2.md", "second document", nil)
	require.NoError(t, err)

	// Now configure and start the worker
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder:   newFakeEmbedder(4),
		Model:      "test-model",
		Dimensions: 4,
	})
	s.StartVectorWorker(ctx, 0) // interval=0 means no periodic sweep; initial sweep still runs
	joinAtCleanup(t, s, cancel)

	// Both pre-existing files should be vectorized by the initial reconcile
	waitForVectorEmbedded(t, s, 2)

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found1, _ := st.FileHash("doc1.md")
	_, found2, _ := st.FileHash("doc2.md")
	assert.True(t, found1, "doc1.md should be vectorized")
	assert.True(t, found2, "doc2.md should be vectorized")
}

// RE-PINNED 2026-09-08 (open.md CN), and renamed with what it now asserts.
//
// It was TestVector_SweepAbortsAfterConsecutiveFailures, and it asserted the count: over
// an endpoint failing every request, the pass stopped after exactly
// `vectorSweepConsecFailLimit` files at `1 + vectorNarrowAttempts` requests each, and
// `VectorSweepAborts` was 1. That is no longer right, and the reason is the fixture's own:
// this embedder ANSWERS every request — `errors.New("simulated persistent failure")` is a
// verdict, not a failure to serve — and an endpoint that answers has not stopped serving.
// Stopping was the right response to exactly one of the five kinds of failure that reached
// that count (progress/2026-09-08-what-the-sweep-stops-on.md §1.2) and this is not it.
//
// What it pins instead is the price the count used to cap and the corpus it used to cut
// short: every file is handed in, once, at the derived width plus the narrowing's bounded
// attempts, and the pass ends ordinarily having looked at the whole corpus.
func TestVector_ARefusingEndpointCostsOnePassOverTheWholeCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_ARefusingEndpointCostsOnePassOverTheWholeCorpus")()
	s, embedder := setupVectorStore(t)

	fileCount := 8
	for i := range fileCount {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("file%d.md", i), fmt.Sprintf("content %d", i), nil)
		require.NoError(t, err)
	}

	// Make ALL embeds fail persistently
	embedder.mu.Lock()
	embedder.failAll = true
	embedder.calls = 0
	embedder.mu.Unlock()

	// Run the sweep directly (not via the worker, to avoid the initial reconcile)
	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	// The per-file price is unchanged and is still counted here: each file is one chunk,
	// so it costs one request and then one per narrowing attempt before it is called a
	// failure — the price stated in embedNarrowed's comment (2026-09-04, open.md BK).
	perFile := 1 + vectorNarrowAttempts
	calls := embedder.callCount()
	assert.Equal(t, fileCount*perFile, calls,
		"the pass stopped short of the corpus: %d files at %d requests each is %d, got %d",
		fileCount, perFile, fileCount*perFile, calls)
	assert.Equal(t, int64(0), s.VectorSweepAborts(),
		"the pass was abandoned over an endpoint that answered every request")
	assert.Zero(t, s.vectorNeverReached("ns", "proj"),
		"the pass reported documents it never looked at, having looked at all of them")
}

// The complement, kept under its own name: a pass over an endpoint that serves everything
// asks it once per file and ends with nothing to report. It was written to pin that a
// success RESET the consecutive counter; there is no counter to reset, and what survives
// of its subject is that a healthy pass costs one request per file and abandons nothing.
// TestVector_ConfigClearedMidPass_LogsOnce is open.md item DR's proof: a
// configuration cleared partway through a pass, over a corpus of more than
// three documents, says once what it says — not once per remaining document.
func TestVector_ConfigClearedMidPass_LogsOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_ConfigClearedMidPass_LogsOnce")()
	s, embedder := setupVectorStore(t)

	// A lockedBuffer, not a bare bytes.Buffer (open.md item GO): a background
	// walworker commit goroutine, not yet joined when this test reads the log below,
	// calls s.log().Info/Warn (FSGitStorage.emit) into the same sink slog writes
	// through, and slog serialises neither side.
	buf := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug})))

	// Six documents: comfortably more than three, so a per-file warning would be
	// unmistakable from a once-per-pass one.
	for i := range 6 {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("f%d.md", i), fmt.Sprintf("content %d", i), nil)
		require.NoError(t, err)
	}

	// After the second successful embed, clear the configuration — vectorSubmit
	// embeds synchronously behind this stand-in, one file per reconcile-loop
	// iteration, so every file from the third on hits errVectorNotConfigured at
	// its own currentVecConfig() check.
	embedder.onCall = func(n int) {
		if n == 2 {
			s.SetVectorConfig(nil)
		}
	}

	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	logs := buf.String()
	got := strings.Count(logs, "vector sweep: configuration cleared mid-pass")
	assert.Equal(t, 1, got, "the mid-pass clear should be logged exactly once, not once per remaining document:\n%s", logs)
	assert.Zero(t, s.VectorSweepAborts(),
		"a cleared configuration is not the endpoint having stopped serving, and must not count as an abort")
}

func TestVector_SweepConsecFailResetOnSuccess(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_SweepConsecFailResetOnSuccess")()
	s, embedder := setupVectorStore(t)

	// Write several files
	for i := range 6 {
		_, err := s.Write(context.Background(), "sess", "ns", "proj",
			fmt.Sprintf("f%d.md", i), fmt.Sprintf("content %d", i), nil)
		require.NoError(t, err)
	}

	// Make embeds fail only intermittently (failNext resets after one failure).
	// Since map iteration is nondeterministic, we can't control which files fail.
	// Instead, verify that a full sweep with all embeds succeeding does NOT abort.
	embedder.mu.Lock()
	embedder.calls = 0
	embedder.mu.Unlock()

	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	calls := embedder.callCount()
	assert.Equal(t, 6, calls, "all files should be embedded when embedder succeeds")
	assert.Equal(t, int64(0), s.VectorSweepAborts(),
		"no aborts when all embeds succeed")
}

// RE-PINNED 2026-09-08 (open.md CN), and renamed.
//
// It was TestVector_FailedEmbed_RetriedOnNextSweep: a file the endpoint refused was handed
// in again by the next sweep, unchanged. That was right when every failure was one kind of
// thing; it is not right now, and the fixture is again what decides it. `failAll` returns
// `errors.New("simulated persistent failure")`, which is the endpoint ANSWERING — a verdict
// on that request. The same request would get the same answer, so it is not sent again, and
// paying the derived width plus three narrowing attempts for it every five minutes buys
// nothing (progress/2026-09-08-what-the-sweep-stops-on.md §5.2).
//
// The half of its subject that survives is the half that was about the store: a file the
// endpoint would not take is NOT in the index, and it is handed in again the moment the
// endpoint's answer stops applying to it. Here that is the endpoint changing its mind
// together with the file's content; the two classes' own pin — a verdict is remembered, a
// request that was not served is not — is in sweep_asks_the_door_test.go.
func TestVector_AnEndpointsVerdictStandsUntilTheContentChanges(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVector_AnEndpointsVerdictStandsUntilTheContentChanges")()
	s, embedder := setupVectorStore(t)

	_, err := s.Write(context.Background(), "sess", "ns", "proj", "retry.md", "will retry", nil)
	require.NoError(t, err)

	// First sweep: all embeds fail
	embedder.mu.Lock()
	embedder.failAll = true
	embedder.mu.Unlock()
	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	st := s.vectorForRead("ns", "proj")
	if st != nil {
		_, found, _ := st.FileHash("retry.md")
		assert.False(t, found, "file should not be in vector store after failed sweep")
	}

	// Second sweep: the endpoint would serve now, and is not asked — its verdict on this
	// content stands.
	embedder.mu.Lock()
	embedder.failAll = false
	embedder.calls = 0
	embedder.mu.Unlock()
	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	assert.Zero(t, embedder.callCount(),
		"the endpoint was asked again about content it had already given its verdict on")

	// The content changes, so the verdict is about a document this project no longer has.
	_, werr := s.Write(context.Background(), "sess", "ns", "proj", "retry.md", "rewritten entirely", nil)
	require.NoError(t, werr)
	embedder.mu.Lock()
	embedder.calls = 0
	embedder.mu.Unlock()
	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	assert.Equal(t, 1, embedder.callCount(), "the rewritten file was not handed in")
	st = s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found, _ := st.FileHash("retry.md")
	assert.True(t, found, "file should be in vector store after the content changed")
}
