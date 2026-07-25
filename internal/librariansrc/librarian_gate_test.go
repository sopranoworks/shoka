package librariansrc_test

import (
	"context"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// These TestLibrarianGate_* tests are an OPT-IN model-evaluation harness targeting
// LM Studio (localhost:1234) with a controlled model + embedder over an MMLU/
// QuALITY/legalbench haystack downloaded from HuggingFace. They are deliberately
// allowed to SKIP when LM Studio is absent (they are NOT the live-tool health gate,
// which is TestLibrarianGate_LiveBackend), and they cannot run 30× under
// -race -count=30 (HuggingFace + minutes of inference).
//
// Post-fold-in they are thin callers of libbench.RunTrial with the mmlu-* bench
// cases — the corpus builders, dataset loaders, and scorers now live in libbench
// and are shared with cmd/librarian-bench (no duplication). The atomic run-once
// guards are KEPT: not for shared state (RunTrial builds a fresh store per call),
// but so that a `-race -count=30` run on a host where LM Studio IS up triggers a
// single expensive HuggingFace+inference pass, not thirty.
var (
	gateProductionRan atomic.Bool
	gateSynthesisRan  atomic.Bool
)

// gateLMStudioConfig resolves the LM Studio bench config from the same env knobs
// the historical gate used, dials it, and returns whether it is reachable.
func gateLMStudioConfig(t *testing.T) (libbench.Config, bool) {
	t.Helper()
	baseURL := envOrLive("LIBRARIAN_LMSTUDIO_BASE_URL", "http://localhost:1234/v1")
	model := envOrLive("LIBRARIAN_LMSTUDIO_MODEL", "example-model")
	embed := envOrLive("LIBRARIAN_EMBED_MODEL", "text-embedding-nomic-embed-text-v1.5")

	conn, err := net.DialTimeout("tcp", hostPort(baseURL), 500*time.Millisecond)
	if err != nil {
		return libbench.Config{}, false
	}
	_ = conn.Close()
	t.Setenv("OPENAI_API_KEY", "lm-studio")

	return libbench.Config{
		Name:       "lmstudio/" + model,
		Provider:   llm.ProviderOpenAI,
		BaseURL:    baseURL,
		Model:      model,
		EmbedModel: embed,
		Vector:     true,
		MaxSteps:   0, // librarian's own default
	}, true
}

func runGateCase(t *testing.T, caseName string) {
	t.Helper()
	cfg, ok := gateLMStudioConfig(t)
	if !ok {
		t.Skipf("LM Studio not reachable at %s", cfg.BaseURL)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()

	rec := libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
	if rec.Excluded {
		t.Skipf("LM Studio trial did not complete (env): %s", rec.Error)
	}
	t.Logf("case=%s correct=%v score=%.2f details=%v", caseName, rec.Grade.Correct, rec.Grade.Score, rec.Grade.Details)
	t.Logf("answer(raw): %q", truncateLive(rec.RawAnswer, 400))
	if rec.RawControlTokenLeak {
		t.Errorf("GATE FAIL %s: control tokens in raw answer", caseName)
	}
	if !rec.Grade.Correct {
		t.Errorf("GATE FAIL %s: grade not correct (details=%v)\nanswer: %q", caseName, rec.Grade.Details, truncateLive(rec.RawAnswer, 600))
	}
}

// TestLibrarianGate_ProductionPath: single-fact recall of a planted needle in an
// MMLU/QuALITY/legal haystack via the production corpus (vector + chunk filter).
func TestLibrarianGate_ProductionPath(t *testing.T) {
	if !gateProductionRan.CompareAndSwap(false, true) {
		t.Skip("production path gate already exercised once in this process")
	}
	runGateCase(t, "mmlu-recall")
}

// TestLibrarianGate_SynthesisCases: the three synthesis failure modes — multi-fact
// synthesis, decoy-confusion resistance, and compound multi-part queries.
func TestLibrarianGate_SynthesisCases(t *testing.T) {
	if !gateSynthesisRan.CompareAndSwap(false, true) {
		t.Skip("synthesis cases already exercised once in this process")
	}
	t.Run("MultiFact", func(t *testing.T) { runGateCase(t, "mmlu-multifact") })
	t.Run("ContextConfusion", func(t *testing.T) { runGateCase(t, "mmlu-confusion") })
	t.Run("CompoundQuery", func(t *testing.T) { runGateCase(t, "mmlu-compound") })
}
