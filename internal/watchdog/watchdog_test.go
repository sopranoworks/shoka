package watchdog

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/stretchr/testify/require"
)

// A write transaction held on an index past the bound is reported once, at WARN, with the
// holder, every tool call in flight, and the stacks of the goroutines — the evidence a
// hang would otherwise need SIGQUIT to produce.
func TestAnIndexWriteHeldPastTheBoundIsReportedOnceWithStacks(t *testing.T) {
	ix, err := index.Create(filepath.Join(t.TempDir(), "p.index.db"), "ns", "proj", recency.KeyLen)
	require.NoError(t, err)
	defer ix.Close()

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	calls := NewRegistry()
	end := calls.Begin(Holder{Detail: "write_file", Project: "ns/proj", Request: "req-1", Session: "sess-1"})
	defer end() // a second call is harmless

	bound := 20 * time.Millisecond
	cfg := Config{Bound: bound, Logger: log, Calls: calls, Sources: []Source{func() []Holder {
		if h, ok := ix.WriteHeld(); ok {
			return []Holder{{Kind: "index_write", Project: "ns/proj", Detail: h.Label, Since: h.Since}}
		}
		return nil
	}}}
	reported := map[string]struct{}{}

	release := make(chan struct{})
	held := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- ix.UpdateForTest("index.replace_all", func() error { close(held); <-release; return nil })
	}()
	<-held

	Check(cfg, reported)
	require.Empty(t, buf.String(), "reported before the bound")

	// DERIVED: twice the test's own bound, the time after which a holder must be overdue.
	time.Sleep(2 * bound)
	Check(cfg, reported)
	out := buf.String()
	require.Contains(t, out, "held longer than the request timeout")
	require.Contains(t, out, "kind=index_write")
	require.Contains(t, out, "index.replace_all")
	require.Contains(t, out, "ns/proj")
	require.Contains(t, out, "tool=write_file", "every tool call in flight is listed")
	require.Contains(t, out, "req-1")
	require.Contains(t, out, "sess-1")
	require.Contains(t, out, "goroutine ", "the stacks of the goroutines are in the line")
	require.Contains(t, out, "UpdateForTest", "and one of them is the holder's")

	n := strings.Count(out, "held longer than the request timeout")
	Check(cfg, reported)
	require.Equal(t, n, strings.Count(buf.String(), "held longer than the request timeout"), "reported once, not every pass")

	close(release)
	require.NoError(t, <-done)
	end()
	Check(cfg, reported)
	require.Empty(t, reported, "a released holder is forgotten")
}

func TestARunStopsWithItsContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		Run(ctx, Config{Bound: time.Hour, Logger: slog.New(slog.DiscardHandler)})
		close(stopped)
	}()
	cancel()
	select {
	case <-stopped:
	// DERIVED: a hang bound on an in-process handoff (a goroutine reaching a closed context).
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return after its context was cancelled")
	}
}
