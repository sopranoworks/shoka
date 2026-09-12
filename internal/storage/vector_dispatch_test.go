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

// The sweep holds handles (2026-08-30 directive "dispatch the work").
//
// At da8a46db a cold build of 157 documents had ONE request at the endpoint for the whole
// of its 242 seconds: the sweep asked for a file's vectors and waited for them before it
// looked at the next file, so the queue's bound of two bounded nothing. Now the sweep hands
// a file's chunks to the embedder's dispatcher and goes on to the next file; it writes each
// file when its vectors are in, in the order the files were handed in, on its own goroutine.
//
// Proved here with a stand-in dispatcher that admits EVERY submission at once and holds
// each request until the test releases it. With nothing released, the number of files the
// sweep has handed in is exactly the number it holds handles for — a sweep that waited for
// each file's vectors before the next would have handed in one. The stand-in bounds nothing
// on purpose: how many are in flight is the dispatcher's (pkg/librarian/llm's pins), and
// what is pinned here is that the sweep lets the dispatcher decide.

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// heldRequest is one submission the stand-in holds: its handle's channels, the texts, and
// the release the test pulls.
type heldRequest struct {
	texts   []string
	release chan struct{}
	started chan struct{}
	done    chan struct{}
	vecs    []*vector.EvaluationVector
	err     error
}

func (r *heldRequest) Resolve(ctx context.Context) ([]*vector.EvaluationVector, error) {
	select {
	case <-r.done:
		return r.vecs, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func (r *heldRequest) Done() <-chan struct{}    { return r.done }
func (r *heldRequest) Started() <-chan struct{} { return r.started }

// holdingDispatcher is the stand-in: an llm.Embedder that is also an llm.Dispatcher. Submit
// admits at once — it never blocks, so every file the sweep hands in is counted — and each
// request is answered when released, or fails when its caller's context ends.
type holdingDispatcher struct {
	dims      int
	mu        sync.Mutex
	held      []*heldRequest // in submission order
	stamps    []time.Time    // when each Submit arrived
	submitted chan struct{}  // one send per Submit, buffered wide, so a test can await the n-th
	started   time.Time      // when the test started the worker; the stamps are read against it
}

func newHoldingDispatcher(dims int) *holdingDispatcher {
	return &holdingDispatcher{dims: dims, submitted: make(chan struct{}, 1024)}
}

func (d *holdingDispatcher) Submit(ctx context.Context, texts []string) llm.Pending {
	// item AD's once-per-config probe (probeConfigOnce) travels through this SAME Submit,
	// exactly as a file's chunks do — but it is not a file, and this fixture's whole point
	// is counting how many files the sweep holds, so the probe answers at once rather than
	// joining that count.
	if len(texts) > 0 && isTruncationProbeText(texts[0]) {
		vecs := make([]*vector.EvaluationVector, len(texts))
		for i, t := range texts {
			v, err := vector.New(batchTestVector(t, d.dims))
			if err != nil {
				return llm.Resolved(nil, err)
			}
			vecs[i] = v
		}
		return llm.Resolved(vecs, nil)
	}
	r := &heldRequest{texts: texts, release: make(chan struct{}), started: make(chan struct{}), done: make(chan struct{})}
	d.mu.Lock()
	d.held = append(d.held, r)
	d.stamps = append(d.stamps, time.Now())
	d.mu.Unlock()
	go func() {
		close(r.started)
		select {
		case <-r.release:
			for _, t := range texts {
				v, err := vector.New(batchTestVector(t, d.dims))
				if err != nil {
					r.err = err
					break
				}
				r.vecs = append(r.vecs, v)
			}
		case <-ctx.Done():
			r.err = ctx.Err()
		}
		close(r.done)
	}()
	d.submitted <- struct{}{}
	return r
}

func (d *holdingDispatcher) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	vs, err := d.Submit(ctx, []string{text}).Resolve(ctx)
	if err != nil {
		return nil, err
	}
	return vs[0], nil
}

func (d *holdingDispatcher) snapshot() []*heldRequest {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]*heldRequest(nil), d.held...)
}

// awaitSubmissions waits until n submissions have been handed in, and fails naming how
// many had been when it gave up — with the store's own counters beside it, so a sweep
// that stopped for a reason other than waiting says which.
func (d *holdingDispatcher) awaitSubmissions(t *testing.T, s *FSGitStorage, n int, within time.Duration) {
	t.Helper()
	deadline := time.After(within)
	for i := 0; i < n; i++ {
		select {
		case <-d.submitted:
		case <-deadline:
			enq, drop, emb, fail, faildel, reb := s.VectorCounters()
			d.mu.Lock()
			var at []string
			for _, st := range d.stamps {
				at = append(at, st.Sub(d.started).Round(time.Millisecond).String())
			}
			d.mu.Unlock()
			t.Fatalf("%d of %d files handed in before the wait ran out (%s), with nothing released: "+
				"the sweep is waiting for a file's vectors before handing in the next "+
				"(hand-ins at %v after the worker started; counters: enqueued %d dropped %d embedded %d failed %d faildel %d rebuilds %d; skipped-gone %d; sweep runs %d aborts %d done %d)",
				len(d.snapshot()), n, within, at, enq, drop, emb, fail, faildel, reb,
				s.VectorEmbedSkippedGone(), s.VectorSweepRuns(), s.VectorSweepAborts(), s.vecSweepsDone.Load())
		}
	}
}

// dispatchStore is a store with N files already in its working tree, an embedder that is
// the holding stand-in, and the vector worker NOT yet started — so the first thing the
// worker does is the sweep, over all N, which is the build this pins.
func dispatchStore(t *testing.T, n int) (*FSGitStorage, *holdingDispatcher, []string) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	paths := make([]string, 0, n)
	for i := 0; i < n; i++ {
		p := fmt.Sprintf("doc-%02d.md", i)
		_, err := s.WriteFileVersioned("ns", "proj", p, sectionedDoc(fmt.Sprintf("document %d", i), 2), "")
		require.NoError(t, err)
		paths = append(paths, p)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	d := newHoldingDispatcher(4)
	s.SetVectorConfig(&VectorIndexConfig{Embedder: d, Model: "test-model", Dimensions: 4})
	t.Cleanup(func() {
		done := make(chan struct{})
		go func() { s.vecWorkerWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Error("vector worker did not exit after its context was cancelled")
		}
	})
	return s, d, paths
}

// TestVectorSweep_HandsInEveryFileBeforeAnyIsAnswered is the pin: with nothing released,
// the sweep hands in every file — it holds N handles — and has written none; then, as the
// stand-in answers, the files are written one by one until the project is complete and
// ready. Demonstrated failing on a sweep that waits after each hand-in (the loop that
// writes ready heads made to write EVERY head): one file handed in, then a wait for its
// answer that never comes.
func TestVectorSweep_HandsInEveryFileBeforeAnyIsAnswered(t *testing.T) {
	const n = 6
	var s *FSGitStorage
	var d *holdingDispatcher
	var paths []string
	// The corpus this claim is made against is a fixture, not the claim. Recorded as one,
	// so it is never added into the figure a reader compares.
	testspan.Measure(t, testspan.Fixture, "six files written and the WAL drained", func() {
		s, d, paths = dispatchStore(t, n)
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.started = time.Now()
	s.StartVectorWorker(ctx, 0)

	// THE ASSERTED BLOCK: the sweep hands in every file before any is answered. The wait
	// below has a twenty-second ceiling, and what this records is what the sweep actually
	// took, not the ceiling.
	defer testspan.Open(t, testspan.Assert, "the sweep hands in every file before any is answered")()

	d.awaitSubmissions(t, s, n, 20*time.Second)
	_, _, embedded, failed, _, _ := s.VectorCounters()
	require.Zero(t, embedded, "a file was written before the stand-in answered anything")
	require.Zero(t, failed)
	held := d.snapshot()
	require.Len(t, held, n)
	t.Logf("%d files handed in, %d written, nothing released: the sweep holds %d handles", n, embedded, len(held))

	// Answer them, and the sweep writes them: every file, and the project ready. The
	// ready flag is set after the last write and the prune, so it is the sweep's
	// completion that is waited for, not the counter that precedes it.
	for _, r := range held {
		close(r.release)
	}
	waitForVectorEmbedded(t, s, n)
	waitForSweep(t, s, 1)
	require.True(t, s.vectorProjectReady("ns", "proj"), "the sweep did not mark the project ready after writing every held file")
	st := s.vectorForRead("ns", "proj")
	require.NotNil(t, st)
	stored, err := st.FilePaths()
	require.NoError(t, err)
	for _, p := range paths {
		require.Contains(t, stored, p)
	}
	_, _, embedded, failed, _, _ = s.VectorCounters()
	t.Logf("after release: %d embedded, %d failed, %d paths in the store, ready=%v", embedded, failed, len(stored), s.vectorProjectReady("ns", "proj"))
}

// TestVectorSweep_ACancelledSweepDropsWhatItHolds: the worker's context ends while every
// file is handed in and none answered. The sweep returns — the worker goroutine exits —
// and every held request saw its caller go, so nothing it holds is left for an endpoint
// to answer to nobody.
func TestVectorSweep_ACancelledSweepDropsWhatItHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorSweep_ACancelledSweepDropsWhatItHolds")()
	const n = 4
	s, d, _ := dispatchStore(t, n)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // on a failed wait too, so the worker is released before the cleanup joins it
	d.started = time.Now()
	s.StartVectorWorker(ctx, 0)
	d.awaitSubmissions(t, s, n, 20*time.Second)

	cancel()
	exited := make(chan struct{})
	go func() { s.vecWorkerWG.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(20 * time.Second):
		t.Fatalf("the worker did not exit within 20s of its context ending, with %d files held", n)
	}
	for i, r := range d.snapshot() {
		select {
		case <-r.done:
		case <-time.After(10 * time.Second):
			t.Fatalf("held request %d did not see its caller go", i)
		}
		require.ErrorIs(t, r.err, context.Canceled, "held request %d", i)
	}
	_, _, embedded, _, _, _ := s.VectorCounters()
	require.Zero(t, embedded)
	t.Logf("cancelled with %d held: the worker exited and every held request was released by its context", n)
}
