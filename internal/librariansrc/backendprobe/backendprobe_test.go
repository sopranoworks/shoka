package backendprobe

import (
	"context"
	"encoding/json"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"net/http"
	"net/http/httptest"
	"testing"
)

// stubBackend serves the two OpenAI-compatible endpoints the probes hit.
func stubBackend(t *testing.T, modelIDs []string, promptTokens int, modelsStatus int) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/models", func(w http.ResponseWriter, r *http.Request) {
		if modelsStatus != 0 && modelsStatus != http.StatusOK {
			w.WriteHeader(modelsStatus)
			return
		}
		data := make([]map[string]string, 0, len(modelIDs))
		for _, id := range modelIDs {
			data = append(data, map[string]string{"id": id})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	})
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

func TestModelPresent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestModelPresent")()
	srv := stubBackend(t, []string{"gpt-oss:20b", "nomic-embed-text"}, 0, http.StatusOK)
	ctx := context.Background()

	if ok, err := ModelPresent(ctx, srv.URL, "gpt-oss:20b"); err != nil || !ok {
		t.Errorf("present model: got (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := ModelPresent(ctx, srv.URL, "gpt-oss-32k"); err != nil || ok {
		t.Errorf("absent model: got (%v, %v), want (false, nil)", ok, err)
	}
}

func TestModelPresent_HTTPError(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestModelPresent_HTTPError")()
	srv := stubBackend(t, nil, 0, http.StatusInternalServerError)
	if _, err := ModelPresent(context.Background(), srv.URL, "x"); err == nil {
		t.Error("expected an error on non-200 models list, got nil")
	}
}

func TestModelPresent_Unreachable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestModelPresent_Unreachable")()
	// A closed port yields a transport error, never a false "present".
	if _, err := ModelPresent(context.Background(), "http://127.0.0.1:1/v1", "x"); err == nil {
		t.Error("expected a transport error against an unreachable backend")
	}
}

func TestProbeContextWindow_TruncatedAndNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProbeContextWindow_TruncatedAndNot")()
	// The probe goes through the product's client (2026-09-07), whose SDK reads its key
	// from the environment; a loopback stand-in ignores the value.
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	ctx := context.Background()

	// A tiny reported prompt_tokens vs a ~16k-token needle => truncation observed.
	small := stubBackend(t, nil, 4095, http.StatusOK)
	p, err := ProbeContextWindow(ctx, small.URL, "m")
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
	big := stubBackend(t, nil, 20000, http.StatusOK)
	p2, err := ProbeContextWindow(ctx, big.URL, "m")
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if p2.Truncated {
		t.Errorf("Truncated = true, want false (reported %d >= sent ~%d)", p2.ReportedPromptTokens, p2.SentApproxTokens)
	}
}
