package storage

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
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

// A rebuild of a project's index does not hold the index's write transaction for as long as
// the rebuild takes: with the rebuild held part way through its documents, a write to the
// project is answered and its document is in the index, though the rebuild has not gone on.
// This is the 2026-11-23 defect (a write that had committed waited minutes on the sweep's one
// transaction).
//
// It decided this by comparing the write's wait with the rebuild's measured length until
// 2026-12-04; a held rebuild does not go on, so a write that needed it to would have no answer
// however long it was given.
func TestIndexSweep_ARebuildDoesNotHoldTheWriteLockForItsLength(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexSweep_ARebuildDoesNotHoldTheWriteLockForItsLength")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	const docs, terms = 20, 300
	for i := 0; i < docs; i++ {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", fmt.Sprintf("d%03d.md", i), bigDoc(i, terms), nil)
		require.NoError(t, err)
	}
	drain(t, s)
	// Throw the index away: the next pass recreates it and puts every document.
	evictIndexHandle(s, "ns", "proj")
	s.removeIndexFile("ns", "proj")

	held, release := make(chan struct{}), make(chan struct{})
	var arrived atomic.Int64
	hook := func(stage, _, _, _ string) {
		if stage == "index.document" && arrived.Add(1) == docs/2 {
			close(held)
			<-release
		}
	}
	s.passStep.Store(&hook)
	rebuilt := make(chan error, 1)
	go func() { s.reconcileIndex("ns", "proj"); rebuilt <- nil }()
	reaches(t, held, "the rebuild was never held at a document")

	wrote := make(chan error, 1)
	go func() {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", "during.md", "written while the index is being rebuilt", nil)
		wrote <- err
	}()
	answered := answersWhileHeld(t, wrote)
	if answered {
		ix, err := s.indexFor("ns", "proj")
		require.NoError(t, err)
		_, found, err := ix.GetRecord("during.md")
		require.NoError(t, err)
		require.True(t, found, "the write answered and its document is in the index")
	}
	close(release)
	require.NoError(t, finishes(t, rebuilt, "the rebuild did not finish after its release"))
	require.True(t, answered, "the write had no answer while the rebuild was held")
}

// answersWhileHeld reports whether a call answers while what it must not wait for is still
// held. A held thing does not go on, so a call that needs it to has no answer however long
// it is given; passHang is only how long it is given to show that.
func answersWhileHeld(t *testing.T, done <-chan error) bool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), passHang)
	defer cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
		return true
	case <-ctx.Done():
		return false
	}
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

	// The transaction is held until the write has answered, so an answer at all is one that
	// did not wait for it to end: the write gave the index up at its bound. (Until
	// 2026-12-04 this was decided by the write's wait being under ten times the bound.)
	wrote := make(chan error, 1)
	go func() {
		_, err := s.Write(ctx, "sess", "ns", "proj", "busy.md", "written while the index is busy", nil)
		wrote <- err
	}()
	answered := answersWhileHeld(t, wrote)
	if !answered {
		close(release)
	}
	require.True(t, answered, "the write waited on a transaction it does not own")

	got, rerr := s.ReadFile("ns", "proj", "busy.md")
	require.NoError(t, rerr, "the file is there: only the index missed it")
	require.Contains(t, got, "busy")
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
