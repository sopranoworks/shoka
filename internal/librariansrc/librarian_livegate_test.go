package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, because that is the only thing about a live model
// this repository gets to bound. One model round trip is capped by `librarian.request_timeout`,
// which resolves to pkg/librarian/livecfg's DefaultRequestTimeout — 90 s, itself derived
// from how long the CALLER waits and not from how fast a model is. A row's budget is
// therefore counted in ceilings: at 300 s it is three and a third of them, at 600 s six and
// two thirds, at 900 s ten. A row that has spent that many consecutive full ceilings is not
// a slow model, it is one that has stopped answering — and a gate's budget is never raised
// to find out which.
//

import (
	"context"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// configuredBackend resolves the backend a gate here asks and applies every precondition
// that must hold before a live generation is issued. Provider, endpoint and model are read
// from the REPOSITORY'S OWN test configuration; none of the three is written down in this
// file, because two declarations of the same fact drift.
//
// # Why it does not read the server's file
//
// The reranker's address comes across the same way, and the file NAMES ONE.
//
// So these gates rank with a real cross-encoder as the judge, not with the fusion's own
// order, and their figures are figures about that ranking. `rerank_model` stays empty
// because the working request carried no model field and the server named its own.
//
// Every one of those preconditions is a FAILURE when it does not hold. That is
// livegate's rule and it is the same rule in both modules: a gate that could not
// run is not a gate that passed. An unreachable backend was first made fatal HERE,
// with SHOKA_GATE_ALLOW_SKIP as the one escape; skips were then added beside it
// for an unset config, an absent
// credential and a non-resident model, which made that declaration pointless —
// nobody needs to opt out of something that quietly excuses itself. There is now
// one rule, one declaration, and no loudIfUnreachable parameter: a caller cannot
// ask for the quiet version.
//
// Residency is checked before any generation and is never satisfied BY one: a
// gate that loads a model has evicted whatever the deployment was serving, and
// that is a cost this suite must not impose on the running system.
func configuredBackend(t *testing.T, unchecked string) livecfg.Backend {
	t.Helper()
	return testConfiguredBackend(t, unchecked)
}

// defaultBenchConfig is the bench's default arm — the CONFIGURED backend — for the
// opt-in diagnostics that build on it. It applies only the resolution, not the
// residency precondition the gates apply: a diagnostic is entered deliberately,
// with its own env flag, and some of them exist precisely to measure a model other
// than the resident one. Resolution itself is still a precondition, so its absence
// is a failure under the same declaration.
func defaultBenchConfig(t *testing.T) libbench.Config {
	t.Helper()
	cfg, err := libbench.DefaultConfig()
	if err != nil {
		// A diagnostic reaches this only after the operator turned it on with its
		// own switch. Having asked for a measurement and got no backend to measure,
		// a quiet skip reports the absence of the answer as if it were the answer.
		livegate.Unmet(t, fmt.Sprintf("no configured librarian backend for the bench's default arm (%v)", err),
			"this diagnostic's measurement of the deployment's configured backend")
	}
	return cfg
}

// --- The diagnostics' backend comes from configuration too -------------------
//
// A copy
// of a model name, an embedder name and a local endpoint address in each of them
// would be a hundred independent declarations of which backend this machine
// runs, none of which anything keeps true.
//
// The per-field environment variables went with the literals. There is one knob —
// SHOKA_CONFIG, the config FILE — so an operator who wants a diagnostic pointed at
// a different model writes a config naming it, which is also how the deployment
// says it. A diagnostic entered with nothing configured resolves an empty endpoint
// and fails on its first call, which is louder than measuring a backend nobody
// chose.
//
// Resolution is memoised: these run inside loops and the file does not change
// mid-run.
var diagBackendOnce = sync.OnceValue(func() livecfg.Backend {
	b, _ := livecfg.Resolve()
	return b
})

func diagModel() string  { return diagBackendOnce().Model }
func diagBase() string   { return diagBackendOnce().BaseURL }
func diagEmbed() string  { return diagBackendOnce().Classifier.Model }
func diagOrigin() string { return livecfg.Origin(diagBackendOnce().BaseURL) }

// The reranker is a THIRD endpoint with its own address in the config; a
// diagnostic that compares rerankers reads it from there rather than from a port
// number typed into a test file, which can drift from the port a deployment
// configures.
//
// The fallback beside an environment override is this function's, not an address literal in
// each file, so there is one answer to "which reranker does a diagnostic ask".
//
// The order is: the deployment's configuration if an operator entered one, then the
// repository's own test configuration, then nothing. The middle rung is what replaced the
// literals — `testdata/embedder.yaml` carries `rerank_url` with the provenance beside it.
// Nothing means no reranker, which every caller already handles; a diagnostic is not a gate
// and must not fail a run over an absent optional endpoint.
//
// This function does not read the deployment's configuration. The address, the provider and
// the model of a /v1/rerank diagnostic are one ranker and come from one block of one file; a
// deployment's rerank_url is the shipped ranker's, not this one.
func diagRerankURL() string { return testCrossEncoder().URL }

// testCrossEncoder reads the repository's own test configuration's cross-encoder block.
// Memoised for the same reason diagBackendOnce is: these run inside loops.
var testCrossEncoder = sync.OnceValue(func() libbench.Ranker {
	configs, err := libbench.LoadConfigs(testBackendConfigPath)
	if err != nil || len(configs) != 1 {
		return libbench.Ranker{}
	}
	return configs[0].CrossEncoder
})

// testConfigRerankURL is the cross-encoder block's address.
func testConfigRerankURL() string { return testCrossEncoder().URL }

// diagRerankProvider is the ranking wire the cross-encoder block names for diagRerankURL's
// address. The diagnostics name it from the file rather than leaning on the default.
func diagRerankProvider() string { return testCrossEncoder().Provider }

// diagKey supplies the bearer token a diagnostic's SDK client needs.
//
// The diagnostics used to STAMP a literal ("ollama", "ablate", "seats", …) over
// whatever the operator had exported. That is a value written into source that
// reaches a live request, and it silently broke any run pointed at an endpoint
// that checks the token. This never overwrites an exported key; it supplies an
// inert placeholder only when there is none, which is what a local endpoint
// ignores. It is not a credential and grants nothing.
func diagKey(t *testing.T) {
	t.Helper()
	if os.Getenv("OPENAI_API_KEY") == "" {
		t.Setenv("OPENAI_API_KEY", "local-endpoint-placeholder")
	}
}

var liveGateRan atomic.Bool

// TestLibrarianGate_LiveBackend is the AUTHORITATIVE live-tool health gate. It
// exercises ask_the_librarian's real code path against the SAME backend the live
// server uses — literally the same, now: provider, endpoint and model come from
// the server's own config file via configuredBackend, so the gate's subject and
// the deployment's subject cannot be two different models again. It runs over a
// tiny in-repo corpus (no HuggingFace, no embeddings) so it stays fast and
// deterministic enough to run once per package test run.
//
// It asserts a non-empty, control-token-free,
// harmony-free answer — the combination that a live "400 invalid
// message content type" failure or an empty answer violates. Run once per
// process (atomic guard) so `-race -count=30` triggers a single live call.
//
// It is also, DELIBERATELY, the degrade-route gate: it configures
// no embedder, so every search inside it takes Q.ToClex — the route a deployment
// whose embedder is gone actually runs. Every other live gate runs the fused
// route now; this one keeps the degrade route exercised by name rather than by
// accident of configuration, and its log line says which route it took.
//
// # UNDER WHAT CONDITION THIS ROW OBSERVES ITS SUBJECT
//
// **It observes the configured model's own prose unless the model issues two searches whose
// words no single document of `smoke`'s three holds by itself.**
//
// `TestGate_SmokesCorpusIsCoveredByItsOwnQuestion` measures it. Over three documents the
// refusal rule's bar is this corpus's own median document frequency, so a search is covered
// exactly when the query names a word occurring in ONE of the three — which the case's own
// question does, and so does every paraphrase of its family, and so does `fuigo`. A search
// such as `"toolchain instructions"` or `"toolchain"`, whose terms occur
// nowhere in this corpus at all, falls under the FIRST half of the rule, `Covered == 0`,
// and declining it is right.
//
// So a RED from the check below says the model asked twice in words this corpus does not
// contain.
//
// **It is still not called a sampling gate.** The outcome is determined by the words the
// model chose, and the row says which text it graded either way.
//
// Nothing about `smoke` was changed for this.
func TestLibrarianGate_LiveBackend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianGate_LiveBackend")()
	if !liveGateRan.CompareAndSwap(false, true) {
		t.Skip("live-backend gate already exercised once in this process")
	}

	const unchecked = "that ask_the_librarian's real code path returns a non-empty, " +
		"control-token-free, harmony-free answer against the model the deployment is configured with"

	// Control-token-free and harmony-free are `chatleak`'s catalogue, which is one chat
	// template's syntax: this row is tuned to the LLM role through smoke's own
	// `stripped_clean` element, and the requirement is derived from that element rather
	// than restated here (calibration_test.go).
	st := requireCalibratedForCase(t, "smoke", unchecked)
	backend := configuredBackend(t, unchecked)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	cfg := libbench.Config{
		Name:     "live-gate",
		Provider: backend.Provider,
		BaseURL:  backend.BaseURL,
		Model:    backend.Model,
		MaxSteps: 6,
		// The degrade route is what this gate is FOR (no embedder, deliberately), but
		// the ceiling and the judge are not part of that choice: a deployment whose
		// vector half is unavailable still bounds its generation and still has
		// whatever judge its config installs. Leaving them out made this gate's
		// generation unbounded, which is not the degrade route — it is no route at all.
		RerankURL:      backend.RerankURL,
		RerankModel:    backend.RerankModel,
		RerankProvider: backend.RerankProvider,
		RequestTimeout: backend.RequestTimeout,
	}
	t.Logf("configured backend: provider=%s model=%s endpoint=%s (from %s)",
		backend.Provider, backend.Model, backend.BaseURL, backend.Source)
	t.Logf("route: DEGRADE (no embedder), deliberately — this is the named degrade-route gate")
	rec := libbench.RunTrial(ctx, cfg, libbench.Cases["smoke"])

	t.Logf("Answer (stripped): %q", truncateLive(rec.Answer, 400))
	t.Logf("Answer (raw):      %q", truncateLive(rec.RawAnswer, 400))
	for i, tool := range rec.Tools {
		t.Logf("  call[%d] %s", i, tool)
	}

	// A trial that couldn't run (client build / Ask error / backend went away) is a
	// LOUD failure here — we already confirmed the backend was reachable.
	if rec.Excluded {
		t.Fatalf("LIVE GATE FAIL: trial did not complete: %s", rec.Error)
	}
	// The exact assertions this gate has always made, now read off the record.
	if rec.Empty {
		t.Fatalf("LIVE GATE FAIL: empty answer (raw=%q)", truncateLive(rec.RawAnswer, 200))
	}
	assertJudgeAnswered(t, "smoke", rec)
	// WHOSE text the assertions below are about, said out loud on both outcomes, and
	// refused when it is not the model's. The argument is at liveBackendObservedItsSubject:
	// on a detector-carried refusal `Empty`, `StrippedClean` and the citation check are all
	// vacuously satisfied by a string no chat template produced, so a PASS here would be a
	// pass of this row's subject against text the configured model did not write.
	if sayWhatWasGraded(t, "smoke", rec); !liveBackendObservedItsSubject(rec) {
		t.Errorf("LIVE GATE FAIL: this row's subject went UNOBSERVED — the model issued its "+
			"searches, the coverage rule stopped the loop, and the answer graded below is "+
			"Shoka's own not-found statement rather than the configured model's output.\n"+
			"Nothing is implicated by this: the detector fired correctly and the backend "+
			"answered every request. What is missing is a model answer to judge, and "+
			"`stripped_clean` is tuned to this model's chat template, so passing on a "+
			"string that template never touched would report a check that did not happen.\n"+
			"WHAT THIS MEANS ON THIS CORPUS: smoke is three documents, and a search against "+
			"it is covered exactly when the query names a word occurring in ONE of them. So "+
			"this red says the model asked twice in words the corpus does not contain, as "+
			"\"toolchain instructions\" and \"toolchain\" are. "+
			"See this row's doc comment and TestGate_SmokesCorpusIsCoveredByItsOwnQuestion.\n"+
			"answer: %q", truncateLive(rec.Answer, 300))
	}
	st.Claim(t, libbench.RoleLLM, "smoke/stripped_clean", rec.StrippedClean,
		fmt.Sprintf("LIVE GATE FAIL: control tokens / harmony markup leaked in caller-facing answer: %q", truncateLive(rec.Answer, 200)))
	// A marker the run never handed out is a citation of nothing.
	assertNoFalseCitation(t, "smoke", rec)
}

func truncateLive(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// temporalScaleRan is NOT here: temporal-scale is no longer a gate. It lives beside the
// retired case, in temporal_lift_retired_diag_test.go, with the reason it was retired.
var temporalSameDayRan atomic.Bool

// runTemporalGate exercises a temporal libbench case live and asserts its grade — the
// corrective (newer) document must be surfaced/read so the answer reports the CURRENT
// state and discloses the change. It retries on an EMPTY answer, which is a transient
// ollama first-inference/cold-start hiccup (warming the backend with `smoke`
// first makes it disappear, and it recurs only on the very first call of a fresh
// process) — distinct from a tie-break failure. A NON-EMPTY wrong answer (e.g. still
// non-bare) is a hard failure and is NEVER retried, so a real selection regression is
// caught. It applies the same preconditions as the liveness gate and FAILS on each of
// them: this is a heavier eval, but "heavier" is not a reason for its absence to read as
// a pass. Runs once per process via the atomic guard so -race -count=30 triggers a single
// pass.
//
// # UNDER WHAT CONDITION A DRAW IS GRADEABLE
//
// **A draw yields a synthesis of the model's if and only if the model's query carries a term
// this corpus does not put in every document**, and that condition is the fixture's own
// design rather than the model's luck.
//
// `TestGate_TheSameDayQuestionIsCoveredAndItsNarrowingIsNot` measures it over
// `temporal-same-day`. The case poses its question perfectly well — all four phrasings of its
// family are COVERED, at 50.6%–66.3% of the scale. What is uncovered is a query made only of
// the corpus's topic: `thicket`, `bare`, `non`, `repository`, `repositories`, `layout`,
// `current`, `plaininit`, `denycurrentbranch`, `seed`, `sync`, `sprint` all sit at df 10–12
// of 12, idf 0.039–0.214, which is 1.2%–6.6% of the scale. That is exactly what
// `saturatedNonBareNote` is FOR: every distractor carries the whole topical vocabulary so
// that no natural query isolates the corrective document. **The fixture's premise and the
// refusal rule's premise are in direct opposition** — the corpus is built so that no query
// term distinguishes documents, and the rule declines when no query term distinguishes
// documents — so a model that narrows to the topic produces a void draw by construction.
//
// A draw that asks in the question's own words is gradeable,
// which is the half `TestLibrarianGate_LiveBackend` does not have: over THAT row's corpus no
// query is covered at all.
//
// The census below is what a reader gets instead of a promise, and it is a statement about
// THIS run and never a rate.
func runTemporalGate(t *testing.T, ran *atomic.Bool, caseName string) {
	t.Helper()
	if !ran.CompareAndSwap(false, true) {
		t.Skipf("%s gate already exercised once in this process", caseName)
	}
	unchecked := "that the bounded recency slot and the commit-time tie-break surface " +
		"the corrective document for case " + caseName

	// The temporal rubric grades `stripped_clean`, which is one chat template's syntax, so
	// this row is tuned to the LLM role — derived from the case rather than restated
	// (calibration_test.go).
	st := requireCalibratedForCase(t, caseName, unchecked)
	backend := configuredBackend(t, unchecked)

	// The FUSED route, deliberately. With no embedder
	// every temporal judgement made live is a
	// judgement of the degrade route. The product's route is the fused one; the gate corpus is
	// embedded with the classifier model the deployment configures, and a config that
	// names none is an unmet precondition, exactly as it is for the production-path
	// gate. The degrade route keeps a gate of its own: TestLibrarianGate_LiveBackend
	// exercises it BY NAME.
	if backend.Classifier.Model == "" {
		livegate.Unmet(t, fmt.Sprintf("%s configures no classifier embedding_model, and the temporal gates "+
			"run the fused route", backend.Source),
			"the temporal gate's judgement of the fused route for case "+caseName)
	}
	cfg := libbench.Config{Name: caseName + "-gate", Provider: backend.Provider, BaseURL: backend.BaseURL, Model: backend.Model,
		EmbedModel: backend.Classifier.Model, Vector: true, MaxSteps: 12,
		// From the config file, like every other backend setting this gate uses.
		//
		// SHOKA_GATE_RERANK_URL / _MODEL are GONE, not demoted. To run a
		// two-arm comparison, change the file and re-run, which is also how the
		// model would be changed.
		//
		// The file is
		// testdata/embedder.yaml and it holds rerank_url and rerank_model now, empty;
		// filling them turns this gate's ranking from the fusion's own into a reranked
		// one, which is a different measurement rather than a better one.
		RerankURL:      backend.RerankURL,
		RerankModel:    backend.RerankModel,
		RerankProvider: backend.RerankProvider,
		RequestTimeout: backend.RequestTimeout,
	}.WithEmbedderAt(backend.Classifier.Provider, backend.Classifier.BaseURL)
	if cfg.RerankURL != "" {
		t.Logf("%s gate: reranking via %s (from %s)", caseName, cfg.RerankURL, backend.Source)
	} else {
		t.Logf("%s gate: no reranker — %s configures none, so the fused order is this "+
			"deployment's own shipped ranking", caseName, backend.Source)
	}
	// Each attempt is one independent DRAW of the backend's evaluation state: the state
	// is displaced before every draw (a byte-identical request can
	// return different completions depending on the KV-prefix state it is evaluated
	// under, and a graded outcome can flip between such states on a near-tie). A
	// code regression in the tie-break fails every draw; a near-tie state flip does not
	// — so the gate fails only when every draw fails, and each draw is logged.
	displace, cerr := llm.NewClient(llm.LLMConfig{Provider: backend.Provider, BaseURL: backend.BaseURL, Model: backend.Model})
	if cerr != nil {
		t.Fatalf("%s GATE: cannot build the displacement client for the configured backend %q: %v",
			caseName, backend.Model, cerr)
	}
	var rec libbench.TrialRecord
	const attempts = 3
	// void counts the draws that produced nothing of the model's to grade — the detector
	// ended them, so the rubric's every element is false because nothing was written
	// rather than because the tie-break failed. See temporalDrawOutcome: this is the same
	// category as the empty answer redrawn just below, and it is counted rather than
	// merely skipped so that an all-void run can say what it did not observe instead of
	// naming a selection regression the run produced no evidence for.
	void := 0
	// taken is how many draws were actually spent. The loop stops early on a correct
	// draw, so it is not `attempts`, and the census below needs the real number.
	taken := 0
	for i := 0; i < attempts; i++ {
		taken++
		ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
		if derr := libbench.CanonicalizeBackendState(ctx, displace); derr != nil {
			cancel()
			t.Fatalf("%s GATE: state displacement failed against the configured backend: %v", caseName, derr)
		}
		rec = libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
		cancel()
		if rec.Excluded {
			t.Fatalf("%s GATE: trial did not complete: %s", caseName, rec.Error)
		}
		if rec.Empty {
			t.Logf("%s draw %d/%d returned an empty answer (transient cold-start); redrawing", caseName, i+1, attempts)
			continue
		}
		if sayWhatWasGraded(t, caseName, rec); temporalDrawOutcome(rec) == drawVoid {
			void++
			t.Logf("%s draw %d/%d is VOID, not failed: the coverage rule ended it, so there is "+
				"no synthesis of the model's for this rubric to weigh; redrawing",
				caseName, i+1, attempts)
			continue
		}
		t.Logf("%s draw %d/%d: correct=%v details=%v", caseName, i+1, attempts, rec.Grade.Correct, rec.Grade.Details)
		// Log the calls so a failure's claim is evidence rather than an assumption: a
		// draw where the corrective doc WAS read and the model still answered from a
		// distractor is a synthesis failure, not a selection one, and the two need
		// different fixes.
		t.Logf("  read paths (%d): %v", len(rec.ReadPaths), rec.ReadPaths)
		assertJudgeAnswered(t, caseName, rec)
		if st.Grade(t, caseName, libbench.Cases[caseName], rec.Grade) {
			break
		}
		t.Logf("  answer: %q", truncateLive(rec.Answer, 500))
	}
	if rec.Empty {
		t.Fatalf("%s GATE: answer still empty after %d draws (backend instability, not the tie-break)", caseName, attempts)
	}
	// The draw census, printed on every outcome. `attempts` bounds the draws TAKEN, not
	// the draws that could be graded, so the verdict below may rest on fewer independent
	// states than the three this gate's design claims — and a reader has to be told which.
	// The bound is deliberately not raised to guarantee three gradeable draws: each draw
	// is a live evaluation of somebody's machine, and "retry until it behaves" is as
	// unacceptable as a long occupation.
	t.Logf("%s draws: %d taken of %d, %d void (the coverage rule ended them), %d gradeable — "+
		"the verdict below rests on the gradeable ones", caseName, taken, attempts, void, taken-void)
	if void == attempts {
		t.Fatalf("%s GATE: this row's subject went UNOBSERVED — all %d draws were ended by the "+
			"coverage rule, so every answer graded was Shoka's own not-found statement and no "+
			"synthesis of the model's was produced.\nThis is NOT a tie-break regression and the "+
			"read paths below say nothing about selection: the model's queries found no covered "+
			"terms, the detector stopped the loop, and there was nothing for the rubric to weigh.\n"+
			"What makes a draw void here is a query made only of this corpus's topic — every "+
			"distractor carries the whole topical vocabulary, deliberately, so those terms sit "+
			"at df 10-12 of 12. The case's own question is covered in every phrasing. See this "+
			"function's doc comment and TestGate_TheSameDayQuestionIsCoveredAndItsNarrowingIsNot.",
			caseName, attempts)
	}
	if !st.Grade(t, caseName, libbench.Cases[caseName], rec.Grade) {
		t.Errorf("%s GATE FAIL: rubric failed on EVERY independent state draw (%d draws, state "+
			"displaced between draws) — check the read paths above: corrective doc absent means "+
			"selection regressed, present means synthesis sided with the stale doc "+
			"(details=%v)\nanswer: %q", caseName, attempts, rec.Grade.Details, truncateLive(rec.Answer, 700))
	}
	assertNoFalseCitation(t, caseName, rec)
}

// TestLibrarianGate_TemporalScale WAS here, and is not a gate any more.
//
// It would require the path to LIFT a document past everything that outranks it because it is
// newer — its corpus is built so that no query can isolate that document, which is another
// way of saying no relevance signal is allowed to find it. The only mechanism that passes
// such a test is a date-weighted evaluation, and the product does not have one because it
// is domain optimisation: right for a dated operational log, wrong for a
// specification, a codebase or a set of papers, and the search cannot tell which it is
// serving.
//
// The case itself and its corpus are untouched in libbench (`temporal-scale`), and the
// test that ran it is untouched in temporal_lift_retired_diag_test.go — inert unless an
// operator asks for it, so it is neither a standing red nor a skip standing in for a gate.
//
// What is NOT retired is the TIE rule, which is the neighbouring test below: two documents
// the score cannot separate go to the newer. A tie is not a lift, and removing one for the
// other's reasons would remove the wrong thing.

// TestLibrarianGate_TemporalSameDay — stale and corrective share the SAME filename
// date; only the git-commit-time tie-break (hitLater) can surface the corrective.
func TestLibrarianGate_TemporalSameDay(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianGate_TemporalSameDay")()
	runTemporalGate(t, &temporalSameDayRan, "temporal-same-day")
}
