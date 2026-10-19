package llm

import (
	"encoding/json"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
)

// TestToOpenAIMessages_EmptyAssistantTurnHasContent is the offline regression
// guard for the live "400 invalid message content type: <nil>" bug. gpt-oss:20b
// sometimes replies with empty content and no tool_calls; fromOpenAIMessage then
// yields a block-less assistant Message, and forceFinalAnswer re-sends it. A bare
// {"role":"assistant"} (no content, no tool_calls) makes ollama's OpenAI-compat
// endpoint reject the whole request. The serialized assistant message must always
// carry a content field or tool_calls.
func TestToOpenAIMessages_EmptyAssistantTurnHasContent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToOpenAIMessages_EmptyAssistantTurnHasContent")()
	msgs := []Message{
		{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "question"}}},
		{Role: RoleAssistant, Content: nil}, // block-less reply (empty content, no tools)
		{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "answer now"}}},
	}

	out := toOpenAIMessages("system", msgs)

	// Find the assistant message and confirm it is well-formed: it carries a
	// "content" field (so ollama does not see a nil content with no tool_calls).
	var foundAssistant bool
	for _, m := range out {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("marshal message: %v", err)
		}
		var probe struct {
			Role      string          `json:"role"`
			Content   json.RawMessage `json:"content"`
			ToolCalls json.RawMessage `json:"tool_calls"`
		}
		if err := json.Unmarshal(raw, &probe); err != nil {
			t.Fatalf("unmarshal probe: %v (raw=%s)", err, raw)
		}
		if probe.Role != "assistant" {
			continue
		}
		foundAssistant = true
		hasContent := len(probe.Content) > 0 && string(probe.Content) != "null"
		hasToolCalls := len(probe.ToolCalls) > 0 && string(probe.ToolCalls) != "null"
		if !hasContent && !hasToolCalls {
			t.Errorf("assistant message is malformed (nil content, no tool_calls): %s", raw)
		}
	}
	if !foundAssistant {
		t.Fatal("no assistant message emitted")
	}
}

// TestToSDKMessages_EmptyTurnHasContent guards the identical latent bug on the
// Anthropic path: a block-less turn must not serialize to an empty content array
// (the Anthropic API and ollama's Anthropic-compat endpoint reject it).
func TestToSDKMessages_EmptyTurnHasContent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestToSDKMessages_EmptyTurnHasContent")()
	msgs := []Message{
		{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "question"}}},
		{Role: RoleAssistant, Content: nil}, // block-less reply
	}

	out := toSDKMessages(msgs)
	for i, m := range out {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatalf("marshal message %d: %v", i, err)
		}
		// The content array must be present and non-empty.
		if strings.Contains(string(raw), `"content":[]`) || strings.Contains(string(raw), `"content":null`) {
			t.Errorf("message %d has empty/nil content: %s", i, raw)
		}
	}
}
