package storage

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/nsregistry"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// I3 §3.2 — a successful move records exactly one repair owed (ns, proj, src, dst) and wakes
// the worker; the move itself stays a pure rename.
func TestMove_RecordsTheRepairItOwes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMove_RecordsTheRepairItOwes")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "src.md", "body", nil)
	require.NoError(t, err)

	_, _, err = s.Move(context.Background(), "sess", "ns", "proj", "src.md", "dst.md", nil)
	require.NoError(t, err)

	owed, err := s.nsReg.LinkRepairs()
	require.NoError(t, err)
	require.Len(t, owed, 1)
	assert.Equal(t, nsregistry.LinkRepair{ID: owed[0].ID, Namespace: "ns", Project: "proj", Src: "src.md", Dst: "dst.md"}, owed[0])
	assert.Len(t, s.fixLinksKicks, 1, "the worker is woken")
}

// A move waits for no repair worker: with none running, and a wake already pending, each move
// is done and its repair recorded.
func TestMove_NeverWaitsForTheRepairWorker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMove_NeverWaitsForTheRepairWorker")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "body", nil)
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "x.md", "body", nil)
	require.NoError(t, err)
	for _, m := range [][2]string{{"a.md", "b.md"}, {"x.md", "y.md"}} {
		_, _, err = s.Move(context.Background(), "sess", "ns", "proj", m[0], m[1], nil)
		require.NoError(t, err)
	}
	owed, err := s.nsReg.LinkRepairs()
	require.NoError(t, err)
	assert.Len(t, owed, 2)
}

// A move wakes the running sweep, which repairs the referrers without waiting for its interval.
func TestIndexSweep_AMoveWakesTheRepair(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexSweep_AMoveWakesTheRepair")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "ref.md", "[t](old.md)", nil)
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "old.md", "# Old", nil)
	require.NoError(t, err)

	ctx, cancel := context.WithCancel(context.Background())
	s.StartIndexSweep(ctx, time.Hour) // long interval; the wake (not the tick) drives repair
	// Join the sweep goroutine before the test returns: cancel its context, then
	// wait for it to exit, so t.TempDir()'s automatic RemoveAll never races a
	// still-running fixLinks writing into the project repo ("directory not
	// empty"). Registered after newStore's cleanups, so it runs (LIFO) before
	// both Close and the TempDir removal.
	t.Cleanup(func() {
		cancel()
		s.idxSweepWG.Wait()
	})
	comes(t, func() bool { return s.IndexSweepRuns() > 0 }, "the sweep's first pass did not begin")

	_, _, err = s.Move(context.Background(), "sess", "ns", "proj", "old.md", "new.md", nil)
	require.NoError(t, err)

	comes(t, func() bool {
		body, _, rerr := s.ReadFileWithETag("ns", "proj", "ref.md")
		return rerr == nil && body == "[t](new.md)"
	}, "the move did not bring the repair")
}
