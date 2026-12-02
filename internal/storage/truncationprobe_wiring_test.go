package storage

// Wiring detectSilentTruncation into SetVectorConfig (open.md item AD, the second half).
//
// silenttruncation_test.go pins the function itself, hermetically, and its own header
// explains why it was NOT wired in directly: a first attempt called it from an unawaited
// goroutine, which raced the vector worker's own concurrent use of the SAME embedder
// instance. This file pins the actual wiring, routed through the worker's own goroutine
// (vecPendingProbe / vecProbeSignal, vector_store.go and vector_worker.go) instead of a
// second direct caller of Embed — proved BOTH for the warning firing correctly and, under
// -race, for not repeating the original concurrency defect.

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func waitForLog(t *testing.T, logs *lockedBuffer, substr string, within time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if strings.Contains(logs.String(), substr) {
			return true
		}
		// DERIVED: a poll interval; the bound is the caller's within, argued at each call.
		time.Sleep(5 * time.Millisecond)
	}
	return strings.Contains(logs.String(), substr)
}

func TestSetVectorConfig_WarnsOfSilentTruncationViaTheWorkersOwnGoroutine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSetVectorConfig_WarnsOfSilentTruncationViaTheWorkersOwnGoroutine")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	// Several real documents, so the worker's initial reconcile is embedding them on
	// its own goroutine at the same time the probe this test is about also runs there
	// — the exact concurrency the original, reverted attempt raced.
	for i := 0; i < 5; i++ {
		_, err := s.WriteFileVersioned("ns", "proj", docPath(i),
			"A short paragraph of ordinary prose, document number "+docNum(i)+".\n", "")
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	s.SetVectorConfig(&VectorIndexConfig{Embedder: truncatingEmbedder{limit: 500}, Model: "truncating"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	require.True(t, waitForLog(t, logs, "vector index: the embedder appears to silently truncate", 30*time.Second),
		"the probe, routed through the worker's own goroutine, must still warn: %s", logs.String())
	assert.Contains(t, logs.String(), "embedding_input_tokens", "the warning must point at the documented remedy")
}

func TestSetVectorConfig_DoesNotWarnWhenTheEmbedderTakesTheWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSetVectorConfig_DoesNotWarnWhenTheEmbedderTakesTheWhole")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "A short paragraph of ordinary prose.\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	logs := &lockedBuffer{}
	s.SetLogger(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))

	s.SetVectorConfig(&VectorIndexConfig{Embedder: wholeEmbedder{}, Model: "whole"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	s.StartVectorWorker(ctx, 0)
	joinAtCleanup(t, s, cancel)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		_, _, embedded, _, _, _ := s.VectorCounters()
		if embedded >= 1 {
			break
		}
		// DERIVED: a poll interval; the 2s deadline above is the bound for the worker to embed one document, after which
		// the assertion runs regardless.
		time.Sleep(5 * time.Millisecond)
	}
	assert.NotContains(t, logs.String(), "silently truncate",
		"an endpoint that embeds the whole input must not be warned about: %s", logs.String())
}

func docPath(i int) string { return fmt.Sprintf("doc%02d.md", i) }
func docNum(i int) string  { return fmt.Sprintf("%02d", i) }
