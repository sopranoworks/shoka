package storage

// The join every in-package test that starts the vector worker over t.TempDir() owes before
// the directory goes. The worker writes into the store's directory; Close deliberately does
// not await it; t.TempDir()'s RemoveAll runs after the test's cleanups, so a worker still
// mid-write leaves "unlinkat ...: directory not empty" (CI's first run, 2026-12-02, in a test
// outside this package; -race -count=30 here, 2026-08-30). Cancelling the context stops the
// worker's loop, and WaitVectorWorkerStopped is the proof it has stopped. Tests outside this
// package use internal/storage/storagetest, which does the same.

import (
	"context"
	"testing"
	"time"
)

// DERIVED: workerJoinCeiling is a hang bound, not a budget: the loop returns as soon as it sees its
// context cancelled, well inside a second in every recorded run.
const workerJoinCeiling = 30 * time.Second

// joinAtCleanup registers, after the worker was started with the context cancel belongs to,
// the cleanup that cancels it and waits for it to return. Registered after t.TempDir() was
// called, it runs before the directory is removed. cancel is idempotent, so a test that also
// cancels (defer cancel(), t.Cleanup(cancel)) is unaffected.
func joinAtCleanup(t testing.TB, s *FSGitStorage, cancel context.CancelFunc) {
	t.Helper()
	t.Cleanup(func() {
		cancel()
		ctx, stop := context.WithTimeout(context.Background(), workerJoinCeiling)
		defer stop()
		if !s.WaitVectorWorkerStopped(ctx) {
			t.Errorf("the vector worker was still running %s after it was cancelled; the directory it writes into is about to be removed", workerJoinCeiling)
		}
	})
}
