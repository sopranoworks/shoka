package librariansrc_test

import (
	"context"
	"net"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

var liveGateRan atomic.Bool

// TestLibrarianGate_LiveBackend is the AUTHORITATIVE live-tool health gate. It
// exercises ask_the_librarian's real code path against the SAME backend the live
// server uses (openai provider at ollama's /v1, model gpt-oss:20b by default),
// over a tiny in-repo corpus (no HuggingFace, no embeddings) so it stays fast and
// deterministic enough to run once per `go test ./...`.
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

	// Resolve the backend from the same knobs the live tool is configured with,
	// defaulting to this environment's real Ollama endpoint/model so the test and
	// the live tool cannot drift onto different backends.
	provider := envOrLive("SHOKA_GATE_PROVIDER", llm.ProviderOpenAI)
	baseURL := envOrLive("SHOKA_GATE_BASE_URL", "http://localhost:11434/v1")
	model := envOrLive("SHOKA_GATE_MODEL", "gpt-oss:20b")
	allowSkip := os.Getenv("SHOKA_GATE_ALLOW_SKIP") == "1"

	// Reachability: dial the backend host. Unreachable => LOUD failure by default.
	host := hostPort(baseURL)
	conn, err := net.DialTimeout("tcp", host, 1*time.Second)
	if err != nil {
		if allowSkip {
			t.Skipf("SHOKA_GATE_ALLOW_SKIP=1 and backend unreachable at %s: %v", host, err)
		}
		t.Fatalf("live LLM backend unreachable at %s: %v\n"+
			"This gate treats an unreachable backend as a FAILURE, not a skip: "+
			"ask_the_librarian cannot work without it. Start the local LLM, or set "+
			"SHOKA_GATE_ALLOW_SKIP=1 to opt out on a host with no local LLM.", host, err)
	}
	_ = conn.Close()

	// The SDKs read the key from the environment; ollama accepts the placeholder.
	switch provider {
	case llm.ProviderAnthropic:
		t.Setenv("ANTHROPIC_API_KEY", "ollama")
	default:
		t.Setenv("OPENAI_API_KEY", "ollama")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	cfg := libbench.Config{
		Name:     "live-gate",
		Provider: provider,
		BaseURL:  baseURL,
		Model:    model,
		MaxSteps: 6,
	}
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

func envOrLive(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// hostPort extracts host:port from an http(s) base URL, trimming scheme and path.
func hostPort(baseURL string) string {
	h := strings.TrimPrefix(strings.TrimPrefix(baseURL, "http://"), "https://")
	if i := strings.IndexByte(h, '/'); i >= 0 {
		h = h[:i]
	}
	return h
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
	baseURL := envOrLive("SHOKA_GATE_BASE_URL", "http://localhost:11434/v1")
	model := envOrLive("SHOKA_GATE_MODEL", "gpt-oss:20b")

	conn, err := net.DialTimeout("tcp", hostPort(baseURL), 1*time.Second)
	if err != nil {
		t.Skipf("%s gate: backend unreachable at %s: %v", caseName, hostPort(baseURL), err)
	}
	_ = conn.Close()
	t.Setenv("OPENAI_API_KEY", "ollama")

	cfg := libbench.Config{Name: caseName + "-gate", Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: model, MaxSteps: 12}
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
	displace, cerr := llm.NewClient(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: model})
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
