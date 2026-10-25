package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every provider must carry a CLIENT-CHOSEN tool-call id through both halves of the
// pairing (2026-08-06).
//
// The librarian's loop substituted a deterministic id for the one the backend minted (the
// loop has since been removed), so each converter has to round-trip whatever it is given rather than anything it issued itself.
// 8565b3a exercised only the openai path; these cover the three Shoka speaks.
//
// The constraint the providers actually impose is INTERNAL consistency — the tool result's
// id must match the tool call's id in the messages the client SENDS — and both APIs are
// stateless, so there is no server-side record of an issued id to contradict. See
// openai-openapi ChatCompletionMessageToolCall.id (a bare string, no stated format) and
// Anthropic's tool-use guide ("its tool_use_id must match the id from the tool_use block
// above ... the assistant's previous response is included so Claude has the full history").

func wireMessages() []Message {
	return []Message{
		{Role: RoleAssistant, Content: []Block{
			{Type: BlockToolUse, ID: "call_0_0", Name: "search", Input: json.RawMessage(`{"q":1}`)},
			{Type: BlockToolUse, ID: "call_0_1", Name: "read", Input: json.RawMessage(`{"q":2}`)},
		}},
		{Role: RoleUser, Content: []Block{
			{Type: BlockToolResult, ToolUseID: "call_0_0", Content: "first"},
			{Type: BlockToolResult, ToolUseID: "call_0_1", Content: "second"},
		}},
	}
}

func TestWire_OpenAICarriesClientIDs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWire_OpenAICarriesClientIDs")()
	b, err := json.Marshal(toOpenAIMessages("sys", wireMessages()))
	require.NoError(t, err)
	s := string(b)
	for _, id := range []string{"call_0_0", "call_0_1"} {
		assert.Equal(t, 2, strings.Count(s, id),
			"%s must appear exactly twice: the assistant tool_call and its tool message", id)
	}
}

func TestWire_AnthropicCarriesClientIDs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWire_AnthropicCarriesClientIDs")()
	b, err := json.Marshal(toSDKMessages(wireMessages()))
	require.NoError(t, err)
	s := string(b)
	for _, id := range []string{"call_0_0", "call_0_1"} {
		assert.Equal(t, 2, strings.Count(s, id),
			"%s must appear as the tool_use id and as its tool_result tool_use_id", id)
	}
}

// Gemini pairs a FunctionResponse to its FunctionCall by NAME, resolving the id when one is
// present. A deterministic id must keep that resolution correct — and in particular must not
// cross the two calls over.
func TestWire_GeminiPairsByNameAndKeepsIDs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWire_GeminiPairsByNameAndKeepsIDs")()
	contents := toGeminiContents(wireMessages())
	var calls, responses []string
	for _, c := range contents {
		for _, p := range c.Parts {
			if p.FunctionCall != nil {
				calls = append(calls, p.FunctionCall.Name+"="+p.FunctionCall.ID)
			}
			if p.FunctionResponse != nil {
				responses = append(responses, p.FunctionResponse.Name+"="+p.FunctionResponse.ID)
			}
		}
	}
	assert.Equal(t, []string{"search=call_0_0", "read=call_0_1"}, calls)
	assert.Equal(t, []string{"search=call_0_0", "read=call_0_1"}, responses,
		"each response must resolve to its OWN call's name and id, never the other's")
}
