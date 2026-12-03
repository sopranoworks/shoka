// Package storagetest is what a test needs from internal/storage that is not the store's API: the one place a
// test starts the vector worker so that it is stopped and joined before the directory it writes into is
// removed.
//
// THE RULE IT HOLDS. A test that builds a store over t.TempDir() and starts the vector worker must, before the
// temp dir's cleanup runs, cancel the worker and wait until its goroutine has returned. Cleanups run
// last-registered-first, and the temp dir is registered when t.TempDir() is called, which is before the worker
// is started, so a cleanup registered by [StartVectorWorker] runs BEFORE the removal. Without the join,
// os.RemoveAll races whatever write the worker is mid-way through ("unlinkat .../ns: directory not empty"),
// which is the failure CI's first run showed. FSGitStorage.Close deliberately does not await the worker; the
// join is [storage.FSGitStorage.WaitVectorWorkerStopped].
package storagetest

import (
	"context"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
)

// DERIVED: joinCeiling is a hang bound, not a budget: after the context is cancelled the worker's loop returns as soon
// as it observes it, which in every recorded run is well inside a second. Past it the test is told, not left
// to hang.
const joinCeiling = 30 * time.Second

// T is the part of *testing.T the helper uses.
type T interface {
	Helper()
	Cleanup(func())
	Errorf(format string, args ...any)
}

// StartVectorWorker starts s's vector worker on a context this call owns and registers the cleanup that
// cancels it and joins it. Call it AFTER the store's directory was made with t.TempDir() (that is what puts the
// cleanup before the removal), and use it instead of s.StartVectorWorker(context.Background(), ...).
func StartVectorWorker(t T, s *storage.FSGitStorage, interval time.Duration) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.StartVectorWorker(ctx, interval)
	JoinAtCleanup(t, s, cancel)
}

// JoinAtCleanup registers the cleanup that cancels the worker's context (cancel, which is idempotent) and waits
// for the worker to return. It is for a test that must keep the context it started the worker on, because it
// cancels the worker itself at a point of its own (a measurement that stops the worker so nothing runs beside it):
// start the worker as it did, then call this after, once t.TempDir() has been called.
func JoinAtCleanup(t T, s *storage.FSGitStorage, cancel context.CancelFunc) {
	t.Helper()
	t.Cleanup(func() {
		cancel()
		joinCtx, stop := context.WithTimeout(context.Background(), joinCeiling)
		defer stop()
		if !s.WaitVectorWorkerStopped(joinCtx) {
			t.Errorf("the vector worker was still running %s after it was cancelled; the directory it writes into is about to be removed", joinCeiling)
		}
	})
}
