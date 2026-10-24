package llm

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// What each style's ContextWindow actually REQUESTS.
//
// These exist because a prose description of the structure can be wrong without the
// code contradicting it: whether a provider reads through its SDK's typed call
// (geminiClient's cl.Models.Get, anthropicClient's c.client.Models.Get) or reaches
// windowFields shows only in what it requests.
//
// So the first test below pins the REQUESTS, not the outcome. A future reader who
// wants to know what a style asks reads a recorded list of URLs rather than a
// prose claim, and a change that quietly moves a provider off the ladder fails
// here.
//
// FIDELITY NOTE: these are httptest servers SHAPED like
// the backends named. Nothing here is an observation of Anthropic's, Google's,
// LM Studio's or vLLM's real behaviour. What the shapes encode is (a) the URL each
// SDK constructs, which is a property of the SDK and is genuinely exercised here,
// and (b) field names taken from documentation and SDK type definitions, which are
// not.

// recordingAnthropic and friends: one address, one recorded path list, per style.
//
// The placeholder key matters and is not boilerplate: anthropic-sdk-go fails
// Models.Get BEFORE sending anything when no key is configured, so without it the
// typed read is not exercised at all — see
// TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead.
func anthropicClientForTest(t *testing.T, base, model string) *anthropicClient {
	t.Helper()
	t.Setenv("ANTHROPIC_API_KEY", "test-placeholder")
	return newAnthropicClient(LLMConfig{Provider: "anthropic", BaseURL: base, Model: model}).(*anthropicClient)
}

func geminiClientForTest(t *testing.T, base, model string) *geminiClient {
	t.Helper()
	// The genai constructor requires auth or a custom base URL; the base URL is
	// what these tests supply, and a placeholder key keeps construction off the
	// vendor path entirely.
	t.Setenv("GEMINI_API_KEY", "test-placeholder")
	return newGeminiClient(LLMConfig{Provider: "gemini", BaseURL: base, Model: model}).(*geminiClient)
}

// TestContextWindow_WhatEachStyleRequests records the URLs, per style, against a
// backend that states nothing anywhere — so every rung of the ladder is reached and
// therefore recorded.
func TestContextWindow_WhatEachStyleRequests(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_WhatEachStyleRequests")()
	silent := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }

	t.Run("openai", func(t *testing.T) {
		s := newSwapServer(t, silent)
		c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
		_, _, _ = c.ContextWindow(context.Background())
		assert.Equal(t, []string{
			"/v1/models/the-model", // step 1, per-model resource
			"/v1/models",           // step 1, the list
			"/api/show",            // step 2, ollama's probe
			"/api/v0/models",       // step 2, LM Studio's probe
			"/props",
		}, s.requested())
	})

	t.Run("anthropic", func(t *testing.T) {
		s := newSwapServer(t, silent)
		c := anthropicClientForTest(t, s.srv.URL, "the-model")
		_, _, _ = c.ContextWindow(context.Background())
		// The FIRST entry is the SDK's own typed Models.Get. The rest is the shared
		// ladder.
		assert.Equal(t, []string{
			"/v1/models/the-model", // the SDK's typed ModelInfo read
			"/v1/models/the-model", // ladder step 1, per-model resource
			"/v1/models",           // ladder step 1, the list
			"/api/show",            // ladder step 2, ollama
			"/api/v0/models",       // ladder step 2, LM Studio
			"/props",               // ladder step 2, llama.cpp
		}, s.requested())
	})

	t.Run("gemini", func(t *testing.T) {
		s := newSwapServer(t, silent)
		c := geminiClientForTest(t, s.srv.URL, "the-model")
		_, _, _ = c.ContextWindow(context.Background())
		got := s.requested()
		require.NotEmpty(t, got)
		assert.Equal(t, "/v1beta/models/the-model", got[0], "the SDK's typed Models.Get")
		assert.Equal(t, []string{
			"/v1beta/models/the-model", // ladder step 1, per-model resource
			"/v1beta/models",           // ladder step 1, the list
			"/api/show",                // ladder step 2, ollama
			"/api/v0/models",           // ladder step 2, LM Studio
			"/props",                   // ladder step 2, llama.cpp
		}, got[1:])
	})
}

// TestContextWindow_TypedAnswerWins: the style's own typed field is the most
// specific statement available, so when it answers, nothing further is asked. In
// particular /api/show must not be touched.
func TestContextWindow_TypedAnswerWins(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_TypedAnswerWins")()
	t.Run("anthropic max_input_tokens", func(t *testing.T) {
		s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{
				"id": "the-model", "type": "model", "display_name": "The Model",
				"max_input_tokens": 200000,
			})
		})
		c := anthropicClientForTest(t, s.srv.URL, "the-model")
		tokens, source, err := c.ContextWindow(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 200000, tokens)
		assert.Equal(t, WindowSourceAPI, source)
		assert.Equal(t, []string{"/v1/models/the-model"}, s.requested(),
			"a typed answer ends the derivation; the ladder must not run")
	})

	t.Run("gemini inputTokenLimit", func(t *testing.T) {
		s := newSwapServer(t, func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, map[string]any{"name": "models/the-model", "inputTokenLimit": 1048576})
		})
		c := geminiClientForTest(t, s.srv.URL, "the-model")
		tokens, source, err := c.ContextWindow(context.Background())
		require.NoError(t, err)
		assert.Equal(t, 1048576, tokens)
		assert.Equal(t, WindowSourceAPI, source)
		assert.Equal(t, []string{"/v1beta/models/the-model"}, s.requested())
	})
}

// TestContextWindow_CompatibleServerReachesTheLadder covers a compatible server
// whose typed read states nothing.
//
// ollama serves an Anthropic-style /v1/messages while its models metadata is
// OpenAI-shaped — no max_input_tokens anywhere — and states its window only on
// /api/show. A style that stopped at its typed read would end
// at the 4,096 floor there while `provider: openai` against the SAME server derived
// 131,072. Both styles must reach the same number, because it is the same
// server, the same model and the same served window.
func TestContextWindow_CompatibleServerReachesTheLadder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_CompatibleServerReachesTheLadder")()
	// The Anthropic/Gemini styles take a bare host, so the shaped handler has to
	// answer their versioned models paths as well as ollama's own /api/show.
	shaped := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			writeJSON(w, map[string]any{"model_info": map[string]any{
				"gptoss.context_length":                       131072,
				"gptoss.rope.scaling.original_context_length": 4096,
			}})
			return
		}
		// Whatever models path is asked, answer as ollama does: no window field.
		openAIShaped(w, r)
	}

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
			s := newSwapServer(t, shaped)
			tokens, source, err := tc.run(t, s.srv.URL)
			require.NoError(t, err)
			assert.Equal(t, 131072, tokens,
				"every style must derive the same window from the same server")
			assert.Equal(t, WindowSourceAPI, source)
		})
	}
}

// TestContextWindow_DegradesWhenNothingAnswers pins that with the typed answer
// empty AND the ladder silent, both clients must report the fallback and an error
// rather than inventing a number. DeriveWindow then leaves the floor in place.
func TestContextWindow_DegradesWhenNothingAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_DegradesWhenNothingAnswers")()
	silent := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }

	t.Run("anthropic", func(t *testing.T) {
		s := newSwapServer(t, silent)
		tokens, source, err := anthropicClientForTest(t, s.srv.URL, "the-model").ContextWindow(context.Background())
		assert.Equal(t, 0, tokens)
		assert.Equal(t, WindowSourceFallback, source)
		assert.Error(t, err, "a silent backend must be reported, never guessed at")
	})

	t.Run("gemini", func(t *testing.T) {
		s := newSwapServer(t, silent)
		tokens, source, err := geminiClientForTest(t, s.srv.URL, "the-model").ContextWindow(context.Background())
		assert.Equal(t, 0, tokens)
		assert.Equal(t, WindowSourceFallback, source)
		assert.Error(t, err)
	})
}

// TestContextWindow_LadderNeverWidensOnNonsense: the shared ladder inherits the
// openai style's refusal to take a number that is not one, for every style now
// using it.
func TestContextWindow_LadderNeverWidensOnNonsense(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_LadderNeverWidensOnNonsense")()
	nonsense := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/show" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		writeJSON(w, map[string]any{"object": "list", "data": []any{
			map[string]any{"id": "the-model", "max_model_len": "not a number", "n_ctx": -5},
		}})
	}
	s := newSwapServer(t, nonsense)
	tokens, source, err := anthropicClientForTest(t, s.srv.URL, "the-model").ContextWindow(context.Background())
	assert.Equal(t, 0, tokens)
	assert.Equal(t, WindowSourceFallback, source)
	assert.Error(t, err)
}

// TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead records a path that matters
// for a deployment on a compatible server.
//
// An operator pointing `provider: anthropic` at a compatible server has no
// Anthropic key, and anthropic-sdk-go fails Models.Get WITHOUT SENDING ANYTHING
// when none is configured. So the typed read is not merely empty there — it never
// happens — and without the ladder that meant the derivation had nothing at all and
// went to the floor. The ladder is the only read that occurs.
func TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead")()
	t.Setenv("ANTHROPIC_API_KEY", "")
	s := newSwapServer(t, ollamaShaped(131072))
	c := newAnthropicClient(LLMConfig{Provider: "anthropic", BaseURL: s.srv.URL, Model: "the-model"}).(*anthropicClient)

	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 131072, tokens)
	assert.Equal(t, WindowSourceAPI, source)
	assert.Equal(t, []string{"/v1/models/the-model", "/v1/models", "/api/show"}, s.requested(),
		"no typed read was issued at all — the SDK refused before sending")
}

// INERT unless SHOKA_LIVE_OLLAMA=1 is declared — it needs a backend, so it is not
// part of the gate. The ADDRESS and the MODEL are not part of that declaration:
// they come from the deployment's own config file, like every other live path in
// this tree, because a test that names its own model is a second declaration of a
// fact the config already states and two declarations drift.
//
//	SHOKA_CONFIG=/path/to/config.yaml SHOKA_LIVE_OLLAMA=1 \
//	  go test ./pkg/librarian/llm/ -run TestContextWindow_LiveOllamaAnthropicStyle -v -count=1
func TestContextWindow_LiveOllamaAnthropicStyle(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_LiveOllamaAnthropicStyle")()
	declared := os.Getenv("SHOKA_LIVE_OLLAMA")
	if declared == "" {
		t.Skip("SHOKA_LIVE_OLLAMA unset — needs a running ollama, not part of the gate")
	}
	if declared != "1" {
		t.Fatalf("SHOKA_LIVE_OLLAMA is the opt-in switch and takes 1, not an address (%q). The endpoint "+
			"and model come from the config file %s names.", declared, livecfg.PathEnv)
	}
	backend, cerr := livecfg.Resolve()
	if cerr != nil {
		t.Fatalf("SHOKA_LIVE_OLLAMA=1 was declared but no backend is configured: %v", cerr)
	}
	base, model := livecfg.Origin(backend.BaseURL), backend.Model
	if base == "" {
		t.Fatalf("%s names no usable base_url (%q)", backend.Source, backend.BaseURL)
	}
	t.Logf("configured backend: endpoint=%s model=%s (from %s)", base, model, backend.Source)
	t.Setenv("ANTHROPIC_API_KEY", "ollama")

	an := newAnthropicClient(LLMConfig{Provider: "anthropic", BaseURL: base, Model: model})
	at, as, aerr := an.(ContextWindower).ContextWindow(context.Background())
	t.Logf("anthropic style: tokens=%d source=%s err=%v", at, as, aerr)

	t.Setenv("OPENAI_API_KEY", "ollama")
	oa := newOpenAIClient(LLMConfig{Provider: "openai", BaseURL: base + "/v1", Model: model})
	ot, os_, oerr := oa.(ContextWindower).ContextWindow(context.Background())
	t.Logf("openai style   : tokens=%d source=%s err=%v", ot, os_, oerr)

	require.NoError(t, aerr)
	assert.Equal(t, ot, at, "the same server and model must yield the same window whichever "+
		"wire format is configured")
	assert.Equal(t, WindowSourceAPI, as)
}
