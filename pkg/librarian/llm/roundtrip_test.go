package llm

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"google.golang.org/genai"
)

// The opaque round-trip token (2026-08-05).
//
// Gemini 3 rejects a functionCall returned without the thoughtSignature it issued,
// which made the librarian's loop (since removed) impossible on that provider — reproduced 3 of 3 in
// reports/2026-08-05-compare-four-synthesis-models-complete.md §4.4, failing at the
// second round-trip every time.
//
// These pin the contract: the bytes come back exactly as they went out, per part;
// a block without one produces a request without the field; and no other provider
// ever puts these bytes on the wire.

func geminiRespWith(parts ...*genai.Part) *genai.GenerateContentResponse {
	return &genai.GenerateContentResponse{
		Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: parts}}},
	}
}

// TestOpaqueRoundTrip_SurvivesTheHop is the defect itself: response → neutral block →
// next request, unchanged.
func TestOpaqueRoundTrip_SurvivesTheHop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpaqueRoundTrip_SurvivesTheHop")()
	sig := []byte{0x00, 0x01, 0xfe, 0xff, 'A', 'b', 0x7f}
	msg := fromGeminiResponse(geminiRespWith(&genai.Part{
		FunctionCall:     &genai.FunctionCall{ID: "c1", Name: "search", Args: map[string]any{"query": "x"}},
		ThoughtSignature: sig,
	}))
	require.Len(t, msg.Content, 1)
	assert.Equal(t, sig, msg.Content[0].OpaqueRoundTrip, "captured from the response part")

	out := toGeminiContents([]Message{msg})
	require.Len(t, out, 1)
	require.Len(t, out[0].Parts, 1)
	assert.Equal(t, sig, out[0].Parts[0].ThoughtSignature,
		"returned byte-identical — not parsed, not regenerated, not truncated")
	require.NotNil(t, out[0].Parts[0].FunctionCall)
	assert.Equal(t, "search", out[0].Parts[0].FunctionCall.Name)
}

// TestOpaqueRoundTrip_PerToolCall is the mistake openai-agents-js PR #718 documents:
// taking the signature from response-level metadata rather than the individual call.
// ThoughtSignature is a field of PART (genai@v1.61.0 types.go:1490), so each call in
// a multi-call step carries its own, and they must not be crossed or shared.
func TestOpaqueRoundTrip_PerToolCall(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpaqueRoundTrip_PerToolCall")()
	sigA, sigB, sigC := []byte("AAA"), []byte("BBB"), []byte("CCC")
	msg := fromGeminiResponse(geminiRespWith(
		&genai.Part{FunctionCall: &genai.FunctionCall{ID: "a", Name: "search"}, ThoughtSignature: sigA},
		&genai.Part{FunctionCall: &genai.FunctionCall{ID: "b", Name: "read"}, ThoughtSignature: sigB},
		&genai.Part{FunctionCall: &genai.FunctionCall{ID: "c", Name: "list"}, ThoughtSignature: sigC},
	))
	require.Len(t, msg.Content, 3)

	out := toGeminiContents([]Message{msg})
	require.Len(t, out[0].Parts, 3)
	for i, want := range [][]byte{sigA, sigB, sigC} {
		assert.Equal(t, want, out[0].Parts[i].ThoughtSignature,
			"call %d must carry ITS OWN signature", i)
	}
}

// TestOpaqueRoundTrip_AbsentStaysAbsent: a block with no token produces a part with
// no field, so a provider that never issues one sees exactly what it saw before.
func TestOpaqueRoundTrip_AbsentStaysAbsent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpaqueRoundTrip_AbsentStaysAbsent")()
	msg := fromGeminiResponse(geminiRespWith(
		&genai.Part{FunctionCall: &genai.FunctionCall{ID: "c1", Name: "search"}},
	))
	require.Len(t, msg.Content, 1)
	assert.Nil(t, msg.Content[0].OpaqueRoundTrip)

	out := toGeminiContents([]Message{msg})
	require.Len(t, out[0].Parts, 1)
	assert.Nil(t, out[0].Parts[0].ThoughtSignature)

	// And it must be absent from the serialized request, not merely empty.
	b, err := json.Marshal(out[0].Parts[0])
	require.NoError(t, err)
	assert.NotContains(t, string(b), "thoughtSignature")
}

// TestOpaqueRoundTrip_OnTextParts: a signature can ride on any part, and this loop
// re-sends assistant text, so text carries it too.
func TestOpaqueRoundTrip_OnTextParts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpaqueRoundTrip_OnTextParts")()
	sig := []byte("text-sig")
	msg := fromGeminiResponse(geminiRespWith(&genai.Part{Text: "thinking out loud", ThoughtSignature: sig}))
	require.Len(t, msg.Content, 1)
	assert.Equal(t, BlockText, msg.Content[0].Type)
	assert.Equal(t, sig, msg.Content[0].OpaqueRoundTrip)

	out := toGeminiContents([]Message{msg})
	assert.Equal(t, sig, out[0].Parts[0].ThoughtSignature)
}

// TestOpaqueRoundTrip_NeverLeaksToAnotherProvider is §2.2: a block produced by one
// provider and handed to another must not put a foreign token on the wire. The other
// converters do not read the field at all, and this asserts that rather than assuming
// it.
func TestOpaqueRoundTrip_NeverLeaksToAnotherProvider(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpaqueRoundTrip_NeverLeaksToAnotherProvider")()
	foreign := []byte("gemini-only-opaque-bytes")
	msgs := []Message{{Role: RoleAssistant, Content: []Block{
		{Type: BlockToolUse, ID: "c1", Name: "search", Input: json.RawMessage(`{"query":"x"}`),
			OpaqueRoundTrip: foreign},
		{Type: BlockText, Text: "hello", OpaqueRoundTrip: foreign},
	}}}

	t.Run("anthropic", func(t *testing.T) {
		b, err := json.Marshal(toSDKMessages(msgs))
		require.NoError(t, err)
		assert.NotContains(t, string(b), string(foreign))
		assert.NotContains(t, strings.ToLower(string(b)), "thoughtsignature")
	})

	t.Run("openai", func(t *testing.T) {
		b, err := json.Marshal(toOpenAIMessages("sys", msgs))
		require.NoError(t, err)
		assert.NotContains(t, string(b), string(foreign))
		assert.NotContains(t, strings.ToLower(string(b)), "thoughtsignature")
	})
}

// TestOpaqueRoundTrip_NotLogged: the token is opaque and must not reach a log. The
// debug snapshot may say a signature was present; it may not carry its value.
func TestOpaqueRoundTrip_NotLogged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpaqueRoundTrip_NotLogged")()
	secret := []byte("SUPER-SECRET-SIGNATURE-BYTES")
	msg := fromGeminiResponse(geminiRespWith(&genai.Part{
		FunctionCall: &genai.FunctionCall{ID: "c1", Name: "search"}, ThoughtSignature: secret,
	}))
	// The snapshot is what gets logged (loop.go logs RawResponse at debug).
	assert.NotContains(t, msg.RawResponse, "SUPER-SECRET",
		"the raw value must not survive into the debug snapshot")
	b64, err := json.Marshal(secret)
	require.NoError(t, err)
	assert.NotContains(t, msg.RawResponse, strings.Trim(string(b64), `"`),
		"nor its base64 encoding, which is how json.Marshal renders []byte")
	assert.Contains(t, msg.RawResponse, "thoughtSignature",
		"the field may still be named, so a misparse stays debuggable")

	// The value must still be carried on the block itself — redaction is for the log
	// only, never for the data.
	assert.Equal(t, secret, msg.Content[0].OpaqueRoundTrip)
}
