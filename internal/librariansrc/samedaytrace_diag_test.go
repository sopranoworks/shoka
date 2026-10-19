package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Why did the temporal-same-day gate go empty? (2026-08-07)
//
// The gate reports only the answer and the grade, so a run that returns nothing looks the
// same whatever produced it. This runs the SAME planted case through libbench and prints
// the loop's trace, which is what separates "it converged too early" from "the reduce
// ladder ate it" from "the model never emitted text".
//
// INERT unless SHOKA_SAMEDAY is set.

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestSameDayTraceDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSameDayTraceDiag")()
	if os.Getenv("SHOKA_SAMEDAY") == "" {
		t.Skip("SHOKA_SAMEDAY unset — diagnostic, not part of the gate")
	}
	caseName := slotEnv("SHOKA_SAMEDAY_CASE", "temporal-same-day")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	diagKey(t)

	cfg := libbench.Config{Name: caseName + "-diag", Provider: llm.ProviderOpenAI,
		BaseURL: baseURL, Model: model, MaxSteps: 12}
	for i := 1; i <= 2; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
		rec := libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
		cancel()
		t.Logf("=== attempt %d ===", i)
		t.Logf("  excluded=%v err=%q empty=%v", rec.Excluded, rec.Error, rec.Empty)
		t.Logf("  steps=%d forced_final=%v budget_exhausted=%v search_exhausted=%v",
			rec.Steps, rec.ForcedFinal, rec.BudgetExhausted, rec.SearchExhausted)
		t.Logf("  tools=%v", rec.Tools)
		t.Logf("  read_paths=%v", rec.ReadPaths)
		t.Logf("  citations=%s", librarian.CitationSummary(rec.Citations))
		t.Logf("  raw_answer=%q", rec.RawAnswer)
		t.Logf("  answer=%q", rec.Answer)
	}
}
