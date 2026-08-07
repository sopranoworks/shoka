package librariansrc_test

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
)

func TestSameDayTraceDiag(t *testing.T) {
	if os.Getenv("SHOKA_SAMEDAY") == "" {
		t.Skip("SHOKA_SAMEDAY unset — diagnostic, not part of the gate")
	}
	caseName := slotEnv("SHOKA_SAMEDAY_CASE", "temporal-same-day")
	baseURL := slotEnv("SHOKA_DIAG_BASE", "http://localhost:11434/v1")
	model := slotEnv("SHOKA_DIAG_MODEL", "gpt-oss:20b")
	t.Setenv("OPENAI_API_KEY", "ollama")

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
