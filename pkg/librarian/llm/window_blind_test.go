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
		{"openai-or-ollama shaped (states nothing)", openAIShaped, RestingWindowTokens(), WindowSourceResting},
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

			// No route of one server's own is ever asked, whichever answered
			// (TestOrderedSwap_NoServersOwnRouteIsEverAsked).
			for _, p := range s.requested() {
				assert.NotContains(t, p, "/api/", "a vendor-private route must never be requested")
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
// resting window with an honest source - the start of a descent the correction
// makes, never a floor that could not be refused for size, never an error the caller
// has to interpret as a number.
func TestBlindRead_SilentBackendLandsOnTheFloorHonestly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBlindRead_SilentBackendLandsOnTheFloorHonestly")()
	s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "unrecognised-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, RestingWindowTokens(), tokens)
	assert.Equal(t, WindowSourceResting, source)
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
		assert.Equal(t, RestingWindowTokens(), tokens, "body %q", body)
		assert.Equal(t, WindowSourceResting, source)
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
// The style's own models path read by field name; then the published-name table
// where the name is a stable identifier; then the resting window, from which the
// correction in the librarian's Ask descends. No route of one server's own is asked
// at any step (2026-10-24): the ollama and LM Studio asks that used to follow the
// models path are gone, and TestRefusalLearning_* is what covers those backends.

// ollamaShaped answers the openai models path with no window (as ollama does) and
// serves its own /api/show - a route nothing asks any more.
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

// lmStudioOwnRoute answers the openai models path with no window and serves LM
// Studio's own /api/v0/models - a route nothing asks any more.
func lmStudioOwnRoute(loaded int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v0/models" {
			writeJSON(w, map[string]any{"data": []any{map[string]any{
				"id": "the-model", "object": "model", "state": "loaded",
				"max_context_length": 262144, "loaded_context_length": loaded,
			}}})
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
		{"LM Studio-shaped models list", lmStudioShaped, 65536, WindowSourceAPI},
		// The two shapes whose window sits on the server's OWN route. The route is not
		// asked; the window is learned from the refusal (TestRefusalLearning_*).
		{"ollama-shaped, window only on /api/show", ollamaShaped(131072), RestingWindowTokens(), WindowSourceResting},
		{"LM Studio-shaped, window only on /api/v0/models", lmStudioOwnRoute(65536), RestingWindowTokens(), WindowSourceResting},
		{"answers nothing at all", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
		}, RestingWindowTokens(), WindowSourceResting},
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

// TestOrderedSwap_NoServersOwnRouteIsEverAsked: whatever is behind the address, and
// whether or not it serves a route of its own, nothing under /api/ is requested by
// any style. A request built for one server and made of every other is the shape the
// blind design rejects, however it is ordered.
func TestOrderedSwap_NoServersOwnRouteIsEverAsked(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_NoServersOwnRouteIsEverAsked")()
	for name, h := range map[string]func(http.ResponseWriter, *http.Request){
		"ollama-shaped":   ollamaShaped(131072),
		"lmstudio-shaped": lmStudioOwnRoute(65536),
		"states a window": vLLMShaped,
		"states nothing":  openAIShaped,
		"answers nothing": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
	} {
		t.Run(name, func(t *testing.T) {
			for style, run := range map[string]func(base string) error{
				"openai": func(base string) error {
					_, _, err := newOpenAIClientForWindowTest(base+"/v1", "the-model").ContextWindow(context.Background())
					return err
				},
				"anthropic": func(base string) error {
					_, _, err := anthropicClientForTest(t, base, "the-model").ContextWindow(context.Background())
					return err
				},
				"gemini": func(base string) error {
					_, _, err := geminiClientForTest(t, base, "the-model").ContextWindow(context.Background())
					return err
				},
			} {
				s := newSwapServer(t, h)
				require.NoError(t, run(s.srv.URL), style)
				for _, p := range s.requested() {
					assert.NotContains(t, p, "/api/", "%s: %s asked a route of one server's own", name, style)
				}
			}
		})
	}
}

// The order is respected: a server that states a window on the models path is read
// there and nothing further is asked.
func TestOrderedSwap_AStatedWindowEndsTheDerivation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOrderedSwap_AStatedWindowEndsTheDerivation")()
	s := newSwapServer(t, vLLMShaped)
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 32768, tokens)
	assert.Equal(t, []string{"/v1/models/the-model"}, s.requested()[:1])
}

// The resting window is read off the published table: the widest figure it holds, so
// there is no second spelling of it, and it is not a number written for this purpose.
func TestRestingWindow_IsTheWidestDocumentedFigure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestingWindow_IsTheWidestDocumentedFigure")()
	widest := 0
	for _, e := range managedWindows {
		if e.tokens > widest {
			widest = e.tokens
		}
	}
	assert.Equal(t, widest, RestingWindowTokens())
	assert.Greater(t, RestingWindowTokens(), FloorManaged)
}
