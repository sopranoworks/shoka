package backendprobe

import (
	"context"
	"encoding/json"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"net/http"
	"net/http/httptest"
	"testing"
)

// stubBackend serves the one OpenAI-compatible endpoint the probe hits.
func stubBackend(t *testing.T, promptTokens int) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		// The shape the product's client parses: id, object, model, one choice, usage.
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "probe", "object": "chat.completion", "model": "m",
			"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": ""}, "finish_reason": "length"}},
			"usage":   map[string]int{"prompt_tokens": promptTokens, "completion_tokens": 1, "total_tokens": promptTokens + 1},
		})
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestProbeContextWindow_TruncatedAndNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProbeContextWindow_TruncatedAndNot")()
	// The probe goes through the product's client (2026-09-07), whose SDK reads its key
	// from the environment; a loopback stand-in ignores the value.
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	ctx := context.Background()

	// A tiny reported prompt_tokens vs a ~16k-token needle => truncation observed.
	small := stubBackend(t, 4095)
	p, err := ProbeContextWindow(ctx, "openai", small.URL, "m")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if p.ReportedPromptTokens != 4095 {
		t.Errorf("ReportedPromptTokens = %d, want 4095", p.ReportedPromptTokens)
	}
	if p.SentApproxTokens <= p.ReportedPromptTokens {
		t.Errorf("SentApproxTokens (%d) should exceed reported (%d)", p.SentApproxTokens, p.ReportedPromptTokens)
	}
	if !p.Truncated {
		t.Errorf("Truncated = false, want true (sent ~%d, reported 4095)", p.SentApproxTokens)
	}

	// A backend that reports the full prompt => not truncated (window >= sent).
	big := stubBackend(t, 20000)
	p2, err := ProbeContextWindow(ctx, "openai", big.URL, "m")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if p2.Truncated {
		t.Errorf("Truncated = true, want false (reported %d >= sent ~%d)", p2.ReportedPromptTokens, p2.SentApproxTokens)
	}
}
