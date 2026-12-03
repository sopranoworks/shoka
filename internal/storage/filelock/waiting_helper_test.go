package filelock

import (
	"testing"
	"time"
)

// awaitWaiting returns once n acquisitions are blocked on held locks. It stands in for the
// sleeps that guessed how long a goroutine takes to reach the lock; the wait ends when the
// state does, and the deadline only bounds a goroutine that never arrives.
func awaitWaiting(t *testing.T, m *Manager, n int64) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for m.Waiting() < n {
		if time.Now().After(deadline) {
			t.Fatalf("%d acquisition(s) blocked, want %d", m.Waiting(), n)
		}
		time.Sleep(time.Millisecond) // DERIVED: paces the looking; nothing is decided by it
	}
}
