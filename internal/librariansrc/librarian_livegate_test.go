package librariansrc_test

import (
	"context"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// configuredBackend resolves the backend THE DEPLOYMENT IS CONFIGURED WITH and
// applies every precondition that must hold before a live generation is issued.
// Provider, endpoint and model are read from the server's own config file (see
// livecfg); none of the three is written down in this file, because two
// declarations of the same fact drift and on 2026-08-20 they had.
//
// loudIfUnreachable keeps the property the 2026-07-24 directive put here: for
// the liveness gate an unreachable backend is a FAILURE, not a silent skip,
// with SHOKA_GATE_ALLOW_SKIP=1 the one escape hatch. What changed is its
// subject — it is now "the CONFIGURED backend is unreachable" rather than "a
// localhost address compiled into this file is unreachable". An unconfigured
// deployment skips: there is no backend to declare down.
//
// Residency is checked before any generation and is never satisfied BY one: a
// gate that loads a model has evicted whatever the deployment was serving, and
// that is a cost this suite must not impose on the running system.
func configuredBackend(t *testing.T, loudIfUnreachable bool) livecfg.Backend {
	t.Helper()
	backend, err := livecfg.Resolve()
	if err != nil {
		t.Skipf("no configured librarian backend: %v", err)
	}
	if strings.TrimSpace(backend.BaseURL) == "" {
		t.Skipf("%s configures no base_url, so the provider would be called at its own hosted endpoint; these gates call local endpoints only", backend.Source)
	}
	if present, names := backend.KeyPresent(); !present {
		t.Skipf("no credential in the environment for provider %q (the SDK reads %s; Shoka never handles a key)",
			backend.Provider, strings.Join(names, " or "))
	}

	host := livecfg.HostPort(backend.BaseURL)
	conn, derr := net.DialTimeout("tcp", host, 1*time.Second)
	if derr != nil {
		if loudIfUnreachable && os.Getenv("SHOKA_GATE_ALLOW_SKIP") != "1" {
			t.Fatalf("configured LLM backend unreachable at %s (from %s): %v\n"+
				"This gate treats an unreachable CONFIGURED backend as a FAILURE, not a skip: "+
				"ask_the_librarian cannot work without it. Start the backend, or set "+
				"SHOKA_GATE_ALLOW_SKIP=1 to opt out on a host with no local LLM.", host, backend.Source, derr)
		}
		t.Skipf("configured backend unreachable at %s (from %s): %v", host, backend.Source, derr)
	}
	_ = conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	loaded, known, perr := livecfg.Resident(ctx, backend.BaseURL, backend.Model)
	if perr != nil {
		t.Skipf("could not read residency at %s: %v", livecfg.Origin(backend.BaseURL), perr)
	}
	if known && !loaded {
		t.Skipf("configured model %q is not resident at %s (holding %v); a gate must not be the thing that loads a model",
			backend.Model, livecfg.Origin(backend.BaseURL), livecfg.ResidentNames(ctx, backend.BaseURL))
	}
	return backend
}

// defaultBenchConfig is the bench's default arm — the CONFIGURED backend — for the
// opt-in diagnostics that build on it. It applies only the resolution, not the
// residency precondition the gates apply: a diagnostic is entered deliberately,
// with its own env flag, and some of them exist precisely to measure a model other
// than the resident one.
func defaultBenchConfig(t *testing.T) libbench.Config {
	t.Helper()
	cfg, err := libbench.DefaultConfig()
	if err != nil {
		t.Skipf("no configured librarian backend for the bench's default arm: %v", err)
	}
	return cfg
}

// --- The diagnostics' backend comes from configuration too -------------------
//
// Every opt-in harness in this package used to carry its own copy of
// "gpt-oss:20b", "nomic-embed-text" and "http://localhost:11434/v1" as the
// fallback of a per-field environment variable. That is the live gate's defect
// one scope down: a hundred independent declarations of which backend this
// machine runs, none of which anything kept true. They read the deployment's
// config file now.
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
// number typed into a test file. (The one that was typed in — 127.0.0.1:18123 —
// is not the port this deployment configures, which is the same class of drift
// this whole change is about, in a place nobody had looked.)
func diagRerankURL() string   { return diagBackendOnce().RerankURL }
func diagRerankModel() string { return diagBackendOnce().RerankModel }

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
// It shares CODE with the config-bench — it runs the bench's `smoke` case through
// libbench.RunTrial — but its PURPOSE and GATING are unchanged: an unreachable
// backend is a LOUD FAILURE, not a silent skip (the local LLM is a standard part
// of this environment), with SHOKA_GATE_ALLOW_SKIP=1 the one escape hatch for a
// host with no local LLM. It asserts a non-empty, control-token-free,
// harmony-free answer — the exact combination that today's live "400 invalid
// message content type" and empty-answer recurrences violated. Run once per
// process (atomic guard) so `-race -count=30` triggers a single live call.
func TestLibrarianGate_LiveBackend(t *testing.T) {
	if !liveGateRan.CompareAndSwap(false, true) {
		t.Skip("live-backend gate already exercised once in this process")
	}

	backend := configuredBackend(t, true)

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	cfg := libbench.Config{
		Name:     "live-gate",
		Provider: backend.Provider,
		BaseURL:  backend.BaseURL,
		Model:    backend.Model,
		MaxSteps: 6,
	}
	t.Logf("configured backend: provider=%s model=%s endpoint=%s (from %s)",
		backend.Provider, backend.Model, backend.BaseURL, backend.Source)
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
	if !rec.StrippedClean {
		t.Errorf("LIVE GATE FAIL: control tokens / harmony markup leaked in caller-facing answer: %q", truncateLive(rec.Answer, 200))
	}
}

func truncateLive(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

var (
	temporalScaleRan   atomic.Bool
	temporalSameDayRan atomic.Bool
)

// runTemporalGate exercises a temporal libbench case live and asserts its grade — the
// corrective (newer) document must be surfaced/read so the answer reports the CURRENT
// state and discloses the change. It retries on an EMPTY answer, which is a transient
// ollama first-inference/cold-start hiccup (proven: warming the backend with `smoke`
// first makes it disappear, and it recurs only on the very first call of a fresh
// process) — distinct from a tie-break failure. A NON-EMPTY wrong answer (e.g. still
// non-bare) is a hard failure and is NEVER retried, so a real selection regression is
// caught. Skips when the backend is unreachable (heavier eval, not the liveness gate);
// runs once per process via the atomic guard so -race -count=30 triggers a single pass.
func runTemporalGate(t *testing.T, ran *atomic.Bool, caseName string) {
	t.Helper()
	if !ran.CompareAndSwap(false, true) {
		t.Skipf("%s gate already exercised once in this process", caseName)
	}
	backend := configuredBackend(t, false)

	cfg := libbench.Config{Name: caseName + "-gate", Provider: backend.Provider, BaseURL: backend.BaseURL, Model: backend.Model, MaxSteps: 12}
	// The gate runs UNRERANKED unless an operator points it at a rerank endpoint. That
	// keeps the shipped gate exactly as it was while making the reranked arm runnable
	// against the same case, which is what a two-arm comparison of this case needs.
	cfg.RerankURL = os.Getenv("SHOKA_GATE_RERANK_URL")
	cfg.RerankModel = os.Getenv("SHOKA_GATE_RERANK_MODEL")
	if cfg.RerankURL != "" {
		t.Logf("%s gate: rerank ARM ON via %s", caseName, cfg.RerankURL)
	}
	// Each attempt is one independent DRAW of the backend's evaluation state: the state
	// is displaced before every draw (2026-08-10 measured that a byte-identical request
	// returns different completions depending on the KV-prefix state it is evaluated
	// under, and that a graded outcome can flip between such states on a near-tie). A
	// code regression in the tie-break fails every draw; a near-tie state flip does not
	// — so the gate fails only when every draw fails, and each draw is logged.
	displace, cerr := llm.NewClient(llm.LLMConfig{Provider: backend.Provider, BaseURL: backend.BaseURL, Model: backend.Model})
	if cerr != nil {
		t.Skipf("%s gate: cannot build displacement client (env): %v", caseName, cerr)
	}
	var rec libbench.TrialRecord
	const attempts = 3
	for i := 0; i < attempts; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 240*time.Second)
		if derr := libbench.CanonicalizeBackendState(ctx, displace); derr != nil {
			cancel()
			t.Skipf("%s gate: state displacement failed (env): %v", caseName, derr)
		}
		rec = libbench.RunTrial(ctx, cfg, libbench.Cases[caseName])
		cancel()
		if rec.Excluded {
			t.Skipf("%s trial did not complete (env): %s", caseName, rec.Error)
		}
		if rec.Empty {
			t.Logf("%s draw %d/%d returned an empty answer (transient cold-start); redrawing", caseName, i+1, attempts)
			continue
		}
		t.Logf("%s draw %d/%d: correct=%v details=%v", caseName, i+1, attempts, rec.Grade.Correct, rec.Grade.Details)
		// Log the calls so a failure's claim is evidence rather than an assumption: a
		// draw where the corrective doc WAS read and the model still answered from a
		// distractor is a synthesis failure, not a selection one, and the two need
		// different fixes.
		t.Logf("  read paths (%d): %v", len(rec.ReadPaths), rec.ReadPaths)
		if rec.Grade.Correct {
			break
		}
		t.Logf("  answer: %q", truncateLive(rec.Answer, 500))
	}
	if rec.Empty {
		t.Fatalf("%s GATE: answer still empty after %d draws (backend instability, not the tie-break)", caseName, attempts)
	}
	if !rec.Grade.Correct {
		t.Errorf("%s GATE FAIL: rubric failed on EVERY independent state draw (%d draws, state "+
			"displaced between draws) — check the read paths above: corrective doc absent means "+
			"selection regressed, present means synthesis sided with the stale doc "+
			"(details=%v)\nanswer: %q", caseName, attempts, rec.Grade.Details, truncateLive(rec.Answer, 700))
	}
}

// TestLibrarianGate_TemporalScale — distinct-date corrective doc truncated out of
// search on unfixed code; the bounded recency slot must surface it.
func TestLibrarianGate_TemporalScale(t *testing.T) {
	runTemporalGate(t, &temporalScaleRan, "temporal-scale")
}

// TestLibrarianGate_TemporalSameDay — stale and corrective share the SAME filename
// date; only the git-commit-time tie-break (hitLater) can surface the corrective.
func TestLibrarianGate_TemporalSameDay(t *testing.T) {
	runTemporalGate(t, &temporalSameDayRan, "temporal-same-day")
}
