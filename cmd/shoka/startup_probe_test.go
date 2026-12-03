package main

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// capture returns a logger writing to a buffer, so the OPERATOR-VISIBLE output of
// a slow or failed start can be asserted verbatim (added requirement 2: a silent
// wait is a defect).
func capture() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})), &buf
}

// noSleep makes the bounded retry deterministic: the budget is consumed without
// spending real time, so the retry path is testable at full speed.
func noSleep(context.Context, time.Duration) error { return nil }

func probeReturning(kinds ...llm.HealthKind) (func(context.Context, llm.LLMConfig) llm.HealthResult, *int) {
	calls := 0
	i := 0
	return func(context.Context, llm.LLMConfig) llm.HealthResult {
		calls++
		k := kinds[i]
		if i < len(kinds)-1 {
			i++
		}
		return llm.HealthResult{Kind: k, Detail: "detail for " + string(k)}
	}, &calls
}

func testProbe(check func(context.Context, llm.LLMConfig) llm.HealthResult) capabilityProbe {
	return capabilityProbe{
		name:  "librarian",
		cfg:   llm.LLMConfig{Provider: "openai", Model: "gpt-x", BaseURL: "http://localhost:1/v1"},
		check: check,
	}
}

// TestVerify_PermanentKindsAbortImmediately is the abort table's first half: a
// kind that will never self-heal must fail the start on the FIRST attempt, never
// burning the retry budget on a certainty.
func TestVerify_PermanentKindsAbortImmediately(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVerify_PermanentKindsAbortImmediately")()
	for _, kind := range []llm.HealthKind{llm.HealthModelNotFound, llm.HealthAuthFailed, llm.HealthMisconfigured} {
		t.Run(string(kind), func(t *testing.T) {
			check, calls := probeReturning(kind)
			logger, buf := capture()
			err := verifyDeclaredCapabilities(context.Background(),
				[]capabilityProbe{testProbe(check)}, 60*time.Second, logger, noSleep)
			if err == nil {
				t.Fatalf("%s must abort startup", kind)
			}
			if *calls != 1 {
				t.Fatalf("%s must not be retried: got %d probe calls, want 1", kind, *calls)
			}
			// The abort message must name capability, kind, provider, model, endpoint.
			msg := err.Error()
			for _, want := range []string{"librarian", string(kind), "openai", "gpt-x", "http://localhost:1/v1"} {
				if !strings.Contains(msg, want) {
					t.Fatalf("abort message %q missing %q", msg, want)
				}
			}
			if !strings.Contains(buf.String(), "aborting") {
				t.Fatalf("the abort must be logged; got:\n%s", buf.String())
			}
		})
	}
}

// TestVerify_UnreachableRetriesThenAborts is the abort table's second half: a
// merely-unreachable backend is waited for (a co-starting ollama must not
// permanently block Shoka) but the wait is BOUNDED and ends in an abort.
func TestVerify_UnreachableRetriesThenAborts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVerify_UnreachableRetriesThenAborts")()
	check, calls := probeReturning(llm.HealthUnreachable)
	logger, buf := capture()
	err := verifyDeclaredCapabilities(context.Background(),
		[]capabilityProbe{testProbe(check)}, 20*time.Second, logger, noSleep)
	if err == nil {
		t.Fatal("an unreachable backend must eventually abort")
	}
	if *calls < 3 {
		t.Fatalf("unreachable must be RETRIED within the budget: got %d probe calls", *calls)
	}
	out := buf.String()
	// Requirement 2: each attempt reports capability, kind, attempt and remaining
	// budget, and says plainly that no ports are open.
	for _, want := range []string{
		"verifying declared capabilities before opening any port",
		"retrying (no ports are open)", "attempt=", "remaining_budget=", "kind=unreachable",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("progress output missing %q; got:\n%s", want, out)
		}
	}
}

// TestVerify_UnreachableThenReadyStarts: the retry exists to succeed. A backend
// that comes up during the window lets startup proceed.
func TestVerify_UnreachableThenReadyStarts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVerify_UnreachableThenReadyStarts")()
	check, calls := probeReturning(llm.HealthUnreachable, llm.HealthUnreachable, llm.HealthReady)
	logger, buf := capture()
	if err := verifyDeclaredCapabilities(context.Background(),
		[]capabilityProbe{testProbe(check)}, 60*time.Second, logger, noSleep); err != nil {
		t.Fatalf("a backend that becomes reachable must start: %v", err)
	}
	if *calls != 3 {
		t.Fatalf("want 3 probe calls (2 failures + 1 success), got %d", *calls)
	}
	if !strings.Contains(buf.String(), "all declared capabilities verified; opening ports") {
		t.Fatalf("success must be reported; got:\n%s", buf.String())
	}
}

// TestVerify_ReadyStartsImmediately: the happy path costs exactly one call and
// still announces what it verified.
func TestVerify_ReadyStartsImmediately(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVerify_ReadyStartsImmediately")()
	check, calls := probeReturning(llm.HealthReady)
	logger, buf := capture()
	if err := verifyDeclaredCapabilities(context.Background(),
		[]capabilityProbe{testProbe(check)}, 60*time.Second, logger, noSleep); err != nil {
		t.Fatalf("ready must start: %v", err)
	}
	if *calls != 1 {
		t.Fatalf("want exactly 1 probe call, got %d", *calls)
	}
	if !strings.Contains(buf.String(), "capability ready") {
		t.Fatalf("readiness must be reported; got:\n%s", buf.String())
	}
}

// TestVerify_NoDeclaredCapabilities: nothing declared ⇒ no work and no noise, so
// a server with no librarian/embedding starts exactly as before.
func TestVerify_NoDeclaredCapabilities(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVerify_NoDeclaredCapabilities")()
	logger, buf := capture()
	if err := verifyDeclaredCapabilities(context.Background(), nil, time.Minute, logger, noSleep); err != nil {
		t.Fatalf("no declared capabilities must be a no-op: %v", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("no declared capabilities must log nothing; got:\n%s", buf.String())
	}
}

// TestDeclaredProbes covers which capabilities fail-fast: only EXPLICIT
// declarations that have a backend of their own - the embedding role. The librarian has none.
func TestDeclaredProbes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeclaredProbes")()
	yes, no := true, false

	t.Run("an explicit librarian has no backend of its own to probe", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian = config.LLMConfig{Enabled: &yes, Provider: "openai", Model: "gpt-x"}
		if got := declaredProbes(cfg, libconfig.New("", nil, nil)); len(got) != 0 {
			t.Fatalf("ask_the_librarian is semantic search and needs no chat backend, got %+v", got)
		}
	})

	t.Run("inferred librarian is NOT probed", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian = config.LLMConfig{Provider: "openai", Model: "gpt-x"} // no Enabled
		if got := declaredProbes(cfg, libconfig.New("", nil, nil)); len(got) != 0 {
			t.Fatalf("an inferred librarian must not fail-fast, got %+v", got)
		}
	})

	t.Run("librarian off + embedding on probes only the embedding role", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian = config.LLMConfig{Enabled: &no, Provider: "openai"}
		cfg.Librarian.Embedding = config.EmbeddingConfig{Enabled: true, EmbeddingModel: "embed-x"}
		got := declaredProbes(cfg, libconfig.New("", nil, nil))
		if len(got) != 1 || got[0].name != "embedding" {
			t.Fatalf("want only an embedding probe, got %+v", got)
		}
		if got[0].cfg.Model != "embed-x" || got[0].cfg.Provider != "openai" {
			t.Fatalf("embedding probe must use the resolved embedder config, got %+v", got[0].cfg)
		}
	})

	t.Run("librarian on + embedding on probes only the embedding role", func(t *testing.T) {
		cfg := &config.Config{}
		cfg.Librarian = config.LLMConfig{Enabled: &yes, Provider: "openai", Model: "gpt-x"}
		cfg.Librarian.Embedding = config.EmbeddingConfig{Enabled: true, EmbeddingModel: "embed-x"}
		got := declaredProbes(cfg, libconfig.New("", nil, nil))
		if len(got) != 1 || got[0].name != "embedding" {
			t.Fatalf("want only the embedding role probe, got %+v", got)
		}
	})
}
