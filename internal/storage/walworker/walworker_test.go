package walworker

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// NOT CEILINGS — the sleeps that stand in for a slow commit, and the ones that let a worker
// retire or a backoff elapse, are the timing the tests are ABOUT. A pool test with no delay
// cannot tell a parallel commit from a serial one.
//
// DERIVED — the `time.After` in a select is a HANG bound on an in-process handoff, and its
// floor is testspan.InProcessLatency (81µs, the worst goroutine start-to-run measured in
// this repository under -race). One second is 12,300 times it. It has never fired in a
// recorded run.

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func openWAL(t *testing.T) *wal.Log {
	t.Helper()
	l, err := wal.Open(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

func appendWrite(t *testing.T, l *wal.Log, ns, project, path string) {
	t.Helper()
	_, err := l.Append(wal.Entry{Namespace: ns, Project: project, Path: path, Op: "write", Content: []byte(path)})
	require.NoError(t, err)
}

// orderRecorder records, per project, the order in which paths were committed.
type orderRecorder struct {
	mu    sync.Mutex
	order map[string][]string
}

func newOrderRecorder() *orderRecorder { return &orderRecorder{order: map[string][]string{}} }

func (r *orderRecorder) commit(_ context.Context, e wal.Entry) error {
	// MODELLED WORK, not a wait: a commit that takes time, so that a pool which ran one
	// project's entries out of order would interleave with the other project's. Nothing
	// here depends on it being short or long; the assertion is on ORDER, which a slower
	// run only makes more visible.
	time.Sleep(5 * time.Millisecond)
	r.mu.Lock()
	r.order[e.Project] = append(r.order[e.Project], e.Path)
	r.mu.Unlock()
	return nil
}

func (r *orderRecorder) get(project string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := make([]string, len(r.order[project]))
	copy(cp, r.order[project])
	return cp
}

func fastConfig() Config {
	return Config{
		MinWorkers: 1, MaxWorkers: 8,
		IdleTimeout: 100 * time.Millisecond, ScanInterval: 20 * time.Millisecond,
		BackoffInitial: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
	}
}

func waitDrained(t *testing.T, l *wal.Log) {
	t.Helper()
	require.Eventually(t, func() bool { return l.PendingCount() == 0 }, 5*time.Second, 5*time.Millisecond, "WAL did not drain")
}

func TestPool_PreservesPerProjectOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_PreservesPerProjectOrder")()
	l := openWAL(t)
	rec := newOrderRecorder()
	p := NewPool(l, rec.commit, nil, fastConfig())
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })

	// Append: p1-A, p2-X, p1-B, p1-C, p2-Y.
	appendWrite(t, l, "ns", "p1", "A")
	appendWrite(t, l, "ns", "p2", "X")
	appendWrite(t, l, "ns", "p1", "B")
	appendWrite(t, l, "ns", "p1", "C")
	appendWrite(t, l, "ns", "p2", "Y")
	p.Notify()

	waitDrained(t, l)

	assert.Equal(t, []string{"A", "B", "C"}, rec.get("p1"))
	assert.Equal(t, []string{"X", "Y"}, rec.get("p2"))
}

func TestPool_DifferentProjectsCommitInParallel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_DifferentProjectsCommitInParallel")()
	l := openWAL(t)
	const projects = 4

	// A rendezvous, not a stopwatch: each commit announces itself and then waits until
	// every project's commit is in flight AT ONCE. A pool that committed the projects one
	// after another could never get them all in flight, so it fails here by the hang bound,
	// and a pool that commits them in parallel passes however slow the machine is. (The
	// previous form timed the whole drain against projects*100ms-50ms, a figure a loaded
	// machine can exceed with a perfectly parallel pool.)
	var inFlight atomic.Int64
	allIn := make(chan struct{})
	var once sync.Once
	var failed atomic.Bool
	commit := func(_ context.Context, _ wal.Entry) error {
		if inFlight.Add(1) == projects {
			once.Do(func() { close(allIn) })
		}
		select {
		case <-allIn:
		case <-time.After(5 * time.Second): // a HANG bound: it is reached only by a pool that cannot run them together
			failed.Store(true)
		}
		return nil
	}
	p := NewPool(l, commit, nil, fastConfig())
	t.Cleanup(func() { _ = p.Shutdown(10 * time.Second) })

	for i := 0; i < projects; i++ {
		appendWrite(t, l, "ns", fmt.Sprintf("proj%d", i), "f.md")
	}
	p.Notify()
	waitDrained(t, l)
	assert.False(t, failed.Load(), "projects should commit concurrently: %d of %d commits were in flight together when the wait for the rest ran out", inFlight.Load(), projects)
	assert.Equal(t, int64(projects), inFlight.Load())
}

func TestPool_GrowsAndShrinks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_GrowsAndShrinks")()
	l := openWAL(t)
	cfg := fastConfig()
	cfg.MinWorkers = 1
	cfg.MaxWorkers = 4
	cfg.IdleTimeout = 120 * time.Millisecond

	// Commits are HELD until the test has seen the pool grow, so the growth is observed
	// while the commits are in flight however late the test's poll runs; the previous 200ms
	// sleep was a window the poll had to land inside. The hold is released by the test, or
	// by the hang bound if the test failed before it got there.
	release := make(chan struct{})
	var releaseOnce sync.Once
	open := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(open)
	commit := func(_ context.Context, _ wal.Entry) error {
		select {
		case <-release:
		case <-time.After(30 * time.Second): // hang bound
		}
		return nil
	}
	p := NewPool(l, commit, nil, cfg)
	t.Cleanup(func() { open(); _ = p.Shutdown(5 * time.Second) })

	for i := 0; i < 4; i++ {
		appendWrite(t, l, "ns", fmt.Sprintf("proj%d", i), "f.md")
	}
	p.Notify()

	// Grows toward MaxWorkers while commits are slow.
	require.Eventually(t, func() bool { return p.Stats().ActiveWorkers >= 3 }, 2*time.Second, 5*time.Millisecond,
		"pool should grow under load")
	open()

	waitDrained(t, l)

	// Shrinks back to MinWorkers after IdleTimeout.
	require.Eventually(t, func() bool { return p.Stats().ActiveWorkers == cfg.MinWorkers }, 3*time.Second, 10*time.Millisecond,
		"pool should retire idle workers down to MinWorkers")
}

func TestPool_PersistentFailureKeepsEntry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_PersistentFailureKeepsEntry")()
	l := openWAL(t)
	commit := func(_ context.Context, _ wal.Entry) error {
		return fmt.Errorf("always fails")
	}
	// High backstop so this exercises the pure retry path (an unclassified,
	// non-permanent failure keeps retrying and keeps the entry) without hitting the
	// MaxCommitAttempts quarantine backstop — that is covered separately.
	cfg := fastConfig()
	cfg.MaxCommitAttempts = 1_000_000
	p := NewPool(l, commit, nil, cfg)
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })

	appendWrite(t, l, "ns", "p", "f.md")
	p.Notify()

	require.Eventually(t, func() bool { return p.Stats().CommitsFailed >= 3 }, 2*time.Second, 5*time.Millisecond,
		"CommitsFailed should grow under persistent failure")
	assert.Equal(t, 1, l.PendingCount(), "the entry must stay in the WAL")
	assert.Equal(t, int64(0), p.Stats().CommitsTotal)
	assert.Equal(t, int64(0), p.Stats().QuarantinedTotal, "no quarantine below the backstop")
}

func TestPool_FailThenSucceedRemovesEntry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_FailThenSucceedRemovesEntry")()
	l := openWAL(t)
	var attempts atomic.Int64
	commit := func(_ context.Context, _ wal.Entry) error {
		if attempts.Add(1) <= 3 {
			return fmt.Errorf("transient")
		}
		return nil
	}
	p := NewPool(l, commit, nil, fastConfig())
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })

	appendWrite(t, l, "ns", "p", "f.md")
	p.Notify()

	waitDrained(t, l)
	assert.Equal(t, int64(1), p.Stats().CommitsTotal)
	assert.GreaterOrEqual(t, p.Stats().CommitsFailed, int64(3))
}

func TestPool_ShutdownWaitsForInFlight(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_ShutdownWaitsForInFlight")()
	l := openWAL(t)
	started := make(chan struct{})
	var startOnce sync.Once
	// The commit ignores its context on purpose, and finishes only when the test lets it —
	// after Shutdown has been called and is seen not to have returned. What is asserted is
	// ORDER (the commit finished before Shutdown returned), not a duration: the previous
	// form asserted Shutdown took at least 100ms against a 150ms sleep, which a test goroutine
	// descheduled for 50ms between the commit starting and the clock being read would fail.
	let := make(chan struct{})
	var finished atomic.Bool
	commit := func(_ context.Context, _ wal.Entry) error {
		startOnce.Do(func() { close(started) })
		<-let
		finished.Store(true)
		return nil
	}
	p := NewPool(l, commit, nil, fastConfig())

	appendWrite(t, l, "ns", "p", "f.md")
	p.Notify()
	<-started // a commit is in flight

	returned := make(chan error, 1)
	go func() { returned <- p.Shutdown(30 * time.Second) }()
	select {
	case err := <-returned:
		t.Fatalf("Shutdown returned (%v) while a commit was still in flight", err)
	case <-time.After(200 * time.Millisecond):
		// NOT A CEILING: how long the test is willing to say Shutdown did NOT return.
	}
	close(let)
	require.NoError(t, <-returned)
	assert.True(t, finished.Load(), "Shutdown must wait for the in-flight commit")
}

func TestPool_NotifyTriggersImmediateDispatch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_NotifyTriggersImmediateDispatch")()
	l := openWAL(t)
	cfg := fastConfig()
	cfg.ScanInterval = 5 * time.Second // only Notify should trigger promptly

	committed := make(chan time.Time, 1)
	commit := func(_ context.Context, _ wal.Entry) error {
		select {
		case committed <- time.Now():
		default:
		}
		return nil
	}
	p := NewPool(l, commit, nil, cfg)
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })

	appendWrite(t, l, "ns", "p", "f.md")
	t0 := time.Now()
	p.Notify()

	select {
	case ts := <-committed:
		assert.Less(t, ts.Sub(t0), 200*time.Millisecond, "Notify should dispatch well before the 5s scan interval")
	case <-time.After(time.Second):
		t.Fatal("commit did not happen after Notify")
	}
}
