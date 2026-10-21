package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// An operator's address takes a key optionally. A local runtime (ollama, LM Studio, a proxy)
// is reached at a base_url the operator wrote, and it ignores the bearer token; the health
// checks demanded OPENAI_API_KEY anyway, for every openai-provider config, so a local
// embedder at an operator's address could not be checked without a placeholder value in
// the environment. The demand is for a hosted endpoint only (no base_url), where the key is
// what authorises the call.
func keyOptionalServer(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/embeddings":
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "model": "e",
				"data":  []map[string]any{{"object": "embedding", "index": 0, "embedding": []float64{0.1, 0.2, 0.3}}},
				"usage": map[string]int{"prompt_tokens": 1, "total_tokens": 1}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"id": "p", "object": "chat.completion", "model": "m",
				"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "pong"}, "finish_reason": "stop"}},
				"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestKeyIsOptionalAtAnOperatorsAddress(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestKeyIsOptionalAtAnOperatorsAddress")()
	t.Setenv("OPENAI_API_KEY", "")
	srv := keyOptionalServer(t)
	ctx := context.Background()

	if got := CheckEmbedHealth(ctx, LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "e"}); got.Kind != HealthReady {
		t.Errorf("a local embedder with no key: kind %q (%s), want ready", got.Kind, got.Detail)
	}
	if got := CheckHealth(ctx, LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"}); got.Kind != HealthReady {
		t.Errorf("a local chat model with no key: kind %q (%s), want ready", got.Kind, got.Detail)
	}
	// Hosted: no address, the key is what authorises the call, and its absence is named
	// without a request.
	if got := CheckHealth(ctx, LLMConfig{Provider: ProviderOpenAI, Model: "m"}); got.Kind != HealthAuthFailed {
		t.Errorf("hosted openai with no key: kind %q, want auth_failed", got.Kind)
	}
	if got := CheckEmbedHealth(ctx, LLMConfig{Provider: ProviderOpenAI, Model: "e"}); got.Kind != HealthAuthFailed {
		t.Errorf("hosted openai embedder with no key: kind %q, want auth_failed", got.Kind)
	}
}
