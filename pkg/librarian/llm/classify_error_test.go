package llm

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/openai/openai-go/v3"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestClassifyError_ThroughWrapping is the load-bearing property behind the curated
// tool-caller error (2026-07-30 §3.2): a call-time failure must classify into the
// SAME taxonomy the startup probe uses, derived from the error that already
// happened — including THROUGH the librarian loop's `fmt.Errorf("...: %w", err)`
// wrapping. If errors.As did not reach the SDK error here, ask_the_librarian would
// have to make a second network call just to label a failure.
func TestClassifyError_ThroughWrapping(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyError_ThroughWrapping")()
	cases := []struct {
		name string
		err  error
		want HealthKind
	}{
		{"404 wrapped ⇒ model_not_found", &openai.Error{StatusCode: 404, Message: `model "gpt-nope" not found`}, HealthModelNotFound},
		{"401 wrapped ⇒ auth_failed", &openai.Error{StatusCode: 401, Type: "authentication_error", Message: "invalid api key"}, HealthAuthFailed},
		{"500 wrapped ⇒ unreachable", &openai.Error{StatusCode: 500, Message: "server error"}, HealthUnreachable},
		{"429 wrapped ⇒ ready (key+model valid)", &openai.Error{StatusCode: 429, Message: "rate limited"}, HealthReady},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := fmt.Errorf("llm round-trip (step %d): %w", 1, tc.err)
			got := ClassifyError(wrapped)
			if got.Kind != tc.want {
				t.Fatalf("ClassifyError(wrapped) = %q, want %q (detail=%q)", got.Kind, tc.want, got.Detail)
			}
			if tc.want != HealthReady && got.Detail == "" {
				t.Fatalf("a non-ready kind must always carry a detail")
			}
		})
	}
}

// TestClassifyError_NonSDKAndNil: a transport error with no HTTP status is
// unreachable (the retryable kind), and nil is not a failure.
func TestClassifyError_NonSDKAndNil(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyError_NonSDKAndNil")()
	if got := ClassifyError(errors.New("dial tcp 127.0.0.1:1: connect: connection refused")); got.Kind != HealthUnreachable {
		t.Fatalf("a dial failure must be unreachable, got %q", got.Kind)
	}
	if got := ClassifyError(nil); got.Kind != HealthReady {
		t.Fatalf("nil must be ready, got %q", got.Kind)
	}
}

// TestCheckEmbedHealth_NoRoundTripCases: the designed embedder probe classifies an
// unusable config WITHOUT making any call — so a misconfigured classifier aborts
// startup immediately rather than waiting out the unreachable retry budget.
func TestCheckEmbedHealth_NoRoundTripCases(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckEmbedHealth_NoRoundTripCases")()
	ctx := context.Background()

	if got := CheckEmbedHealth(ctx, LLMConfig{Provider: "openai"}); got.Kind != HealthMisconfigured {
		t.Fatalf("a missing embedding model must be misconfigured, got %q", got.Kind)
	}
	if got := CheckEmbedHealth(ctx, LLMConfig{Model: "embed-x"}); got.Kind != HealthMisconfigured {
		t.Fatalf("a missing provider must be misconfigured, got %q", got.Kind)
	}
	// anthropic supports no embeddings: NewEmbedder refuses, so this is a config
	// error rather than a network outcome.
	t.Setenv("ANTHROPIC_API_KEY", "present-so-the-key-shortcut-does-not-fire")
	if got := CheckEmbedHealth(ctx, LLMConfig{Provider: "anthropic", Model: "embed-x"}); got.Kind != HealthMisconfigured {
		t.Fatalf("anthropic embeddings must be misconfigured, got %q (detail=%q)", got.Kind, got.Detail)
	}
	// A missing key is named without a round-trip.
	t.Setenv("OPENAI_API_KEY", "")
	got := CheckEmbedHealth(ctx, LLMConfig{Provider: "openai", Model: "embed-x"})
	if got.Kind != HealthAuthFailed {
		t.Fatalf("an empty key must be auth_failed, got %q", got.Kind)
	}
	if got.Detail == "" {
		t.Fatalf("auth_failed must name the environment variable")
	}
}
