package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The requirement: an operator swaps what is listening on a port and does NOT tell
// Shoka. The window must still be right.
//
// So these tests never vary the configuration between backends. One base URL, one
// model name, one client construction — only the server behind the address
// changes, exactly as it would when someone stops ollama and starts vLLM on the
// same port. Anything that needed to know which was present would fail here.

// swapServer records every path requested, so a test can assert that no
// vendor-private endpoint is ever touched.
type swapServer struct {
	mu    sync.Mutex
	paths []string
	srv   *httptest.Server
}

func newSwapServer(t *testing.T, h func(w http.ResponseWriter, r *http.Request)) *swapServer {
	t.Helper()
	s := &swapServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.paths = append(s.paths, r.URL.Path)
		s.mu.Unlock()
		h(w, r)
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *swapServer) requested() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.paths...)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// The openai-style shapes, verbatim in the fields that matter.
func openAIShaped(w http.ResponseWriter, _ *http.Request) {
	// OpenAI's own service and ollama both return exactly this and no window.
	writeJSON(w, map[string]any{"object": "list", "data": []any{
		map[string]any{"id": "the-model", "object": "model", "created": 1, "owned_by": "library"},
	}})
}

func vLLMShaped(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"object": "list", "data": []any{
		map[string]any{"id": "the-model", "object": "model", "max_model_len": 32768},
	}})
}

func lmStudioShaped(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, map[string]any{"object": "list", "data": []any{
		map[string]any{
			"id": "the-model", "object": "model",
			"max_context_length":    131072,
			"loaded_context_length": 65536, // what is ACTUALLY being served
		},
	}})
}

// TestBlindSwap_OpenAIStyle is the acceptance criterion for this style: three
// different servers behind one address, configuration untouched.
func TestBlindSwap_OpenAIStyle(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindSwap_OpenAIStyle")()
	for _, tc := range []struct {
		name    string
		handler func(http.ResponseWriter, *http.Request)
		tokens  int
		source  string
	}{
		{"openai-or-ollama shaped (states nothing)", openAIShaped, FloorLocal, WindowSourceFallback},
		{"vLLM shaped", vLLMShaped, 32768, WindowSourceAPI},
		{"LM Studio shaped", lmStudioShaped, 65536, WindowSourceAPI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSwapServer(t, tc.handler)
			// IDENTICAL configuration in every case.
			c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")

			tokens, source, err := c.ContextWindow(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tc.tokens, tokens)
			assert.Equal(t, tc.source, source)

			// /api/ps stays deleted — it reports only RESIDENT models, so it fails
			// permanently for a cloud model and needs a re-derivation hook to
			// compensate. /api/show is a legitimate step-2 ask (see TestOrderedSwap),
			// but it must not be reached when the style's own endpoint answered.
			for _, p := range s.requested() {
				assert.NotEqual(t, "/api/ps", p, "/api/ps must never be requested")
			}
			if tc.source == WindowSourceAPI {
				assert.NotContains(t, s.requested(), "/api/show",
					"step 2 must not be asked when step 1 answered")
			}
		})
	}
}

// A server that answers the documented path with a window states it for the model
// asked for, not for some other entry in a list.
func TestBlindRead_DoesNotTakeAnotherModelsWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_DoesNotTakeAnotherModelsWindow")()
	s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"object": "list", "data": []any{
			map[string]any{"id": "some-other-model", "object": "model", "max_model_len": 999999},
			map[string]any{"id": "the-model", "object": "model", "max_model_len": 8000},
		}})
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 8000, tokens)
	assert.Equal(t, WindowSourceAPI, source)
}

// A per-model resource is the more specific statement and is preferred.
func TestBlindRead_PrefersThePerModelResource(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_PrefersThePerModelResource")()
	s := newSwapServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/models/the-model" {
			writeJSON(w, map[string]any{"id": "the-model", "max_model_len": 4321})
			return
		}
		vLLMShaped(w, r)
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 4321, tokens)
}

// A backend that is simply down, or that 404s the documented path, yields the
// floor with an honest source — never a guess, never an error the caller has to
// interpret as a number.
func TestBlindRead_SilentBackendLandsOnTheFloorHonestly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_SilentBackendLandsOnTheFloorHonestly")()
	s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "unrecognised-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, FloorLocal, tokens)
	assert.Equal(t, WindowSourceFallback, source, "the operator override is the documented remedy")
}

// Garbage must not become a window.
func TestBlindRead_NeverWidensOnNonsense(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_NeverWidensOnNonsense")()
	for _, body := range []string{
		`not json at all`,
		`{"data":[{"id":"the-model","max_model_len":"not a number"}]}`,
		`{"data":[{"id":"the-model","max_model_len":-5}]}`,
		`{"data":[{"id":"the-model","max_model_len":0}]}`,
	} {
		s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		})
		c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
		tokens, source, err := c.ContextWindow(context.Background())
		require.NoError(t, err)
		assert.Equal(t, FloorLocal, tokens, "body %q", body)
		assert.Equal(t, WindowSourceFallback, source)
	}
}

// The published-name table is the LAST resort and must never override a number the
// backend stated. A managed name behind a server that states 12345 gets 12345.
func TestBlindRead_BackendStatementOutranksTheNameTable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_BackendStatementOutranksTheNameTable")()
	s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"data": []any{
			map[string]any{"id": "gpt-4o", "max_model_len": 12345},
		}})
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "gpt-4o")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 12345, tokens, "anything can answer to a name; a response is stronger evidence")
	assert.Equal(t, WindowSourceAPI, source)
}

// …and when the backend states nothing, the table still supplies what faab784
// established for a managed name, reported as "table" so it is diagnosable.
func TestBlindRead_NameTableStillServesASilentManagedBackend(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_NameTableStillServesASilentManagedBackend")()
	s := newSwapServer(t, openAIShaped)
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "gpt-4o-2024-11-20")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 128000, tokens)
	assert.Equal(t, WindowSourceTable, source)
}

// The gemini style's documented field, read blind through the same walker: a
// compatible implementation serving inputTokenLimit is read, one that does not is
// not guessed at.
func TestBlindRead_GeminiStyleField(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_GeminiStyleField")()
	s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"models": []any{
			map[string]any{"name": "the-model", "inputTokenLimit": 1048576, "outputTokenLimit": 8192},
		}})
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1048576, tokens, "the field is read wherever it appears, whoever wrote it")
	assert.Equal(t, WindowSourceAPI, source)
}

// The anthropic style's field, likewise.
func TestBlindRead_AnthropicStyleField(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_AnthropicStyleField")()
	s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]any{"data": []any{
			map[string]any{"id": "the-model", "type": "model", "max_input_tokens": 200000},
		}})
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 200000, tokens)
}

func newOpenAIClientForWindowTest(baseURL, model string) *openaiClient {
	return newOpenAIClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: baseURL, Model: model}).(*openaiClient)
}

// --- the ORDERED derivation ---------------------------------------------------
//
// Vendor endpoint first; only when it states nothing are the compatible
// implementations asked, each its own documented way. Reaching step 2 is an
// observation — the style's own endpoint answered nothing, so this is not the
// vendor's service — never an inference from the address.

// ollamaShaped answers the openai models path with no window (as ollama does) and
// serves its own /api/show.
func ollamaShaped(contextLength int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			writeJSON(w, map[string]any{"model_info": map[string]any{
				"gptoss.context_length":                       contextLength,
				"gptoss.rope.scaling.original_context_length": 4096, // NOT the window
			}})
			return
		}
		openAIShaped(w, r)
	}
}

// propsShaped is a server whose models endpoint states nothing and which documents its served
// context on /props (default_generation_settings.n_ctx), naming the model it serves. Nothing here
// is a recording of one deployment: the shape is the documented one, the model is "the-model".
func propsShaped(nCtx int, alias string) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/props" {
			writeJSON(w, map[string]any{
				"model_alias":                 alias,
				"total_slots":                 4,
				"default_generation_settings": map[string]any{"n_ctx": nCtx, "params": map[string]any{"n_predict": -1}},
			})
			return
		}
		openAIShaped(w, r)
	}
}

// TestOrderedSwap covers every backend shape behind ONE address with the
// configuration untouched.
func TestOrderedSwap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap")()
	for _, tc := range []struct {
		name    string
		handler func(http.ResponseWriter, *http.Request)
		tokens  int
		source  string
	}{
		{"vendor-shaped, states a window", vLLMShaped, 32768, WindowSourceAPI},
		{"LM Studio-shaped", lmStudioShaped, 65536, WindowSourceAPI},
		{"ollama-shaped, answers only /api/show", ollamaShaped(131072), 131072, WindowSourceAPI},
		{"states its served context on /props", propsShaped(32768, "the-model"), 32768, WindowSourceAPI},
		{"answers nothing at all", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}, FloorLocal, WindowSourceFallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSwapServer(t, tc.handler)
			c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
			tokens, source, err := c.ContextWindow(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tc.tokens, tokens)
			assert.Equal(t, tc.source, source)
		})
	}
}

// TestOrderedSwap_ShowIsUsedAsReported is the behaviour faab784 got wrong: the
// reported length is the window, not an upper bound to be clamped to the floor.
// A hosted or cloud-served model is not shipped with a narrowed window, and the one
// case where this overstates — a local num_ctx — is what the overflow error
// corrects, downward.
func TestOrderedSwap_ShowIsUsedAsReported(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_ShowIsUsedAsReported")()
	s := newSwapServer(t, ollamaShaped(131072))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 131072, tokens, "as reported")
	assert.NotEqual(t, FloorLocal, tokens, "the clamp is gone")
	assert.Equal(t, WindowSourceAPI, source)
}

// A model the runtime has not loaded still derives: /api/show answers regardless of
// residency, which is the case /api/ps could never serve and which left a cloud
// model permanently at the floor.
func TestOrderedSwap_NonResidentOrCloudModelStillDerives(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_NonResidentOrCloudModelStillDerives")()
	s := newSwapServer(t, ollamaShaped(131072))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "a-cloud-model-never-resident")
	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 131072, tokens)
	for _, p := range s.requested() {
		assert.NotEqual(t, "/api/ps", p, "/api/ps stays deleted")
	}
}

// The order is respected: a server that answers at step 1 is never asked step 2's
// endpoints.
func TestOrderedSwap_StepTwoIsNotAskedWhenStepOneAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_StepTwoIsNotAskedWhenStepOneAnswers")()
	s := newSwapServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			t.Error("/api/show must not be asked when the models endpoint answered")
		}
		vLLMShaped(w, r)
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 32768, tokens)
	assert.NotContains(t, s.requested(), "/api/show")
}

// A sibling key ending in "context_length" is not the window.
func TestOrderedSwap_IgnoresTheRopeOriginalLength(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_IgnoresTheRopeOriginalLength")()
	s := newSwapServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			writeJSON(w, map[string]any{"model_info": map[string]any{
				"gptoss.rope.scaling.original_context_length": 4096,
				"gptoss.context_length":                       131072,
			}})
			return
		}
		openAIShaped(w, r)
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 131072, tokens, "the architecture's own context_length, not the pre-scaling one")
}

// The props ask is a step of the ladder, in its place: a server whose models endpoint states
// the window is never asked it, and neither is one that answered /api/show.
func TestOrderedSwap_PropsIsNotAskedWhenAnEarlierStepAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_PropsIsNotAskedWhenAnEarlierStepAnswers")()
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"models endpoint": vLLMShaped,
		"/api/show":       ollamaShaped(131072),
	} {
		t.Run(name, func(t *testing.T) {
			s := newSwapServer(t, h)
			c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
			_, _, err := c.ContextWindow(context.Background())
			require.NoError(t, err)
			assert.NotContains(t, s.requested(), "/props")
		})
	}
}

// A /props that names another model (a proxy routing the path to another instance) is not this
// model's window: the ladder lands on the floor, honestly.
func TestOrderedSwap_PropsOfAnotherModelIsNotRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_PropsOfAnotherModelIsNotRead")()
	s := newSwapServer(t, propsShaped(32768, "some-other-model"))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, FloorLocal, tokens)
	assert.Equal(t, WindowSourceFallback, source)
}

// The props ask belongs to the chat window; the embedding read shares the rest of the ladder
// and must not ask it (see TestInputCapacity_TheMetadataReadDoesNotAskForSomeoneElsesContext).
func TestOrderedSwap_PropsIsAskedByAllThreeChatStyles(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_PropsIsAskedByAllThreeChatStyles")()
	for _, tc := range []struct {
		style string
		run   func(t *testing.T, base string) (int, string, error)
	}{
		{"openai", func(t *testing.T, base string) (int, string, error) {
			return newOpenAIClientForWindowTest(base+"/v1", "the-model").ContextWindow(context.Background())
		}},
		{"anthropic", func(t *testing.T, base string) (int, string, error) {
			return anthropicClientForTest(t, base, "the-model").ContextWindow(context.Background())
		}},
		{"gemini", func(t *testing.T, base string) (int, string, error) {
			return geminiClientForTest(t, base, "the-model").ContextWindow(context.Background())
		}},
	} {
		t.Run(tc.style, func(t *testing.T) {
			s := newSwapServer(t, propsShaped(32768, "the-model"))
			tokens, source, err := tc.run(t, s.srv.URL)
			require.NoError(t, err)
			assert.Equal(t, 32768, tokens)
			assert.Equal(t, WindowSourceAPI, source)
		})
	}
}
