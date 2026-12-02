package storage

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

// The worker's join covers its truncation probe. The probe is a request of the worker's own,
// started on its own goroutine; WaitVectorWorkerStopped says the worker has stopped, and a
// probe still in flight at that point is a request of a stopped worker (a test's endpoint
// closed under it saw a half-sent body: TestABoundPerRole_AnAcceptedWidthIsUsedUnchanged).
//
// By construction, not by rate: the probe is HELD in flight by the test-only seam, the
// worker is stopped while it is held, and what is asserted is the order of two facts - the
// probe finished, the join returned. With the probe outside the worker's WaitGroup the join
// returns with the probe still held; with it inside, the join cannot return until the probe
// has been released and has ended.
func TestWaitVectorWorkerStopped_DoesNotReturnWhileTheTruncationProbeIsInFlight(t *testing.T) {
	s, d, _ := dispatchStore(t, 1)
	held := make(chan struct{}, 1)
	release := make(chan struct{})
	var probeEnded atomic.Bool
	hold := func() {
		held <- struct{}{}
		<-release
		probeEnded.Store(true)
	}
	s.holdProbe.Store(&hold)
	t.Cleanup(func() { s.holdProbe.Store(nil) })
	releaseOnce := func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}
	t.Cleanup(releaseOnce)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	d.started = time.Now()
	s.StartVectorWorker(ctx, 0)
	select {
	case <-held:
	case <-time.After(10 * time.Second): // DERIVED: a hang bound; the probe is the worker's first act
		t.Fatal("the truncation probe never went in flight")
	}

	cancel() // the worker is stopped while the probe is held
	joined := make(chan bool, 1)
	go func() {
		// DERIVED: a hang bound; the join returns once the probe it covers is released.
		jctx, jcancel := context.WithTimeout(context.Background(), time.Minute)
		defer jcancel()
		ok := s.WaitVectorWorkerStopped(jctx)
		joined <- ok && probeEnded.Load()
	}()
	select {
	case ok := <-joined:
		t.Fatalf("WaitVectorWorkerStopped returned (probe ended before it: %v) while the probe was still in flight", ok)
	// DERIVED: not a ceiling on anything. The probe is held, so a join that covers it
	// cannot return however long this is; it is only how long one that does not is
	// given to show itself.
	case <-time.After(300 * time.Millisecond):
	}
	releaseOnce()
	select {
	case ok := <-joined:
		if !ok {
			t.Fatal("the join returned without the probe having ended")
		}
	case <-time.After(time.Minute): // DERIVED: a hang bound, ending a run in which the join never returns
		t.Fatal("the join never returned after the probe was released")
	}
}
