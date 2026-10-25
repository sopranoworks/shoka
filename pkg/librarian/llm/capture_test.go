package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// secretSentinel stands in for a credential. It is set in the environment the SDK reads and
// must appear in nothing the capture holds.
const secretSentinel = "sk-capture-test-not-a-real-key"

// The capture holds what each provider's SDK put on the wire, for all three wires, and holds no
// credential. The system prompt, the tool definition and the user turn are in the recorded
// request body of each, which is what a comparison of "what was sent" reads.
func TestCapturingClient_RecordsTheRequestBodyOfEveryProviderAndNoCredential(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCapturingClient_RecordsTheRequestBodyOfEveryProviderAndNoCredential")()
	t.Setenv("ANTHROPIC_API_KEY", secretSentinel)
	t.Setenv("OPENAI_API_KEY", secretSentinel)
	t.Setenv("GEMINI_API_KEY", secretSentinel)
	t.Setenv("GOOGLE_API_KEY", "")

	reply := map[string]string{
		ProviderAnthropic: `{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`,
		ProviderOpenAI:    `{"id":"p","object":"chat.completion","model":"x","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`,
		ProviderGemini:    `{"candidates":[{"content":{"role":"model","parts":[{"text":"ok"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":1,"candidatesTokenCount":1,"totalTokenCount":2}}`,
	}
	for _, provider := range []string{ProviderAnthropic, ProviderOpenAI, ProviderGemini} {
		t.Run(provider, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprint(w, reply[provider])
			}))
			t.Cleanup(srv.Close)

			cc := NewCapturingClient(LLMConfig{Provider: provider, BaseURL: srv.URL, Model: "the-model"})
			out, err := cc.CreateMessage(context.Background(), CreateMessageParams{
				System:   "SYSTEM-SENTENCE",
				Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "USER-SENTENCE"}}}},
				Tools: []ToolDef{{Name: "TOOL-NAME", Description: "TOOL-DESCRIPTION",
					Properties: map[string]any{"q": map[string]any{"type": "string"}}, Required: []string{"q"}}},
			})
			require.NoError(t, err)
			require.NotEmpty(t, out.Content, "the reply was read as the provider's own")

			require.Len(t, cc.Exchanges, 1, "one request, one exchange")
			ex := cc.Exchanges[0]
			require.Equal(t, http.StatusOK, ex.StatusCode)
			body := string(ex.RequestBody)
			for _, want := range []string{"SYSTEM-SENTENCE", "USER-SENTENCE", "TOOL-NAME", "TOOL-DESCRIPTION"} {
				require.Containsf(t, body, want, "%s: the recorded request body must carry %s:\n%s", provider, want, body)
			}
			require.Contains(t, string(ex.ResponseBody), "ok")

			everything := ex.URL + string(ex.RequestBody) + string(ex.ResponseBody)
			for k, vs := range ex.RequestHeader {
				everything += k + strings.Join(vs, ",")
			}
			for k, vs := range ex.ResponseHeader {
				everything += k + strings.Join(vs, ",")
			}
			require.NotContains(t, everything, secretSentinel, "%s: the credential reached the capture", provider)
		})
	}
}

// A Gemini response that ended for a reason other than finishing and carries neither text nor a
// tool call is an error naming the endpoint's reason, not an empty message: the librarian's
// reduction (since removed) read the empty message as "(no relevant content)" about a document the model never
// judged. A reply that finished is the model's, empty or not.
func TestGemini_AResponseThatEndedMalformedAndSaidNothingIsAnError(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGemini_AResponseThatEndedMalformedAndSaidNothingIsAnError")()
	t.Setenv("GEMINI_API_KEY", secretSentinel)
	t.Setenv("GOOGLE_API_KEY", "")

	serve := func(body string) *httptest.Server {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, body)
		}))
		t.Cleanup(srv.Close)
		return srv
	}
	ask := func(srv *httptest.Server) (Message, error) {
		c, err := NewClient(LLMConfig{Provider: ProviderGemini, BaseURL: srv.URL, Model: "the-model"})
		require.NoError(t, err)
		return c.CreateMessage(context.Background(), CreateMessageParams{
			Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "q"}}}}})
	}

	_, err := ask(serve(`{"candidates":[{"content":{"role":"model","parts":[{"text":""}]},` +
		`"finishReason":"MALFORMED_FUNCTION_CALL","finishMessage":"Malformed function call: call:system:search{}"}]}`))
	require.Error(t, err)
	require.Contains(t, err.Error(), "MALFORMED_FUNCTION_CALL")

	_, err = ask(serve(`{"candidates":[{"finishReason":"SAFETY"}]}`))
	require.Error(t, err, "a refusal with no content is not an empty message")

	m, err := ask(serve(`{"candidates":[{"content":{"role":"model","parts":[{"text":"said"}]},"finishReason":"STOP"}]}`))
	require.NoError(t, err)
	require.Equal(t, "said", m.Content[0].Text)

	m, err = ask(serve(`{"candidates":[{"content":{"role":"model","parts":[{"text":""}]},"finishReason":"STOP"}]}`))
	require.NoError(t, err, "a reply that finished is the model's, empty or not")
	require.Empty(t, m.Content)

	_, err = ask(serve(`{"candidates":[{"content":{"role":"model","parts":[{"functionCall":{"name":"search","args":{"query":"q"}}}]},"finishReason":"MALFORMED_FUNCTION_CALL"}]}`))
	require.NoError(t, err, "a reply that carries a call is returned as it always was")
}
