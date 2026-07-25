package librariansrc

import (
	"bytes"
	"context"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// bigDoc returns a substantial design-document body (~a few KB) so that six of
// them plus a multi-part question exceed a small serving context window — the
// condition under which the reported "I'm ready to help!" filler appeared.
func bigDoc(title, topic string) string {
	var b strings.Builder
	b.WriteString("# " + title + "\n\n")
	for i := 1; i <= 24; i++ {
		b.WriteString("## Section ")
		b.WriteString(topic)
		b.WriteString("\n\nThe ")
		b.WriteString(topic)
		b.WriteString(" subsystem coordinates PR flow, event routing, git transport, ")
		b.WriteString("authentication, and conflict resolution across the distributed nodes. ")
		b.WriteString("It defines message envelopes, retry semantics, idempotency keys, and ")
		b.WriteString("ordering guarantees so that concurrent merges converge deterministically. ")
		b.WriteString("Operators configure timeouts, backoff, and quorum thresholds per repository.\n\n")
	}
	return b.String()
}

// TestReproSynthesisFiller reproduces the generation-stage failure the directive
// describes: a broad, multi-part architectural question over six substantial
// design documents that (before the fix) returns a content-free greeting instead
// of a synthesis. It runs the REAL pkg/librarian.Ask path against the live ollama
// backend (gpt-oss:20b) with full debug tracing, so the step count, per-step
// text/tool-calls, accumulated context size, and final answer are all observable.
//
// Gated behind SHOKA_REPRO=1 (needs the local LLM); it is a diagnostic harness,
// not part of the normal gate.
func TestReproSynthesisFiller(t *testing.T) {
	if envOrLive("SHOKA_REPRO", "") != "1" {
		t.Skip("set SHOKA_REPRO=1 to run the live synthesis-filler reproduction")
	}

	baseURL := envOrLive("SHOKA_GATE_BASE_URL", "http://localhost:11434/v1")
	model := envOrLive("SHOKA_GATE_MODEL", "gpt-oss:20b")
	maxSteps := 12 // production default (config.go: Librarian.MaxSteps unset => 12)

	host := hostPort(baseURL)
	conn, err := net.DialTimeout("tcp", host, 1*time.Second)
	if err != nil {
		t.Fatalf("backend unreachable at %s: %v", host, err)
	}
	_ = conn.Close()
	t.Setenv("OPENAI_API_KEY", "ollama")

	s := newStore(t)
	project(t, s, "gitcote", "development")
	docs := map[string]string{
		"design/2027-07-18-PR-Flow.md":                   bigDoc("PR Flow", "pr-flow"),
		"design/appendix-pr-event-workflow.md":           bigDoc("PR Event Workflow", "pr-event"),
		"design/appendix-rohrpost-messaging-protocol.md": bigDoc("Rohrpost Messaging Protocol", "rohrpost"),
		"design/appendix-git-protocol.md":                bigDoc("Git Protocol", "git-protocol"),
		"design/appendix-git-transport-auth-revised.md":  bigDoc("Git Transport Auth", "git-transport-auth"),
		"design/appendix-merge-and-conflicts.md":         bigDoc("Merge and Conflicts", "merge-conflicts"),
	}
	for path, body := range docs {
		write(t, s, "gitcote", "development", path, body)
	}
	if !s.WaitForWAL(60 * time.Second) {
		t.Fatal("WAL drain timeout")
	}

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	client, cerr := llm.NewClient(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: model})
	if cerr != nil {
		t.Fatalf("NewClient: %v", cerr)
	}
	lib := librarian.New(client, maxSteps).WithLogger(logger)
	corpus := NewCorpus(s, "gitcote", "development").WithLogger(logger)
	root, rerr := s.ProjectPath("gitcote", "development")
	if rerr != nil {
		t.Fatalf("ProjectPath: %v", rerr)
	}

	const question = "Give a comprehensive overview of GitCote's architecture: how the PR flow, " +
		"the PR event workflow, the Rohrpost messaging protocol, the git protocol, git transport " +
		"authentication, and merge/conflict resolution fit together end to end. Cite the relevant " +
		"design documents for each part."

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	res, aerr := lib.Ask(ctx, librarian.Request{
		Question:       question,
		Root:           root,
		IgnorePatterns: []string{".shoka*"},
		Corpus:         corpus,
	})
	t.Logf("=== DEBUG TRACE ===\n%s", logBuf.String())
	if aerr != nil {
		t.Fatalf("Ask error: %v", aerr)
	}
	t.Logf("=== FINAL Answer    (%d chars): %q", len(res.Answer), res.Answer)
	t.Logf("=== FINAL RawAnswer (%d chars): %q", len(res.RawAnswer), res.RawAnswer)
	// P2 cross-check: the structured Trace must agree with the debug log lines above
	// ("step budget exhausted", "forcing final answer", "context size before round-trip").
	t.Logf("=== Trace: Steps=%d BudgetExhausted=%v ForcedFinal=%v MaxContextChars=%d StripPatterns=%v",
		res.Trace.Steps, res.Trace.BudgetExhausted, res.Trace.ForcedFinal, res.Trace.MaxContextChars, res.Trace.StripPatterns)
	t.Logf("=== tool calls: %d", len(res.Calls))
	for i, c := range res.Calls {
		t.Logf("   call[%d] %s path=%q refused=%v", i, c.Tool, c.Path, c.Refused)
	}
}
