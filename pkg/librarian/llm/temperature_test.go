package llm

import (
	"context"
	"strings"
	"testing"
)

// TestOpenAIRequestPinsTemperatureZero is the offline regression guard for the
// librarian-quality fix: the openai request must send temperature=0 so the
// tool-call loop is deterministic instead of inheriting the backend default
// (e.g. ollama's gpt-oss:20b Modelfile pins temperature 1.0, which makes an
// identical question yield a different, occasionally degraded, answer each call).
//
// It needs no live backend: CapturingClient records the request body even when
// the round-trip fails, so pointing it at an unreachable endpoint still captures
// exactly what would have gone on the wire.
func TestOpenAIRequestPinsTemperatureZero(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "test")
	cc := NewCapturingClient(LLMConfig{
		Provider: ProviderOpenAI,
		BaseURL:  "http://127.0.0.1:1/v1", // unreachable on purpose
		Model:    "gpt-oss:20b",
	})

	_, _ = cc.CreateMessage(context.Background(), CreateMessageParams{
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}}},
	})

	if len(cc.Exchanges) == 0 {
		t.Fatal("no request was captured")
	}
	body := string(cc.Exchanges[0].RequestBody)
	if !strings.Contains(body, `"temperature":0`) {
		t.Errorf("openai request does not pin temperature=0; body=%s", body)
	}
}
