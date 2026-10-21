package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, counted in ceilings. One model round trip is capped
// by `librarian.request_timeout`, which resolves to pkg/librarian/livecfg's
// DefaultRequestTimeout (90 s — itself derived from the caller's patience, not the model's
// speed). Three hundred seconds is three and a third of those. This file drives a STAND-IN,
// which answers in this process and makes no model call at all, so the budget covers only
// the corpus build, the retrieval and the ranking: it cannot be reached by a slow model
// because there is none, only by a build that has stopped. It has never fired in a recorded
// run.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestReproSynthesisFiller reproduces the generation-stage failure the
// synthesis-filler investigation described — a broad, multi-part architectural
// question over six substantial design documents that (before the fix) returned a
// content-free greeting instead of a synthesis. It is now a thin wrapper over the
// bench's `synthesis-6doc` case run through libbench.RunTrial, so it shares the
// corpus/question/grading with the bench rather than duplicating them.
//
// Gated behind SHOKA_REPRO=1 (needs the local LLM); a diagnostic harness, not part
// of the normal gate.
func TestReproSynthesisFiller(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReproSynthesisFiller")()
	if os.Getenv("SHOKA_REPRO") != "1" {
		t.Skip("set SHOKA_REPRO=1 to run the live synthesis-filler reproduction")
	}
	const unchecked = "the synthesis-6doc reproduction: whether a broad multi-part " +
		"question over six design documents still returns a content-free greeting"

	// The greeting it looks for is three spellings one model was observed to write, so the
	// reproduction is tuned to the LLM role — through synthesis-6doc's own `not_filler`
	// element, which is where the calibration is declared (calibration_test.go).
	_ = requireCalibratedForCase(t, "synthesis-6doc", unchecked) // a diagnostic: it asserts nothing
	backend := configuredBackend(t, unchecked)

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	cfg := libbench.Config{
		Name:     "synthesis-repro",
		Provider: backend.Provider,
		BaseURL:  backend.BaseURL,
		Model:    backend.Model,
		MaxSteps: 12, // production default (config.go: Librarian.MaxSteps unset => 12)
	}
	rec := libbench.RunTrial(ctx, cfg, libbench.Cases["synthesis-6doc"])
	if rec.Excluded {
		t.Fatalf("trial did not complete: %s", rec.Error)
	}

	t.Logf("=== FINAL Answer (%d chars): %q", len(rec.Answer), truncateLive(rec.Answer, 600))
	t.Logf("=== Trace: Steps=%d BudgetExhausted=%v ForcedFinal=%v MaxContextChars=%d StripPatterns=%v",
		rec.Steps, rec.BudgetExhausted, rec.ForcedFinal, rec.MaxContextChars, rec.StripPatterns)
	t.Logf("=== read paths: %v", rec.ReadPaths)
	t.Logf("=== grade: correct=%v score=%.2f details=%v", rec.Grade.Correct, rec.Grade.Score, rec.Grade.Details)
}
