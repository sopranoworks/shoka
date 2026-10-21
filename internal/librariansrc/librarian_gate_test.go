package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, because that is the only thing about a live model
// this repository gets to bound. One model round trip is capped by `librarian.request_timeout`,
// which resolves to pkg/librarian/livecfg's DefaultRequestTimeout — 90 s, itself derived
// from how long the CALLER waits and not from how fast a model is. A row's budget is
// therefore counted in ceilings: at 300 s it is three and a third of them, at 600 s six and
// two thirds, at 900 s ten. A row that has spent that many consecutive full ceilings is not
// a slow model, it is one that has stopped answering — and manifest/never.md's *Stopping*
// forbids raising a gate's budget to find out which.
//
// It has never fired in a recorded run; when a row fails, it fails on its rubric.

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// These TestLibrarianGate_* tests run a controlled model + embedder over an
// MMLU/QuALITY/legalbench haystack downloaded from HuggingFace. They are not the
// live-tool health gate (that is TestLibrarianGate_LiveBackend) but they are named
// gates, cmd/gate-reliability drives TestLibrarianGate_ProductionPath as one, and
// they carry the same rule: a precondition they needed and did not have is a
// FAILURE, not a skip. They were "deliberately allowed to SKIP when the backend is
// absent" until 2026-08-20, which is exactly how a sweep of them could report
// green on a host where nothing ran. They cannot run 30x under -race -count=30
// (HuggingFace + minutes of inference), which is what the run-once guards are for.
//
// They used to target LM Studio at localhost:1234 with `qwen3-1.7b` and an
// embedder name, all three written into this file — a backend this deployment has
// never run, kept alive only by the fact that an absent endpoint skipped quietly.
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
	const unchecked = "single-fact recall and the three synthesis failure modes over the PRODUCTION " +
		"corpus (vector index + chunk filter) at MMLU haystack scale"
	backend := configuredBackend(t, unchecked)
	if backend.Classifier.Model == "" {
		livegate.Unmet(t, fmt.Sprintf("%s configures no classifier embedding_model, and these cases need "+
			"the production vector corpus", backend.Source), unchecked)
	}
	return libbench.Config{
		Name:       backend.Provider + "/" + backend.Model,
		Provider:   backend.Provider,
		BaseURL:    backend.BaseURL,
		Model:      backend.Model,
		EmbedModel: backend.Classifier.Model,
		Vector:     true,
		MaxSteps:   0, // librarian's own default
		// The arm's window, as the arm states it: floor unless the arm says own.
		Window:        backend.Window,
		ContextTokens: backend.ContextTokens,
		// The reranker and the ceiling come from the SAME FILE as the provider, the
		// endpoint, the model and the embedding model. Until 2026-08-26 they did not:
		// this config set no RerankURL, and libbench reads an empty one as a nil judge
		// — "the trial ranks by the fusion alone, which is the 'reranker off' arm" —
		// so the gate named for the production path exercised the arm where the last
		// stage of the ranking does not run, and every live quality result taken here
		// was a result about a ranking the deployment does not produce. A deployment
		// that configures no rerank_url still gets a nil judge, which is then its own
		// shipped ranking and correct for it.
		RerankURL:      backend.RerankURL,
		RerankModel:    backend.RerankModel,
		RerankProvider: backend.RerankProvider,
		// Resolved by livecfg, so a deployment that omits the key is graded at the
		// 90s the server gives it rather than with no ceiling at all.
		RequestTimeout: backend.RequestTimeout,
	}.WithEmbedderAt(backend.Classifier.Provider, backend.Classifier.BaseURL)
}

func runGateCase(t *testing.T, caseName string) {
	t.Helper()
	// The calibration rung, first, because it costs no request: a case whose rubric grades
	// an element tuned to a model role does not run against a model it was not calibrated
	// against (calibration_test.go). Which roles those are is asked of the CASE, so a
	// rubric that gains or loses a tuned element changes what this row requires without a
	// second list going stale.
	//
	// The row RUNS on a model it was not calibrated against (2026-10-22): the stance below
	// decides which of its claims are a verdict of the gate and which are a record of the run.
	const unchecked = "single-fact recall and the three synthesis failure " +
		"modes over the PRODUCTION corpus (vector index + chunk filter) at MMLU haystack scale"
	// The raw-answer control-token claim is the catalogue's whatever the case's rubric
	// declares, so the LLM role is asked for explicitly beside the roles the case names.
	st := requireCalibratedForCase(t, caseName, unchecked).And(requireCalibrated(t, libbench.RoleLLM, unchecked))
	cfg := gateBenchConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()

	rec := libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
	if rec.Excluded {
		// Corpus download, index build or backend call did not complete. Every one
		// of those is something this case needed; none of them is a result.
		t.Fatalf("GATE FAIL %s: trial did not complete: %s", caseName, rec.Error)
	}
	// The fixture, stated. A gate that reports a grade and not the corpus it graded
	// leaves the reader to assume the corpus was the one they have in mind, which is
	// exactly what the mixed corpus's silent 20-document shortfall relied on.
	t.Logf("case=%s %s", caseName, rec.Corpus)
	// What the run did with the window it had (2026-10-22): an observation, decided by nothing.
	// It is what lets a result under one window be set beside the other's and the difference
	// read off the run.
	t.Logf("case=%s WINDOW arm=%s window=%s tokens=%d source=%s strategy=%s condensations=%d steps=%d "+
		"searches=%d distinct_docs=%d admitted_chars=%d dropped_docs=%d max_context_chars=%d wall_ms=%d",
		caseName, rec.Config.Name, rec.Config.WindowKind(), rec.WindowTokens, rec.WindowSource, rec.Strategy,
		rec.ReduceDepth, rec.Steps, rec.SearchCount, rec.DistinctDocs, rec.AdmittedChars, rec.DroppedDocs,
		rec.MaxContextChars, rec.WallMS)
	t.Logf("case=%s correct=%v score=%.2f details=%v", caseName, rec.Grade.Correct, rec.Grade.Score, rec.Grade.Details)
	t.Logf("answer(raw): %q", truncateLive(rec.RawAnswer, 400))
	st.Claim(t, libbench.RoleLLM, caseName+"/raw-answer-has-no-control-token", !rec.RawControlTokenLeak,
		fmt.Sprintf("GATE FAIL %s: control tokens in raw answer", caseName))
	if !st.Grade(t, caseName, libbench.Cases[caseName], rec.Grade) {
		t.Errorf("GATE FAIL %s: grade not correct (details=%v)\nanswer: %q", caseName, rec.Grade.Details, truncateLive(rec.RawAnswer, 600))
	}
	assertNoFalseCitation(t, caseName, rec)
	assertJudgeAnswered(t, caseName, rec)
}

// assertJudgeAnswered says what the ranking judge did on this trial, and fails when it
// would not answer.
//
// Until 2026-08-28 a gate could say neither. `f2c00758` made a refusal a Warn carrying
// `calls` and `degraded`; the store's logger was the default discard handler in this
// harness and `TrialRecord` carried no rerank field, so five gates ranked with a
// cross-encoder and the absence of the line was evidence of nothing
// (reports/2026-08-28-the-twelve-again.md §3.1). `libbench.judgeWatch` is the listener and
// `TrialRecord.Rerank` is where it lands.
//
// # Why a refusal FAILS and a judge never asked only LOGS
//
// A refusal is a fault: the endpoint the configuration names was asked and would not
// answer, and the fused order silently stood in for it — so the answer is a perfectly good
// answer and the refusal is invisible in it, which is exactly the case for asserting rather
// than reading the prose.
//
// "Configured and never asked" is a different claim and this cannot yet make it. Whether a
// given case's searches reach the rerank stage at all is a property of the retrieval —
// route, candidate count, corpus — and no run of it exists: the directive that added this
// forbids running a live gate. Turning the log line into an assertion needs one live run to
// establish the baseline, and asserting it blind would be committing a red gate on a fact
// nobody has measured.
func assertJudgeAnswered(t *testing.T, caseName string, rec libbench.TrialRecord) {
	t.Helper()
	if rec.Config.RerankURL == "" {
		t.Logf("case=%s ranking judge: none configured; the order is the fusion's own", caseName)
		return
	}
	t.Logf("case=%s ranking judge: asked %d, refused %d", caseName, rec.Rerank.Calls, rec.Rerank.Refusals)
	if !rec.Rerank.Asked() {
		t.Logf("case=%s ranking judge: a judge is configured and no search reached it, so the "+
			"order this answer was written from is the fusion's whatever the configuration says",
			caseName)
	}
	if rec.Rerank.Refusals > 0 {
		t.Errorf("GATE FAIL %s: the ranking judge would not answer on %d of %d call(s): %s\n"+
			"The fused order stands when it refuses, so this gate would otherwise pass on an "+
			"answer written from an order the configured judge never saw.",
			caseName, rec.Rerank.Refusals, rec.Rerank.Calls, rec.Rerank.Error)
	}
}

// assertNoFalseCitation fails the gate on an answer that carries a marker the run never handed
// out (2026-10-21). The verdict is exact, from the run's own table; no model is asked and no
// file name in the prose is read.
//
// An uncited answer carries no false marker and passes here: citing nothing is not citing
// falsely. What a row requires of the citing itself is its own rubric's (`cites_needle`).
// What the answering model did is logged for every row, whatever it was: how many markers the
// answer carries, how many of them are false, and whether it is uncited.
func assertNoFalseCitation(t *testing.T, caseName string, rec libbench.TrialRecord) {
	t.Helper()
	falses := 0
	for _, r := range rec.References {
		if r.Status == librarian.ReferenceFalse {
			falses++
		}
	}
	t.Logf("case=%s references: %d marker(s), %d false, uncited=%v: %s",
		caseName, len(rec.References), falses, rec.Uncited, referenceSummary(rec.References))
	if falses > 0 {
		t.Errorf("GATE FAIL %s: the answer carries %d marker(s) the run never handed out: %s\nanswer: %q",
			caseName, falses, referenceSummary(rec.References), truncateLive(rec.Answer, 600))
	}
}

// TestLibrarianGate_ProductionPath: single-fact recall of a planted needle in an
// MMLU/QuALITY/legal haystack via the production corpus (vector + chunk filter).
func TestLibrarianGate_ProductionPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianGate_ProductionPath")()
	if !gateProductionRan.CompareAndSwap(false, true) {
		t.Skip("production path gate already exercised once in this process")
	}
	runGateCase(t, "mmlu-recall")
}

// TestLibrarianGate_SynthesisCases: the three synthesis failure modes — multi-fact
// synthesis, decoy-confusion resistance, and compound multi-part queries.
func TestLibrarianGate_SynthesisCases(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianGate_SynthesisCases")()
	if !gateSynthesisRan.CompareAndSwap(false, true) {
		t.Skip("synthesis cases already exercised once in this process")
	}
	t.Run("MultiFact", func(t *testing.T) { runGateCase(t, "mmlu-multifact") })
	t.Run("ContextConfusion", func(t *testing.T) { runGateCase(t, "mmlu-confusion") })
	t.Run("CompoundQuery", func(t *testing.T) { runGateCase(t, "mmlu-compound") })
}
