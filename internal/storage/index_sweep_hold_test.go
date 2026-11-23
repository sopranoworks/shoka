package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// bigDoc is a document with many distinct terms, so that writing its postings is work.
func bigDoc(n, terms int) string {
	var b strings.Builder
	for i := 0; i < terms; i++ {
		fmt.Fprintf(&b, "d%03dw%05d ", n, i)
	}
	return b.String()
}

// A rebuild of a project's index must not hold the index's write transaction for as long as
// the rebuild takes: a write to the project, issued while it runs, is answered while it is
// still running. This is the 2026-11-23 defect (a write that had committed waited minutes
// on the sweep's one transaction); the project here is large enough that the rebuild takes
// measurable time, and the pin compares the write's wait with the rebuild's length.
func TestIndexSweep_ARebuildDoesNotHoldTheWriteLockForItsLength(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexSweep_ARebuildDoesNotHoldTheWriteLockForItsLength")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const docs, terms = 120, 3000
	for i := 0; i < docs; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", fmt.Sprintf("d%03d.md", i), bigDoc(i, terms), nil)
		require.NoError(t, err)
	}
	drain(t, s)
	// Throw the index away: the next pass recreates it and puts every document.
	evictIndexHandle(s, "ns", "proj")
	s.removeIndexFile("ns", "proj")

	total := make(chan time.Duration, 1)
	go func() {
		t0 := time.Now()
		s.reconcileIndex("ns", "proj")
		total <- time.Since(t0)
	}()

	// Wait for the rebuild to hold the index's write transaction, then write.
	deadline := time.Now().Add(30 * time.Second)
	for len(s.IndexWriteHolds()) == 0 {
		select {
		case <-total:
			t.Fatal("the rebuild finished before it was seen holding a transaction")
		default:
		}
		require.True(t, time.Now().Before(deadline), "the rebuild never took the write transaction")
		// DERIVED: the poll's resolution; the 30s deadline above is a hang bound on an
		// in-process handoff, far above any rebuild of this size.
		time.Sleep(time.Millisecond)
	}
	t1 := time.Now()
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "during.md", "written while the index is being rebuilt", nil)
	wait := time.Since(t1)
	require.NoError(t, err)
	length := <-total
	t.Logf("write waited %v; the rebuild took %v", wait, length)
	require.Less(t, wait*4, length,
		"a write waited behind the rebuild for %v of its %v: the index's write transaction is held for the rebuild's length", wait, length)
}

// A project written between two sweeps is not rebuilt: the sweep finds the one file that
// differs and re-derives that one. (Before 2026-11-23 the marker lagged HEAD after every
// commit, so every written project was torn down and rebuilt in full on every pass.)
func TestIndexSweep_AProjectWrittenOnceIsRepairedByOneDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexSweep_AProjectWrittenOnceIsRepairedByOneDocument")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	for i := 0; i < 20; i++ {
		_, err := s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("f%02d.md", i), bigDoc(i, 50), nil)
		require.NoError(t, err)
	}
	drain(t, s)
	s.reconcileIndex("ns", "proj") // brings the marker to HEAD
	_, err := s.Write(ctx, "sess", "ns", "proj", "f07.md", "one file changed", nil)
	require.NoError(t, err)
	drain(t, s) // HEAD moved; the marker now lags it, as after any commit

	head, _ := s.headCommit("ns", "proj")
	require.NotEqual(t, head, mustMarker(t, openIndexRO(t, s, "ns", "proj")))
	before := s.IndexDocsRewritten()
	s.reconcileIndex("ns", "proj")
	require.Equal(t, int64(0), s.IndexDocsRewritten()-before,
		"the write already put its document; the pass had nothing to re-derive and only advances the marker")
	require.Equal(t, head, mustMarker(t, openIndexRO(t, s, "ns", "proj")))
}

// The write path does not wait on an index transaction it does not own. The commit has
// already happened by the time indexPut runs, and the index is derived data the sweep
// repairs: a write whose turn at the index does not come within the bound answers, counts
// the failure, and leaves the index for the sweep.
func TestAWriteDoesNotWaitForeverOnABusyIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAWriteDoesNotWaitForeverOnABusyIndex")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	_, err := s.Write(ctx, "sess", "ns", "proj", "seed.md", "seed", nil)
	require.NoError(t, err)
	drain(t, s)

	ix, err := s.indexFor("ns", "proj")
	require.NoError(t, err)
	bound := 50 * time.Millisecond
	s.SetIndexBusyBound(bound)

	release, held := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- ix.UpdateForTest("index.replace_all", func() error { close(held); <-release; return nil })
	}()
	<-held

	failedBefore, _, _ := s.IndexCounters()
	t0 := time.Now()
	_, err = s.Write(ctx, "sess", "ns", "proj", "busy.md", "written while the index is busy", nil)
	waited := time.Since(t0)
	require.NoError(t, err)
	require.Less(t, waited, 10*bound, "the write waited on a transaction it does not own")

	got, rerr := s.ReadFile("ns", "proj", "busy.md")
	require.NoError(t, rerr, "the file is there: only the index missed it")
	require.Contains(t, got, "busy")
	_ = failedBefore

	close(release)
	require.NoError(t, <-done)
	drain(t, s)

	// The index lacks the document until the sweep; the sweep finds it.
	_, found, _ := ix.GetRecord("busy.md")
	require.False(t, found)
	s.reconcileIndex("ns", "proj")
	_, found, _ = ix.GetRecord("busy.md")
	require.True(t, found, "the sweep repaired what the write left")
}
