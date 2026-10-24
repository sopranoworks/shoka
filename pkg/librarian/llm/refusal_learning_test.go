package llm

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What a request that is too large produces, per style and per server, and whether the
// correction's trigger (ClassifyOverflow) recognises it (2026-10-24).
//
// The chat window starts from the resting window when no step states one, and the
// librarian's in-call correction (796f107) is what brings it down. That correction fires
// on two observations: an empty answer, and a refusal ClassifyOverflow recognises. Halving
// does not need the wording of a refusal; RECOGNISING that a refusal is about size might,
// and for a style whose refusal is not recognised the first query would fail with the
// resting window and never be retried. So the recognition is pinned here against the
// REAL client of each style, through its real SDK, with a server that states nothing on
// its models path and refuses an oversized request in the style's own way - Shoka told
// nothing about which is listening.
//
// FIDELITY: these are httptest servers SHAPED like the refusals named. The openai, ollama
// and LM Studio texts are transcriptions of what those servers sent (overflow_test.go,
// lmstudio_test.go); the anthropic text is the one anthropicTooLong was written against;
// the gemini status and wording are documentation, not an observation - no gemini service
// exists in this environment.

// refusalServer states nothing on any GET and refuses every POST with status and body.
func refusalServer(t *testing.T, status int, body string) *swapServer {
	t.Helper()
	return newSwapServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	})
}

func oversizedParams() CreateMessageParams {
	return CreateMessageParams{
		System: "s",
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText,
			Text: strings.Repeat("The quick brown fox jumps over the lazy dog. ", 50)}}}},
	}
}

func TestRefusalLearning_PerStyle(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRefusalLearning_PerStyle")()
	ctx := context.Background()

	t.Run("openai style, OpenAI's own refusal", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "test")
		s := refusalServer(t, http.StatusBadRequest, `{"error":{"message":"This model's maximum context length is 32768 tokens. However, your messages resulted in 50011 tokens. Please reduce the length of the messages.","type":"invalid_request_error","param":"messages","code":"context_length_exceeded"}}`)
		c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
		_, err := c.CreateMessage(ctx, oversizedParams())
		require.Error(t, err)
		o, ok := ClassifyOverflow(err)
		require.True(t, ok, "the openai style's refusal must be recognised: %v", err)
		assert.Equal(t, 32768, o.WindowTokens)
	})

	t.Run("openai style, a server that states its window in a field (llama.cpp)", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "test")
		s := refusalServer(t, http.StatusBadRequest, `{"error":{"code":400,"message":"request (50011 tokens) exceeds the available context size (32768 tokens), try increasing it","type":"exceed_context_size_error","n_prompt_tokens":50011,"n_ctx":32768}}`)
		c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
		_, err := c.CreateMessage(ctx, oversizedParams())
		require.Error(t, err)
		o, ok := ClassifyOverflow(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, 32768, o.WindowTokens)
	})

	t.Run("openai style, LM Studio's prose", func(t *testing.T) {
		t.Setenv("OPENAI_API_KEY", "test")
		s := refusalServer(t, http.StatusBadRequest, `{"error":"The number of tokens to keep from the initial prompt is greater than the context length (n_keep: 9014>= n_ctx: 4096). Try to load the model with a larger context length, or provide a shorter input"}`)
		c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
		_, err := c.CreateMessage(ctx, oversizedParams())
		require.Error(t, err)
		o, ok := ClassifyOverflow(err)
		require.True(t, ok, "%v", err)
		assert.Equal(t, 4096, o.WindowTokens)
	})

	t.Run("anthropic style", func(t *testing.T) {
		t.Setenv("ANTHROPIC_API_KEY", "test")
		s := refusalServer(t, http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"prompt is too long: 250011 tokens > 200000 maximum"}}`)
		c := newAnthropicClient(LLMConfig{Provider: "anthropic", BaseURL: s.srv.URL, Model: "the-model"})
		_, err := c.CreateMessage(ctx, oversizedParams())
		require.Error(t, err)
		o, ok := ClassifyOverflow(err)
		require.True(t, ok, "the anthropic style's refusal must be recognised: %v", err)
		assert.Equal(t, 200000, o.WindowTokens)
	})

	t.Run("gemini style", func(t *testing.T) {
		t.Setenv("GEMINI_API_KEY", "test")
		s := refusalServer(t, http.StatusBadRequest, `{"error":{"code":400,"message":"The input token count (1200011) exceeds the maximum number of tokens allowed (1048576).","status":"INVALID_ARGUMENT"}}`)
		c := newGeminiClient(LLMConfig{Provider: "gemini", BaseURL: s.srv.URL, Model: "the-model"})
		_, err := c.CreateMessage(ctx, oversizedParams())
		require.Error(t, err)
		_, ok := ClassifyOverflow(err)
		assert.True(t, ok, "the gemini style's refusal must be recognised as a size refusal: %v", err)
	})
}
