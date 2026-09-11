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
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// I3 §3.2 — the post-move kick. A successful move enqueues exactly one
// fix_links kick carrying (ns, proj, src, dst); the move itself stays a pure
// rename. The kick is the only trigger (no periodic backstop).
func TestMove_EnqueuesFixLinksKick(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMove_EnqueuesFixLinksKick")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "src.md", "body", nil)
	require.NoError(t, err)

	_, _, err = s.Move(context.Background(), "sess", "ns", "proj", "src.md", "dst.md", nil)
	require.NoError(t, err)

	select {
	case k := <-s.fixLinksKicks:
		assert.Equal(t, fixLinksKick{namespace: "ns", project: "proj", src: "src.md", dst: "dst.md"}, k)
	case <-time.After(time.Second):
		t.Fatal("move did not enqueue a fix_links kick")
	}
}

// The enqueue is non-blocking: a full kick channel must never make a move block
// (move stays a pure rename); the surplus kick is dropped (a missed kick leaves a
// stale-but-recoverable link, absorbed by the tenets — there is no backstop).
func TestMove_EnqueueNeverBlocksWhenKickChannelFull(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMove_EnqueueNeverBlocksWhenKickChannelFull")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "src.md", "body", nil)
	require.NoError(t, err)

	// Saturate the kick channel.
	for i := 0; i < cap(s.fixLinksKicks); i++ {
		s.fixLinksKicks <- fixLinksKick{}
	}

	done := make(chan error, 1)
	go func() {
		_, _, e := s.Move(context.Background(), "sess", "ns", "proj", "src.md", "dst.md", nil)
		done <- e
	}()
	select {
	case e := <-done:
		require.NoError(t, e, "move must succeed even when the kick channel is full")
	case <-time.After(2 * time.Second):
		t.Fatal("move blocked on a full kick channel")
	}
}

// The StartIndexSweep goroutine drains kicks via its select loop and repairs the
// referrers — wiring the kick path end to end (enqueue → drain → fix_links).
func TestIndexSweep_DrainsFixLinksKickAndRepairs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexSweep_DrainsFixLinksKickAndRepairs")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "ref.md", "[t](old.md)", nil)
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "old.md", "# Old", nil)
	require.NoError(t, err)
	_, _, err = s.Move(context.Background(), "sess", "ns", "proj", "old.md", "new.md", nil)
	require.NoError(t, err)
	makeIndexHealthy(t, s, "ns", "proj")

	// Drain the kick the move itself enqueued so we control the one under test.
	select {
	case <-s.fixLinksKicks:
	default:
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.StartIndexSweep(ctx, time.Hour) // long interval; the kick (not the tick) drives repair
	// Join the sweep goroutine before the test returns: cancel its context, then
	// wait for it to exit, so t.TempDir()'s automatic RemoveAll never races a
	// still-running fixLinks writing into the project repo ("directory not
	// empty"). Registered after newStore's cleanups, so it runs (LIFO) before
	// both Close and the TempDir removal.
	t.Cleanup(func() {
		cancel()
		s.idxSweepWG.Wait()
	})

	s.fixLinksKicks <- fixLinksKick{namespace: "ns", project: "proj", src: "old.md", dst: "new.md"}

	require.Eventually(t, func() bool {
		body, _, rerr := s.ReadFileWithETag("ns", "proj", "ref.md")
		return rerr == nil && body == "[t](new.md)"
	}, 3*time.Second, 20*time.Millisecond, "the drained kick must repair the referrer")
}
