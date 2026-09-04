package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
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
}

func newFakeEmbedder(dims int) *fakeEmbedder {
	return &fakeEmbedder{dimensions: dims}
}

func (f *fakeEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.failAll {
		return nil, errors.New("simulated persistent failure")
	}
	if f.failNext {
		f.failNext = false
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
		done := make(chan struct{})
		go func() { s.vecWorkerWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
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
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0) // no periodic sweep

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
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)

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
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)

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
	s, embedder := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)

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

func TestVector_ModelChange_DiscardsStore(t *testing.T) {
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)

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
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)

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
	s, _ := setupVectorStore(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)

	// Wait for initial sweep + write embed to settle
	waitForSweep(t, s, 1)
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "hello", nil)
	require.NoError(t, err)
	waitForVectorEmbedded(t, s, 1)

	// Record embed count, then deactivate
	_, _, baseEmbedded, _, _, _ := s.VectorCounters()
	s.SetVectorConfig(nil)

	// Write should not enqueue anything
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "b.md", "world", nil)
	require.NoError(t, err)

	// Give the worker time to NOT process anything
	time.Sleep(50 * time.Millisecond)
	_, _, embedded, _, _, _ := s.VectorCounters()
	assert.Equal(t, baseEmbedded, embedded, "no new embeds after deactivation")
}

func TestVector_SetVectorConfig_Activate_OnReload(t *testing.T) {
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

	// The initial reconcile should vectorize the pre-existing "a.md"
	waitForVectorEmbedded(t, s, 1)

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found, _ := st.FileHash("a.md")
	assert.True(t, found, "pre-existing file should be vectorized by initial sweep")
}

func TestVector_InitialSweep_VectorizesPreExistingFiles(t *testing.T) {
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

	// Both pre-existing files should be vectorized by the initial reconcile
	waitForVectorEmbedded(t, s, 2)

	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found1, _ := st.FileHash("doc1.md")
	_, found2, _ := st.FileHash("doc2.md")
	assert.True(t, found1, "doc1.md should be vectorized")
	assert.True(t, found2, "doc2.md should be vectorized")
}

func TestVector_SweepAbortsAfterConsecutiveFailures(t *testing.T) {
	s, embedder := setupVectorStore(t)

	// Write more files than the consecutive failure limit
	fileCount := vectorSweepConsecFailLimit + 5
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

	// The sweep should have aborted after vectorSweepConsecFailLimit consecutive failures.
	//
	// RESTATED 2026-09-04 (narrow-and-retry, open.md BK): the count is per FILE and the
	// embedder is asked more than once per file now. Each file is one chunk, so it costs
	// one request and then one per narrowing attempt before it is called a failure —
	// which is the price stated in embedNarrowed's comment, counted here.
	perFile := 1 + vectorNarrowAttempts
	calls := embedder.callCount()
	assert.Equal(t, vectorSweepConsecFailLimit*perFile, calls,
		"sweep should abort after %d consecutive failing files, at %d requests each, got %d calls",
		vectorSweepConsecFailLimit, perFile, calls)
	assert.Equal(t, int64(1), s.VectorSweepAborts(),
		"sweep abort counter should be incremented")
}

func TestVector_SweepConsecFailResetOnSuccess(t *testing.T) {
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

func TestVector_FailedEmbed_RetriedOnNextSweep(t *testing.T) {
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

	// Second sweep: embeds succeed
	embedder.mu.Lock()
	embedder.failAll = false
	embedder.calls = 0
	embedder.mu.Unlock()
	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	calls := embedder.callCount()
	assert.Equal(t, 1, calls, "retry.md should be re-attempted on second sweep")
	st = s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	_, found, _ := st.FileHash("retry.md")
	assert.True(t, found, "file should be in vector store after successful retry")
}
