package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Reproduction harness for the rohrpost/rohrpost-dev step-budget exhaustion
// (directive 2026-08-01-diagnose-step-budget-exhaustion).
//
// It is INERT unless SHOKA_DIAG_CORPUS points at a copy of a Shoka data
// directory, so it never runs in the ordinary gate. It exists because the failure
// is a LOOP-SHAPE failure — 29 tool calls across 8 steps producing nothing — and
// the only way to see the shape is to record every round-trip: what the model was
// sent, what it asked for, and what came back.
//
// Point it at a COPY. It opens the store read-write (the storage layer writes its
// index/WAL), so it must never be aimed at a live data directory.

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// recordingClient wraps a real llm.Client and keeps the full request/response
// shape of every round-trip. The loop's own debug logs truncate at 200 chars,
// which is enough to notice a problem and not enough to explain one.
type recordingClient struct {
	inner llm.Client
	mu    sync.Mutex
	turns []turn
}

type turn struct {
	Index        int
	Messages     int
	ApproxChars  int
	ToolsOffered int
	// What the model asked for on this turn.
	ToolUses []string
	// Text the model emitted alongside (or instead of) tool calls.
	Text string
	// The tool_result blocks the loop fed IN on this turn (i.e. the last user
	// message), summarised as "N chars" per block.
	ResultsIn []string
	Err       string
	Wall      time.Duration
	Overflow  string
	// Raw is the client's own truncated snapshot of the provider response. It is
	// the only place the SHAPE of a reply is visible — specifically whether a
	// toolless request still came back carrying a function call.
	Raw string
}

func (r *recordingClient) CreateMessage(ctx context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	approx := len(p.System)
	var in []string
	for _, m := range p.Messages {
		for _, b := range m.Content {
			approx += len(b.Text) + len(b.Content) + len(b.Input)
		}
	}
	if n := len(p.Messages); n > 0 {
		for _, b := range p.Messages[n-1].Content {
			switch b.Type {
			case llm.BlockToolResult:
				in = append(in, fmt.Sprintf("result(%d chars, err=%v): %s", len(b.Content), b.IsError, oneLine(b.Content, 90)))
			case llm.BlockText:
				in = append(in, fmt.Sprintf("text(%d chars): %s", len(b.Text), oneLine(b.Text, 90)))
			}
		}
	}

	start := time.Now()
	reply, err := r.inner.CreateMessage(ctx, p)
	wall := time.Since(start)

	t := turn{
		Messages: len(p.Messages), ApproxChars: approx, ToolsOffered: len(p.Tools),
		ResultsIn: in, Wall: wall, Overflow: reply.Overflow.String(),
		Raw: reply.RawResponse,
	}
	if err != nil {
		t.Err = err.Error()
	}
	var texts []string
	for _, b := range reply.Content {
		switch b.Type {
		case llm.BlockToolUse:
			t.ToolUses = append(t.ToolUses, fmt.Sprintf("%s(%s)", b.Name, compactJSON(b.Input)))
		case llm.BlockText:
			if strings.TrimSpace(b.Text) != "" {
				texts = append(texts, b.Text)
			}
		}
	}
	t.Text = strings.Join(texts, " ⏎ ")

	r.mu.Lock()
	t.Index = len(r.turns)
	r.turns = append(r.turns, t)
	r.mu.Unlock()
	return reply, err
}

// ContextWindow forwards the optional capability. Without this the wrapper HIDES
// it from the type assertion in DeriveWindow and the budget silently falls to the
// local floor — measuring the harness rather than the product.
func (r *recordingClient) ContextWindow(ctx context.Context) (int, string, error) {
	if w, ok := r.inner.(llm.ContextWindower); ok {
		return w.ContextWindow(ctx)
	}
	return 0, llm.WindowSourceFallback, fmt.Errorf("inner client does not report a context window")
}

func compactJSON(b json.RawMessage) string {
	var v any
	if json.Unmarshal(b, &v) != nil {
		return oneLine(string(b), 160)
	}
	out, err := json.Marshal(v)
	if err != nil {
		return oneLine(string(b), 160)
	}
	return oneLine(string(out), 160)
}

func oneLine(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

func diagEnv(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

// TestDiag_WhatReadReturns answers directive §2.3 directly: for the documents the
// loop actually opened, what did the model RECEIVE? It prints three shapes per
// path — the raw document, the chunk-filtered read the loop's `read` tool
// produces, and the 1500-char auto-read slice `search` embeds — so "the answer was
// never in the context" can be established rather than inferred.
func TestDiag_WhatReadReturns(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiag_WhatReadReturns")()
	base := os.Getenv("SHOKA_DIAG_CORPUS")
	if base == "" {
		t.Skip("SHOKA_DIAG_CORPUS unset — diagnostic harness, not part of the gate")
	}
	paths := strings.Split(os.Getenv("SHOKA_DIAG_PATHS"), ",")
	if len(paths) == 0 || paths[0] == "" {
		t.Skip("SHOKA_DIAG_PATHS unset")
	}
	question := os.Getenv("SHOKA_DIAG_QUESTION")
	if question == "" {
		t.Fatal("SHOKA_DIAG_QUESTION is required")
	}
	ns := diagEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := diagEnv("SHOKA_DIAG_PROJECT", "rohrpost-dev")
	baseURL := diagEnv("SHOKA_DIAG_BASE_URL", diagBase())
	embedModel := diagEnv("SHOKA_DIAG_EMBED_MODEL", diagEmbed())
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: embedModel})
	if err != nil {
		t.Fatalf("embedder: %v", err)
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: embedModel})

	corpus := librariansrc.NewCorpus(s, ns, proj)
	corpus.WithVectorSearch(s)

	t.Logf("=== QUESTION === %s", question)
	for _, p := range paths {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		full, err := corpus.Read(ctx, p, 0, 1<<30)
		if err != nil {
			t.Logf("%s: read whole failed: %v", p, err)
			continue
		}
		filtered, err := corpus.Read(ctx, p, 0, 0)
		if err != nil {
			t.Logf("%s: filtered read failed: %v", p, err)
			continue
		}
		auto := string(filtered)
		truncated := false
		if len(auto) > 1500 { // autoReadMaxChars, as search applies it
			auto, truncated = auto[:1500], true
		}
		t.Logf("--- %s", p)
		t.Logf("    whole=%d chars   chunk_filtered=%d chars   search_auto_read=%d chars (truncated=%v)",
			len(full), len(filtered), len(auto), truncated)
		t.Logf("    WHAT THE MODEL SEES VIA search (the %d chars above):\n%s\n<<<END>>>", len(auto), auto)
		if truncated {
			t.Logf("    WHAT THE 1500-CHAR CAP CUT OFF (%d chars):\n%s\n<<<END>>>",
				len(filtered)-1500, string(filtered)[1500:])
		}
	}
}

// TestDiag_SearchOrder shows WHICH documents win the three auto-read slots and in
// what order, for a set of queries. The slots are what the model actually gets
// content for; everything else arrives as a path and a snippet.
func TestDiag_SearchOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiag_SearchOrder")()
	base := os.Getenv("SHOKA_DIAG_CORPUS")
	if base == "" {
		t.Skip("SHOKA_DIAG_CORPUS unset — diagnostic harness, not part of the gate")
	}
	queries := strings.Split(os.Getenv("SHOKA_DIAG_QUERIES"), "|")
	if len(queries) == 0 || queries[0] == "" {
		t.Skip("SHOKA_DIAG_QUERIES unset")
	}
	ns := diagEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := diagEnv("SHOKA_DIAG_PROJECT", "rohrpost-dev")
	baseURL := diagEnv("SHOKA_DIAG_BASE_URL", diagBase())
	embedModel := diagEnv("SHOKA_DIAG_EMBED_MODEL", diagEmbed())
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()
	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: embedModel})
	if err != nil {
		t.Fatalf("embedder: %v", err)
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: embedModel})

	corpus := librariansrc.NewCorpus(s, ns, proj)
	corpus.WithVectorSearch(s)

	for _, q := range queries {
		q = strings.TrimSpace(q)
		if q == "" {
			continue
		}
		hits, err := corpus.Search(ctx, q, 10)
		if err != nil {
			t.Logf("search %q failed: %v", q, err)
			continue
		}
		t.Logf("--- query %q -> %d hits (first 3 win the auto-read slots)", q, len(hits))
		for i, h := range hits {
			slot := "        "
			if i < 3 {
				slot = "AUTO-READ"
			}
			t.Logf("    [%d] %s %-62s offset=%d snippet=%s", i, slot, h.Path, h.Offset, oneLine(h.Snippet, 50))
		}
	}
}

// TestDiag_StepBudgetExhaustion runs one question through the REAL Ask path over
// a copied corpus and prints the whole transcript.
func TestDiag_StepBudgetExhaustion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiag_StepBudgetExhaustion")()
	base := os.Getenv("SHOKA_DIAG_CORPUS")
	if base == "" {
		t.Skip("SHOKA_DIAG_CORPUS unset — diagnostic harness, not part of the gate")
	}
	ns := diagEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := diagEnv("SHOKA_DIAG_PROJECT", "rohrpost-dev")
	baseURL := diagEnv("SHOKA_DIAG_BASE_URL", diagBase())
	model := diagEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := diagEnv("SHOKA_DIAG_EMBED_MODEL", diagEmbed())
	question := os.Getenv("SHOKA_DIAG_QUESTION")
	if question == "" {
		t.Fatal("SHOKA_DIAG_QUESTION is required")
	}
	maxSteps := 8
	if v := os.Getenv("SHOKA_DIAG_MAX_STEPS"); v != "" {
		if _, err := fmt.Sscanf(v, "%d", &maxSteps); err != nil {
			t.Fatalf("bad SHOKA_DIAG_MAX_STEPS: %v", err)
		}
	}
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	s, err := storage.NewFSGitStorage(base)
	if err != nil {
		t.Fatalf("open store at %s: %v", base, err)
	}
	defer s.Close()

	embedder, err := llm.NewEmbedder(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: embedModel})
	if err != nil {
		t.Fatalf("embedder: %v", err)
	}
	if _, err := embedder.Embed(ctx, "probe"); err != nil {
		t.Fatalf("embedder probe: %v", err)
	}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: embedder, Model: embedModel})

	corpus := librariansrc.NewCorpus(s, ns, proj).WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelWarn})))
	corpus.WithVectorSearch(s)

	inner, err := llm.NewClient(llm.LLMConfig{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: model})
	if err != nil {
		t.Fatalf("client: %v", err)
	}
	rc := &recordingClient{inner: inner}

	lib := librarian.New(rc, maxSteps)
	lib.SetFingerprint(librarian.Fingerprint{Provider: llm.ProviderOpenAI, BaseURL: baseURL, Model: model})
	// An operator override, when set, stands in for the derived window. This exists
	// to test the INVERSION: Layer 1's similarity-ranked per-document cap only binds
	// when the window is small, so a LARGER window disables the relevance-aware cap
	// and leaves search's fixed 1500-char prefix slice as the only one that acts.
	if v := os.Getenv("SHOKA_DIAG_CONTEXT_TOKENS"); v != "" {
		var tokens int
		if _, err := fmt.Sscanf(v, "%d", &tokens); err != nil {
			t.Fatalf("bad SHOKA_DIAG_CONTEXT_TOKENS: %v", err)
		}
		lib.SetContextWindow(tokens, model)
		t.Logf("context window OVERRIDDEN to %d tokens", tokens)
	} else {
		declareDiagWindow(t, lib)
	}

	root, err := s.ProjectPath(ns, proj)
	if err != nil {
		t.Fatalf("project path: %v", err)
	}

	t.Logf("=== QUESTION ===\n%s", question)
	t.Logf("corpus=%s/%s root=%s model=%s max_steps=%d", ns, proj, root, model, maxSteps)

	start := time.Now()
	res, askErr := lib.Ask(ctx, librarian.Request{
		Question:       question,
		Root:           root,
		IgnorePatterns: []string{".shoka*"},
		Corpus:         corpus,
	})
	wall := time.Since(start)

	t.Logf("=== TRANSCRIPT (%d model round-trips) ===", len(rc.turns))
	for _, tn := range rc.turns {
		t.Logf("--- turn %d | messages=%d approx_chars=%d tools_offered=%d wall=%s overflow=%s",
			tn.Index, tn.Messages, tn.ApproxChars, tn.ToolsOffered, tn.Wall.Round(time.Millisecond), tn.Overflow)
		for _, in := range tn.ResultsIn {
			t.Logf("      IN  %s", in)
		}
		if tn.Err != "" {
			t.Logf("      ERR %s", tn.Err)
		}
		if tn.Text != "" {
			t.Logf("      TXT (%d chars) %s", len(tn.Text), oneLine(tn.Text, 400))
		}
		for _, tu := range tn.ToolUses {
			t.Logf("      OUT %s", tu)
		}
		if tn.Text == "" && len(tn.ToolUses) == 0 && tn.Err == "" {
			t.Logf("      (empty reply: no text, no tool calls)")
		}
		// A reply with NO text is the one that costs an answer; show its wire form.
		if tn.Text == "" {
			t.Logf("      RAW %s", tn.Raw)
		}
	}

	t.Logf("=== CALLS (%d) ===", len(res.Calls))
	for i, c := range res.Calls {
		t.Logf("  call[%02d] %-7s %-60s refused=%v %s", i, c.Tool, oneLine(c.Path, 60), c.Refused, oneLine(c.Detail, 80))
	}

	tr := res.Trace
	t.Logf("=== TRACE ===")
	t.Logf("  steps=%d budget_exhausted=%v forced_final=%v max_context_chars=%d",
		tr.Steps, tr.BudgetExhausted, tr.ForcedFinal, tr.MaxContextChars)
	t.Logf("  budget_chars=%d budget_tokens=%d budget_source=%s admitted_chars=%d strategy=%s reduce_depth=%d",
		tr.BudgetChars, tr.BudgetTokens, tr.BudgetSource, tr.AdmittedChars, tr.Strategy, tr.ReduceDepth)
	t.Logf("  dropped_docs=%v dropped_chunks=%d truncated_chunks=%d truncated_chars=%d overflow=%s",
		tr.DroppedDocs, tr.DroppedChunks, tr.TruncatedChunks, tr.TruncatedChars, tr.Overflow.String())
	t.Logf("  strip_patterns=%v tool_calls=%d raw_answer_len=%d wall=%s",
		tr.StripPatterns, len(res.Calls), len(res.RawAnswer), wall.Round(time.Millisecond))
	t.Logf("=== ANSWER (err=%v) ===\n%s", askErr, res.Answer)
	if res.RawAnswer != res.Answer {
		t.Logf("=== RAW ANSWER ===\n%s", res.RawAnswer)
	}
}
