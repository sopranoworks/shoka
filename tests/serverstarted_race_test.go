package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the `context.WithTimeout` around a live MCP session is a HANG bound on a real
// HTTP round trip to a server in another process. The slowest such round trip ever measured
// on this machine is 35.363ms (2026-09-11, 51 trips through pkg/testspan's Trip spans; the
// same measurement derives internal/config's defaultShutdownGrace). Every budget here is
// three to four orders of magnitude above it, so it cannot be reached by a slow server, only
// by one that stopped answering.
//
// DERIVED — the settle sleeps (20ms, 50ms, 100ms) exist where the thing being waited for
// announces nothing, and their floor is testspan.InProcessLatency (81µs, the worst goroutine
// start-to-run measured here under -race): fifty milliseconds is 617 times it.
//
// DERIVED — the sub-second net.DialTimeout is a bound on a LOOPBACK connect, not on a
// server: a connect to 127.0.0.1 completes in microseconds or is refused immediately, so
// 100–200ms is three orders of magnitude of headroom and a longer value would only make a
// port probe slower to say "nothing is there".

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestAwaitServerStartedListener_PollsPastFlushRace is the deterministic replay
// harness for the "oauth listener must be started" flake. In the live tests the
// server's listener port is bound (net.Listen) BEFORE a goroutine writes the
// `msg="starting server"` line to the log (see cmd/shoka/main.go
// bindListener/serveListener), so a positive check that runs right after an
// awaitReady port-dial can read the log before that line is flushed. A one-shot
// serverStartedListener then returns false and the assertion flakes.
//
// This reproduces that ordering deterministically: the line is absent at first
// (the one-shot read misses it), then written slightly later from another
// goroutine — and awaitServerStartedListener must poll past the gap and observe it.
func TestAwaitServerStartedListener_PollsPastFlushRace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAwaitServerStartedListener_PollsPastFlushRace")()
	logPath := filepath.Join(t.TempDir(), "server.log")
	if err := os.WriteFile(logPath, []byte("earlier startup lines\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Precondition: the listener line is not in the log yet, so the one-shot read
	// (the old, racy check) observes "not started" — exactly the flake window.
	if serverStartedListener(t, logPath, "MCP-oauth") {
		t.Fatal("precondition failed: the listener line should not be present yet")
	}

	// The line is flushed a little later, from a different goroutine — as the real
	// serving goroutine does after the port is already bound.
	go func() {
		time.Sleep(150 * time.Millisecond)
		f, err := os.OpenFile(logPath, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			return
		}
		defer f.Close()
		_, _ = f.WriteString(`level=INFO msg="starting server" name=MCP-oauth addr=127.0.0.1:12345` + "\n")
	}()

	// The polling helper must wait past the flush and observe the line.
	if !awaitServerStartedListener(t, logPath, "MCP-oauth", 2*time.Second) {
		t.Fatal("awaitServerStartedListener did not observe the listener line after it was written")
	}
}
