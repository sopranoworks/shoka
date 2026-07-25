package librariansrc

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

var liveGateRan atomic.Bool

var liveGateControlTokenRe = regexp.MustCompile(`<\|[^|]*\|>`)

// liveGateHarmonyRe flags any leaked gpt-oss harmony channel/tool artifact that
// the strip should have removed from the caller-facing answer, in any wrapper
// form: a <|channel|> token, a bracketed (【…】 or […]) harmony keyword, or the
// to=functions routing syntax. It must not match legit 【path†Lx-Ly】 citations.
var liveGateHarmonyRe = regexp.MustCompile(`<\|channel\|>|[【\[]\s*(?:commentary|analysis|to=functions|functions\.(?:search|read|list))|to=functions\.`)

// TestLibrarianGate_LiveBackend is the AUTHORITATIVE live-tool health gate. It
// exercises ask_the_librarian's real code path against the SAME backend the live
// server uses (openai provider at ollama's /v1, model gpt-oss:20b by default),
// over a tiny in-repo corpus (no HuggingFace, no embeddings) so it stays fast and
// deterministic enough to run once per `go test ./...`.
//
// Unlike the LM-Studio MMLU gates (TestLibrarianGate_ProductionPath/_Scale/
// _SynthesisCases), an unreachable backend here is a LOUD FAILURE, not a silent
// skip: in this environment the local LLM is a standard part of the setup, so
// "the backend was down" must fail the gate rather than pass it silently. The one
// deliberate escape hatch is SHOKA_GATE_ALLOW_SKIP=1 — set it on hosts with no
// local LLM (CI) to opt into skipping.
//
// It asserts a non-empty, control-token-free, error-free answer — the exact
// combination that today's live "400 invalid message content type: <nil>" and
// the empty-answer recurrence both violated. Run once per process (atomic guard)
// so `-race -count=30` triggers a single live call, not thirty.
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
	case llm.ProviderOpenAI:
		t.Setenv("OPENAI_API_KEY", "ollama")
	case llm.ProviderAnthropic:
		t.Setenv("ANTHROPIC_API_KEY", "ollama")
	}

	// --- Tiny in-repo corpus (no network) ---
	s := newStore(t)
	project(t, s, "gate", "live")
	write(t, s, "gate", "live", "changelog/2026-07-03-fuigo-install.md",
		"# Build Tool Installation\n\n"+
			"fuigo installation was added to README.md on July 3, 2026.\n\n"+
			"The setup procedure for the build tool is documented in the project's\n"+
			"main README file, including prerequisites and configuration options.\n")
	write(t, s, "gate", "live", "docs/backend-stack.md",
		"# Backend Stack\n\nThe backend server is written in Go (version 1.26.2).\n")
	write(t, s, "gate", "live", "docs/unrelated.md",
		"# Meeting Notes\n\nThe team discussed scheduling for the next sprint.\n")

	if !s.WaitForWAL(60 * time.Second) {
		t.Fatal("WAL drain timeout")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()

	client, clientErr := llm.NewClient(llm.LLMConfig{Provider: provider, BaseURL: baseURL, Model: model})
	if clientErr != nil {
		t.Fatalf("NewClient: %v", clientErr)
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	lib := librarian.New(client, 6).WithLogger(logger)

	corpus := NewCorpus(s, "gate", "live").WithLogger(logger)

	root, rootErr := s.ProjectPath("gate", "live")
	if rootErr != nil {
		t.Fatalf("ProjectPath: %v", rootErr)
	}

	const question = "When was the build tool's setup procedure added to the project documentation?"
	res, askErr := lib.Ask(ctx, librarian.Request{
		Question:       question,
		Root:           root,
		IgnorePatterns: []string{".shoka*"},
		Corpus:         corpus,
	})
	if askErr != nil {
		t.Logf("Debug log:\n%s", logBuf.String())
		t.Fatalf("ask_the_librarian FAILED against %s (%s): %v", baseURL, model, askErr)
	}

	t.Logf("Answer (stripped): %q", truncateLive(res.Answer, 400))
	t.Logf("Answer (raw):      %q", truncateLive(res.RawAnswer, 400))
	for i, c := range res.Calls {
		t.Logf("  call[%d] %s path=%q refused=%v", i, c.Tool, c.Path, c.Refused)
	}

	// Assert on the caller-facing answer (res.Answer, post-strip) — that is what
	// the ask_the_librarian tool actually returns. The raw answer may carry
	// gpt-oss harmony artifacts (control tokens, 【commentary to=functions…】
	// trailers); the librarian's strip must remove them so the caller gets a
	// clean, non-empty answer.
	if strings.TrimSpace(res.Answer) == "" {
		t.Logf("Debug log:\n%s", logBuf.String())
		t.Fatalf("LIVE GATE FAIL: empty answer with %d tool calls (raw=%q)", len(res.Calls), truncateLive(res.RawAnswer, 200))
	}
	if liveGateControlTokenRe.MatchString(res.Answer) {
		t.Errorf("LIVE GATE FAIL: control tokens leaked in answer: %q", truncateLive(res.Answer, 200))
	}
	if liveGateHarmonyRe.MatchString(res.Answer) {
		t.Errorf("LIVE GATE FAIL: gpt-oss harmony markup leaked in answer: %q", truncateLive(res.Answer, 200))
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
