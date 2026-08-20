package librariansrc_test

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

// These TestLibrarianGate_* tests are an OPT-IN model-evaluation harness running a
// controlled model + embedder over an MMLU/QuALITY/legalbench haystack downloaded
// from HuggingFace. They are deliberately allowed to SKIP when the backend is
// absent (they are NOT the live-tool health gate, which is
// TestLibrarianGate_LiveBackend), and they cannot run 30× under -race -count=30
// (HuggingFace + minutes of inference).
//
// They used to target LM Studio at localhost:1234 with `qwen3-1.7b` and an
// embedder name, all three written into this file — a backend this deployment has
// never run, kept alive only by the fact that an absent endpoint skips quietly.
// They now evaluate whatever the deployment configures, so a run of them measures
// the model the product actually uses.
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

// gateBenchConfig builds the eval config from the CONFIGURED backend, applying the
// same preconditions every live test here applies (see configuredBackend): a
// configured model, a local endpoint, a credential in the environment,
// reachability, and residency. The vector arm needs the classifier's embedding
// model, which the same config file states; without one there is nothing to build
// the production corpus with and the case skips.
func gateBenchConfig(t *testing.T) libbench.Config {
	t.Helper()
	backend := configuredBackend(t, false)
	if backend.Classifier.Model == "" {
		t.Skipf("%s configures no classifier embedding_model; these cases need the production vector corpus", backend.Source)
	}
	return libbench.Config{
		Name:       backend.Provider + "/" + backend.Model,
		Provider:   backend.Provider,
		BaseURL:    backend.BaseURL,
		Model:      backend.Model,
		EmbedModel: backend.Classifier.Model,
		Vector:     true,
		MaxSteps:   0, // librarian's own default
	}
}

func runGateCase(t *testing.T, caseName string) {
	t.Helper()
	cfg := gateBenchConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()

	rec := libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
	if rec.Excluded {
		t.Skipf("trial did not complete (env): %s", rec.Error)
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
