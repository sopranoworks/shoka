package walworker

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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Entries that do not commit, and entries given up. An entry that fails is kept and tried again
// for as long as it takes; the one thing that gives entries up is Discard, which the storage
// calls for a project it has removed.

// quarantineRecorder is a test QuarantineFunc. It records the entries deposited; if
// failWith is set it instead reports a deposit failure (so the entry is kept).
type quarantineRecorder struct {
	mu       sync.Mutex
	deposits []wal.Entry
	failWith error
}

func (q *quarantineRecorder) fn(e wal.Entry) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failWith != nil {
		return q.failWith
	}
	q.deposits = append(q.deposits, e)
	return nil
}

func (q *quarantineRecorder) deposited() []wal.Entry {
	q.mu.Lock()
	defer q.mu.Unlock()
	cp := make([]wal.Entry, len(q.deposits))
	copy(cp, q.deposits)
	return cp
}

// RETIRED 2026-12-04: TestPool_PermanentFailureQuarantinesDepositsRemovesReturns. It required an
// entry whose repository was absent to be deposited to lost+found and removed. An answered change
// no longer ends there because of a fault, and there is no permanent class: the repository can be
// put back. TestPool_AFailingProjectKeepsItsEntriesInOrder judges what happens now.

// A project whose oldest entry fails keeps it and every later one, in order, until it commits;
// each lands when the fault clears.
func TestPool_AFailingProjectKeepsItsEntriesInOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AFailingProjectKeepsItsEntriesInOrder")()
	l := openWAL(t)
	rec := &quarantineRecorder{}
	var broken atomic.Bool
	broken.Store(true)
	var mu sync.Mutex
	var landed []string
	var recovered atomic.Int64
	commit := func(_ context.Context, e wal.Entry) error {
		if broken.Load() {
			return errors.New("the repository cannot be written")
		}
		mu.Lock()
		defer mu.Unlock()
		landed = append(landed, e.Path)
		return nil
	}
	cfg := fastConfig()
	cfg.Recovered = func(string, string) { recovered.Add(1) }
	p := NewPool(l, commit, rec.fn, cfg)
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })

	appendWrite(t, l, "ns", "p", "one.md")
	appendWrite(t, l, "ns", "p", "two.md")
	p.Notify()
	require.Eventually(t, func() bool { f, ok := p.Failing("ns", "p"); return ok && f.Attempts >= 20 },
		5*time.Second, 5*time.Millisecond, "the failure is reported while it lasts")
	assert.Equal(t, 2, l.PendingCount())
	assert.Empty(t, rec.deposited())

	broken.Store(false)
	waitDrained(t, l)
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{"one.md", "two.md"}, landed)
	assert.Eventually(t, func() bool { return recovered.Load() == 1 }, 2*time.Second, 5*time.Millisecond)
	_, still := p.Failing("ns", "p")
	assert.False(t, still)
}

// As many projects as there are workers, none of which can commit, take no worker from those
// that can: a failed attempt frees its worker.
func TestPool_NotSaturatedByFailingProjects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_NotSaturatedByFailingProjects")()
	l := openWAL(t)
	const badProjects = 8 // == default MaxWorkers
	const okProjects = 4
	commit := func(_ context.Context, e wal.Entry) error {
		if strings.HasPrefix(e.Project, "bad") {
			return errors.New("cannot be written")
		}
		return nil
	}
	cfg := fastConfig()
	// A backoff no retry outlives: a worker held through it would never come back.
	cfg.BackoffInitial, cfg.BackoffMax = time.Hour, time.Hour
	p := NewPool(l, commit, nil, cfg)
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })
	for i := 0; i < badProjects; i++ {
		appendWrite(t, l, "ns", fmt.Sprintf("bad%d", i), "f.md")
	}
	for i := 0; i < okProjects; i++ {
		appendWrite(t, l, "ns", fmt.Sprintf("ok%d", i), "f.md")
	}
	p.Notify()
	assert.Eventually(t, func() bool {
		return p.Stats().CommitsTotal == okProjects && l.PendingCount() == badProjects
	}, 5*time.Second, 5*time.Millisecond, "every healthy entry committed and every failing one kept")
}

// A failing project that is removed has its entries preserved and taken from the log.
func TestPool_DiscardPreservesAndRemovesAProjectsEntries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_DiscardPreservesAndRemovesAProjectsEntries")()
	l := openWAL(t)
	rec := &quarantineRecorder{}
	commit := func(_ context.Context, _ wal.Entry) error { return errors.New("cannot be written") }
	p := NewPool(l, commit, rec.fn, fastConfig())
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })
	appendWrite(t, l, "ns", "gone", "one.md")
	appendWrite(t, l, "ns", "kept", "other.md")
	appendWrite(t, l, "ns", "gone", "two.md")
	p.Notify()
	require.Eventually(t, func() bool { _, ok := p.Failing("ns", "gone"); return ok }, 5*time.Second, 5*time.Millisecond)

	resume := p.Suspend("ns", "gone")
	n, err := p.Discard("ns", "gone")
	resume()
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	deposited := rec.deposited()
	require.Len(t, deposited, 2)
	assert.Equal(t, []byte("one.md"), deposited[0].Content)
	assert.Equal(t, 1, l.PendingCount(), "the other project's entry stays")
	assert.Equal(t, int64(2), p.Stats().QuarantinedTotal)
	_, still := p.Failing("ns", "gone")
	assert.False(t, still)
}

// An entry that cannot be preserved is not removed.
func TestPool_DepositFailureKeepsEntry(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_DepositFailureKeepsEntry")()
	l := openWAL(t)
	rec := &quarantineRecorder{failWith: errors.New("lost+found unwritable")}
	commit := func(_ context.Context, _ wal.Entry) error { return errors.New("cannot be written") }
	p := NewPool(l, commit, rec.fn, fastConfig())
	t.Cleanup(func() { _ = p.Shutdown(2 * time.Second) })
	appendWrite(t, l, "ns", "bad", "f.md")

	resume := p.Suspend("ns", "bad")
	defer resume()
	n, err := p.Discard("ns", "bad")
	assert.Error(t, err)
	assert.Zero(t, n)
	assert.Equal(t, 1, l.PendingCount(), "the un-deposited entry must stay in the WAL")
	assert.Equal(t, int64(1), p.Stats().QuarantineFailed)
	assert.Zero(t, p.Stats().QuarantinedTotal)
}

// RETIRED 2026-12-04: TestPool_BackstopQuarantinesUnclassifiedStuckEntry. It required an entry to be
// given up after a number of attempts. There is no such number: what keeps an answered change
// from landing is a fault the operator can clear (TestPool_AFailingProjectKeepsItsEntriesInOrder).

// RETIRED 2026-12-04: TestPool_TransientWithinBackstopCommits. "Within the backstop" is no longer a
// distinction; a transient failure is the same case as any other, judged by
// TestPool_FailThenSucceedRemovesEntry.

// TestPool_AnEntryIsNeverGoneFromTheWALBeforeItsQuarantineIsCounted pins the order the
// 2026-08-09 fix (f83e304) put in runQuarantine: the quarantine is counted BEFORE the entry
// leaves the WAL. The old order (remove, then count) left a window in which the WAL was
// drained and Stats() still read zero.
//
// By a hold: the test-only seam sits between the two statements, whichever order they stand
// in, and the test reads both facts there. With the count first, the entry is still pending
// and the count is 1; with the removal first, the entry is gone and the count is 0, which is
// the state this asserts never exists. Every run, not some.
func TestPool_AnEntryIsNeverGoneFromTheWALBeforeItsQuarantineIsCounted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AnEntryIsNeverGoneFromTheWALBeforeItsQuarantineIsCounted")()
	l := openWAL(t)
	rec := &quarantineRecorder{}
	commit := func(_ context.Context, _ wal.Entry) error { return errors.New("cannot be written") }
	p := NewPool(l, commit, rec.fn, fastConfig())
	t.Cleanup(func() { _ = p.Shutdown(5 * time.Second) })

	type reading struct {
		pending int
		counted int64
	}
	read := make(chan reading, 1)
	gap := func() { read <- reading{l.PendingCount(), p.Stats().QuarantinedTotal} }
	p.quarantineGap.Store(&gap)

	appendWrite(t, l, "ns", "p", "bad.md")
	resume := p.Suspend("ns", "p")
	discarded := make(chan error, 1)
	go func() { _, err := p.Discard("ns", "p"); discarded <- err }()
	select {
	case r := <-read:
		if r.pending == 0 && r.counted == 0 {
			t.Fatalf("the entry had left the WAL and the quarantine count read 0")
		}
		require.Equal(t, int64(1), r.counted, "the quarantine must be counted before the entry is removed")
	case <-time.After(10 * time.Second): // HANG bound: the quarantine path is reached by the discard
		t.Fatal("the quarantine path was never reached")
	}
	require.NoError(t, <-discarded)
	resume()
	waitDrained(t, l)
}
