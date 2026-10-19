package llm

import (
	"context"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestCreateMessageParams_MaxTokensOverridesTheClientsDefault is open.md item
// CI's proof: a per-call MaxTokens reaches the wire in place of
// defaultMaxTokens, and leaving it zero (every caller but the probe) keeps
// the default.
func TestCreateMessageParams_MaxTokensOverridesTheClientsDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateMessageParams_MaxTokensOverridesTheClientsDefault")()
	t.Setenv("OPENAI_API_KEY", "test")
	cc := NewCapturingClient(LLMConfig{
		Provider: ProviderOpenAI,
		BaseURL:  "http://127.0.0.1:1/v1", // unreachable on purpose
		Model:    "gpt-oss:20b",
	})

	_, _ = cc.CreateMessage(context.Background(), CreateMessageParams{
		Messages:  []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}}},
		MaxTokens: 1,
	})
	if len(cc.Exchanges) == 0 {
		t.Fatal("no request was captured")
	}
	body := string(cc.Exchanges[0].RequestBody)
	if !strings.Contains(body, `"max_completion_tokens":1`) {
		t.Errorf("openai request did not carry the one-token override; body=%s", body)
	}
}

// TestCreateMessageParams_ZeroMaxTokensKeepsTheDefault confirms the ordinary
// case is unaffected: every caller but backendprobe leaves MaxTokens at its
// zero value, and the client's own defaultMaxTokens still reaches the wire.
func TestCreateMessageParams_ZeroMaxTokensKeepsTheDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCreateMessageParams_ZeroMaxTokensKeepsTheDefault")()
	t.Setenv("OPENAI_API_KEY", "test")
	cc := NewCapturingClient(LLMConfig{
		Provider: ProviderOpenAI,
		BaseURL:  "http://127.0.0.1:1/v1",
		Model:    "gpt-oss:20b",
	})

	_, _ = cc.CreateMessage(context.Background(), CreateMessageParams{
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}}},
	})
	if len(cc.Exchanges) == 0 {
		t.Fatal("no request was captured")
	}
	body := string(cc.Exchanges[0].RequestBody)
	want := `"max_completion_tokens":2048`
	if !strings.Contains(body, want) {
		t.Errorf("openai request does not carry the client default %s; body=%s", want, body)
	}
}
