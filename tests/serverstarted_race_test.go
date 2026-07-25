package tests

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestAwaitServerStartedListener_PollsPastFlushRace is the deterministic replay
// harness for a race in the "oauth listener must be started" check. In the live tests the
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
