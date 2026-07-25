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
