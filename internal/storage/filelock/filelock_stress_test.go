package filelock

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// NOT CEILINGS — the `hold` sleeps are the CONTENTION these tests are about. A lock test
// with no hold has nothing to serialise, so the hold is the subject and its length is what
// makes "they ran in parallel" and "they ran one after the other" distinguishable at all.
// The margin the assertions allow (20ms) is likewise part of the claim.
//
// DERIVED — the `time.After` in a select, and the short sleeps that let a waiter reach the
// point of blocking, come from testspan.InProcessLatency: the worst goroutine start-to-run
// ever measured in this repository is 81µs under the race detector. A one-second ceiling is
// 12,300 times it and a 30ms settle is 370 times it. The ceilings are HANG bounds and have
// never fired in a recorded run.

import (
	"context"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestStress_NoDeadlockNoLeak fires many goroutines at random paths and asserts
// the manager neither deadlocks nor leaks goroutines. Run under -race.
func TestStress_NoDeadlockNoLeak(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStress_NoDeadlockNoLeak")()
	testspan.Repeatable(t, "TestStress_NoDeadlockNoLeak", func() {
		before := runtime.NumGoroutine()

		m := NewManager(Config{MaxLeaseDuration: time.Second, ReaperInterval: 10 * time.Millisecond})

		const goroutines = 400
		const opsEach = 25
		const distinctPaths = 32

		var ops atomic.Int64
		var wg sync.WaitGroup
		for g := 0; g < goroutines; g++ {
			wg.Add(1)
			go func(seed int) {
				defer wg.Done()
				for i := 0; i < opsEach; i++ {
					path := fmt.Sprintf("file-%d.md", (seed*7+i*13)%distinctPaths)
					ctx := context.Background()
					// Occasionally use a short-lived ctx that may cancel mid-wait.
					if i%5 == 0 {
						var cancel context.CancelFunc
						ctx, cancel = context.WithTimeout(context.Background(), time.Millisecond)
						_ = m.WithLock(ctx, fmt.Sprintf("sess-%d", seed), path, func() error {
							ops.Add(1)
							return nil
						})
						cancel()
						continue
					}
					_ = m.WithLock(ctx, fmt.Sprintf("sess-%d", seed), path, func() error {
						ops.Add(1)
						return nil
					})
				}
			}(g)
		}

		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("stress run did not complete; possible deadlock")
		}

		m.Stop()
		if got := ops.Load(); got == 0 {
			t.Fatal("no operations recorded")
		}

		// Allow background acquisition/cleanup goroutines to drain.
		var after int
		for i := 0; i < 50; i++ {
			runtime.GC()
			time.Sleep(20 * time.Millisecond)
			after = runtime.NumGoroutine()
			if after <= before+5 {
				break
			}
		}
		if after > before+10 {
			t.Fatalf("goroutine leak: before=%d after=%d", before, after)
		}
	})
}
