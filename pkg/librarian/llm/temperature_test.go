package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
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
	defer testspan.Open(t, testspan.Assert, "TestOpenAIRequestPinsTemperatureZero")()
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

// TestOpenAIRequestSendsConfiguredTemperature confirms P1: a non-zero configured
// Temperature actually reaches the wire (not silently pinned to 0 anymore).
func TestOpenAIRequestSendsConfiguredTemperature(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpenAIRequestSendsConfiguredTemperature")()
	t.Setenv("OPENAI_API_KEY", "test")
	cc := NewCapturingClient(LLMConfig{
		Provider:    ProviderOpenAI,
		BaseURL:     "http://127.0.0.1:1/v1", // unreachable on purpose
		Model:       "gpt-oss:20b",
		Temperature: 0.7,
	})
	_, _ = cc.CreateMessage(context.Background(), CreateMessageParams{
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}}},
	})
	if len(cc.Exchanges) == 0 {
		t.Fatal("no request was captured")
	}
	if body := string(cc.Exchanges[0].RequestBody); !strings.Contains(body, `"temperature":0.7`) {
		t.Errorf("openai request did not send the configured temperature=0.7; body=%s", body)
	}
}

// TestClientsThreadConfiguredTemperature confirms every provider's client carries
// the configured Temperature through to where its SDK request reads it, and that
// the zero value (the default) is preserved — the regression guard for the
// temperature=0 behavior every existing caller relies on.
func TestClientsThreadConfiguredTemperature(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClientsThreadConfiguredTemperature")()
	testspan.Repeatable(t, "TestClientsThreadConfiguredTemperature", func() {
		for _, temp := range []float64{0, 0.7} {
			cfg := LLMConfig{BaseURL: "http://127.0.0.1:1", Model: "m", Temperature: temp}

			oc, ok := newOpenAIClient(cfg).(*openaiClient)
			if !ok || oc.temperature != temp {
				t.Errorf("openai client temperature = %v (ok=%v), want %v", oc.temperature, ok, temp)
			}
			ac, ok := newAnthropicClient(cfg).(*anthropicClient)
			if !ok || ac.temperature != temp {
				t.Errorf("anthropic client temperature = %v (ok=%v), want %v", ac.temperature, ok, temp)
			}
			gc, ok := newGeminiClient(cfg).(*geminiClient)
			if !ok || gc.cfg.Temperature != temp {
				t.Errorf("gemini client temperature = %v (ok=%v), want %v", gc.cfg.Temperature, ok, temp)
			}
		}
	})
}

// A model can refuse `temperature` (claude-haiku-5-5: 400 "`temperature` is deprecated for this
// model"). The anthropic client reads that refusal once, sends the request again without the
// parameter, and omits it from then on; any other 400 is returned as it came, and a request
// that was accepted keeps sending the configured temperature.
func TestAnthropicClientDropsTemperatureWhenTheModelRefusesIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnthropicClientDropsTemperatureWhenTheModelRefusesIt")()
	t.Setenv("ANTHROPIC_API_KEY", "test")

	var withT, withoutT atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(string(b), `"temperature"`) {
			withT.Add(1)
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"` + "`temperature`" + ` is deprecated for this model."}}`))
			return
		}
		withoutT.Add(1)
		_, _ = w.Write([]byte(`{"id":"m","type":"message","role":"assistant","model":"x","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}`))
	}))
	defer srv.Close()

	c, err := NewClient(LLMConfig{Provider: ProviderAnthropic, BaseURL: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	ask := func() (Message, error) {
		return c.CreateMessage(context.Background(), CreateMessageParams{
			Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}}},
		})
	}
	m, err := ask()
	if err != nil || len(m.Content) == 0 || m.Content[0].Text != "ok" {
		t.Fatalf("the refused request must be sent again without temperature: %v %v", m, err)
	}
	if _, err := ask(); err != nil {
		t.Fatal(err)
	}
	if withT.Load() != 1 || withoutT.Load() != 2 {
		t.Errorf("temperature was sent %d times and omitted %d; want sent once (the refused one), omitted twice", withT.Load(), withoutT.Load())
	}
}

func TestAnthropicClientKeepsAnotherBadRequestAsItCame(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnthropicClientKeepsAnotherBadRequestAsItCame")()
	t.Setenv("ANTHROPIC_API_KEY", "test")
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"type":"error","error":{"type":"invalid_request_error","message":"max_tokens: too large"}}`))
	}))
	defer srv.Close()
	c, _ := NewClient(LLMConfig{Provider: ProviderAnthropic, BaseURL: srv.URL, Model: "m"})
	_, err := c.CreateMessage(context.Background(), CreateMessageParams{
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "hi"}}}},
	})
	if err == nil || calls.Load() != 1 {
		t.Fatalf("a 400 that does not name temperature is returned after one attempt: err=%v calls=%d", err, calls.Load())
	}
}
