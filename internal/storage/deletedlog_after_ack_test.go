package storage

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// ListDeleted asked right after an acknowledged delete. The deleted-log is written when the
// delete's commit lands, which is after the acknowledgement; the answer used to depend on
// whether it had landed yet. ListDeleted waits for a BARRIER: the commits acknowledged before
// the call, nothing later. The seam holds commits, so each window below is certain.

type commitGate struct {
	mu      sync.Mutex
	upTo    uint64        // entries with Seq <= upTo pass; later ones are held
	changed chan struct{} // closed (and replaced) whenever upTo changes
}

func newCommitGate(s *FSGitStorage, upTo uint64) *commitGate {
	g := &commitGate{upTo: upTo, changed: make(chan struct{})}
	hold := func(e wal.Entry) {
		for {
			g.mu.Lock()
			pass, ch := e.Seq <= g.upTo, g.changed
			g.mu.Unlock()
			if pass {
				return
			}
			<-ch
		}
	}
	s.holdCommit.Store(&hold)
	return g
}

func (g *commitGate) setUpTo(n uint64) {
	g.mu.Lock()
	g.upTo = n
	close(g.changed)
	g.changed = make(chan struct{})
	g.mu.Unlock()
}

func (g *commitGate) release() { g.setUpTo(^uint64(0)) }

func TestListDeleted_AnAcknowledgedDeleteIsListedWhileLaterWritesKeepArriving(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListDeleted_AnAcknowledgedDeleteIsListedWhileLaterWritesKeepArriving")()
	s := newDeletedLogStorage(t, DeletedLogOptions{})
	mustWrite(t, s, "a.md", "alpha")
	drainWAL(t, s)
	g := newCommitGate(s, 0) // every commit is held
	t.Cleanup(g.release)
	s.commitBarrierBound = 2 * time.Second // the bound this test states
	if err := s.DeleteFile("ns", "proj", "a.md"); err != nil {
		t.Fatal(err)
	}
	deleteSeq := s.wal.NextSeq() - 1

	type result struct {
		files []DeletedFile
		err   error
		took  time.Duration
	}
	got := make(chan result, 1)
	go func() {
		start := time.Now()
		f, err := s.ListDeleted("ns", "proj")
		got <- result{f, err, time.Since(start)}
	}()
	for s.barrierWaiting.Load() < 1 { // ListDeleted is inside its barrier wait
		time.Sleep(time.Millisecond) // DERIVED: paces the looking; nothing is decided by it
	}

	// A writer keeps acknowledging writes to the same project from here on: all of them are
	// after the call, so the barrier does not cover them, and they are held, so the WAL is
	// never empty.
	stop := make(chan struct{})
	var wrote atomic.Int64
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := s.Write(context.Background(), "w", "ns", "proj", fmt.Sprintf("w%d.md", i), "x", nil); err == nil {
				wrote.Add(1)
			}
			time.Sleep(time.Millisecond) // DERIVED: paces the writer; nothing is decided by it
		}
	}()
	t.Cleanup(func() { close(stop); wg.Wait() })
	for wrote.Load() < 3 {
		time.Sleep(time.Millisecond) // DERIVED: paces the looking; nothing is decided by it
	}

	g.setUpTo(deleteSeq) // the delete's commit lands; the writer's stay held
	// A list that waited for what arrived after the call would be waiting on held commits,
	// and would come back with the barrier's refusal at its bound.
	r := <-got
	if r.err != nil {
		t.Fatalf("ListDeleted: %v (after %s)", r.err, r.took)
	}
	if len(r.files) != 1 || r.files[0].Path != "a.md" {
		t.Fatalf("ListDeleted = %+v, want [a.md]", r.files)
	}
	if s.wal.PendingCount() == 0 {
		t.Fatal("the test did not keep the WAL non-empty")
	}
}

func TestListDeleted_ReturnsAnErrorWhenTheStoreIsClosing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListDeleted_ReturnsAnErrorWhenTheStoreIsClosing")()
	s := newDeletedLogStorage(t, DeletedLogOptions{})
	mustWrite(t, s, "a.md", "alpha")
	drainWAL(t, s)
	g := newCommitGate(s, 0) // nothing passes: the delete's commit is held
	t.Cleanup(g.release)
	if err := s.DeleteFile("ns", "proj", "a.md"); err != nil {
		t.Fatal(err)
	}
	s.commitBarrierBound = time.Minute // the closing, not the bound, must end the wait

	got := make(chan error, 1)
	go func() {
		_, err := s.ListDeleted("ns", "proj")
		got <- err
	}()
	for s.barrierWaiting.Load() < 1 { // it is inside the barrier wait
		time.Sleep(time.Millisecond) // DERIVED: paces the looking; nothing is decided by it
	}
	closed := make(chan struct{})
	go func() { _ = s.Close(); close(closed) }()
	// Where the closing did not end the wait, the barrier's own bound would, with another
	// refusal.
	if err := <-got; !errors.Is(err, ErrStoreClosing) {
		t.Fatalf("ListDeleted during Close = %v, want ErrStoreClosing", err)
	}
	g.release()
	<-closed
}

func TestListDeleted_ReturnsAnErrorWhenAnAcknowledgedCommitNeverLands(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListDeleted_ReturnsAnErrorWhenAnAcknowledgedCommitNeverLands")()
	s := newDeletedLogStorage(t, DeletedLogOptions{})
	mustWrite(t, s, "a.md", "alpha")
	drainWAL(t, s)
	g := newCommitGate(s, 0)
	t.Cleanup(g.release)
	if err := s.DeleteFile("ns", "proj", "a.md"); err != nil {
		t.Fatal(err)
	}
	s.commitBarrierBound = 200 * time.Millisecond
	files, err := s.ListDeleted("ns", "proj")
	if err == nil {
		t.Fatalf("ListDeleted = %+v with an acknowledged commit stuck; want an error, not a list that omits the file", files)
	}
}

func TestListDeleted_ReturnsAnErrorWhenTheWorkerIsStopped(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListDeleted_ReturnsAnErrorWhenTheWorkerIsStopped")()
	s := newDeletedLogStorage(t, DeletedLogOptions{})
	mustWrite(t, s, "a.md", "alpha")
	drainWAL(t, s)
	if err := s.pool.Shutdown(10 * time.Second); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteFile("ns", "proj", "a.md"); err != nil { // acknowledged; nothing will commit it
		t.Fatal(err)
	}
	s.commitBarrierBound = time.Minute // the stopped worker, not the bound, must end the wait
	start := time.Now()
	_, err := s.ListDeleted("ns", "proj")
	if !errors.Is(err, ErrCommitsCannotLand) {
		t.Fatalf("ListDeleted with the worker stopped = %v, want ErrCommitsCannotLand", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("it took %s to say so", d)
	}
}
