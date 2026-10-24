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

// What each style's ContextWindow actually REQUESTS (2026-08-05).
//
// These exist because the structure had been described wrongly and the code could
// not contradict it: `9524047` §1 said step 1 "answers for gemini
// (inputTokenLimit), for anthropic implementations that serve max_input_tokens",
// and neither provider executed that code — geminiClient called cl.Models.Get,
// anthropicClient called c.client.Models.Get, and only openaiClient ever reached
// windowFields. See
// reports/2026-08-05-what-can-this-environment-verify-complete.md §3.4.
//
// So the first test below pins the REQUESTS, not the outcome. A future reader who
// wants to know what a style asks reads a recorded list of URLs rather than a
// prose claim, and a change that quietly moves a provider off the ladder fails
// here.
//
// FIDELITY NOTE, per that report's standard: these are httptest servers SHAPED like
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
			"/v1/models/the-model", // the models path, per-model resource
			"/v1/models",           // the models path, the list
		}, s.requested(), "nothing of one server's own is asked after the models path (2026-10-24)")
	})

	t.Run("anthropic", func(t *testing.T) {
		s := newSwapServer(t, silent)
		c := anthropicClientForTest(t, s.srv.URL, "the-model")
		_, _, _ = c.ContextWindow(context.Background())
		// The FIRST entry is the SDK's own typed Models.Get. The rest is the shared
		// ladder, which this style did not reach at all before 2026-08-05.
		assert.Equal(t, []string{
			"/v1/models/the-model", // the SDK's typed ModelInfo read
			"/v1/models/the-model", // ladder, per-model resource
			"/v1/models",           // ladder, the list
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
			"/v1beta/models/the-model", // ladder, per-model resource
			"/v1beta/models",           // ladder, the list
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

// TestContextWindow_CompatibleServerStatesNothingSoEveryStyleRests: a server that serves
// an Anthropic-style /v1/messages (or any other style) beside OpenAI-shaped models
// metadata and states its window only on a route of its own. Until 2026-10-24 that route
// was asked and the three styles agreed on the number it gave; it is not asked now, and
// they still agree - on the resting window, from which the first refusal descends
// (TestRefusalLearning_*). What is pinned is the AGREEMENT: the same server, model and
// configuration yield the same start whichever wire format is configured, which is the
// defect `anthropic` against ollama used to show (4,096 against 131,072).
func TestContextWindow_CompatibleServerStatesNothingSoEveryStyleRests(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_CompatibleServerStatesNothingSoEveryStyleRests")()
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
			s := newSwapServer(t, ollamaShaped(131072))
			tokens, source, err := tc.run(t, s.srv.URL)
			require.NoError(t, err)
			assert.Equal(t, RestingWindowTokens(), tokens,
				"every style must start from the same place on the same server")
			assert.Equal(t, WindowSourceResting, source)
			for _, p := range s.requested() {
				assert.NotContains(t, p, "/api/")
			}
		})
	}
}

// TestContextWindow_NothingAnsweringIsTheRestingWindow: with the typed answer empty AND
// the ladder silent, the clients report the resting window with no error. Before
// 2026-10-24 they reported the fallback and an error, and DeriveWindow left the floor in
// place - a budget no request is ever refused for, so the correction could not fire.
func TestContextWindow_NothingAnsweringIsTheRestingWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_NothingAnsweringIsTheRestingWindow")()
	silent := func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) }

	t.Run("anthropic", func(t *testing.T) {
		s := newSwapServer(t, silent)
		tokens, source, err := anthropicClientForTest(t, s.srv.URL, "the-model").ContextWindow(context.Background())
		require.NoError(t, err)
		assert.Equal(t, RestingWindowTokens(), tokens)
		assert.Equal(t, WindowSourceResting, source)
	})

	t.Run("gemini", func(t *testing.T) {
		s := newSwapServer(t, silent)
		tokens, source, err := geminiClientForTest(t, s.srv.URL, "the-model").ContextWindow(context.Background())
		require.NoError(t, err)
		assert.Equal(t, RestingWindowTokens(), tokens)
		assert.Equal(t, WindowSourceResting, source)
	})
}

// TestContextWindow_LadderNeverWidensOnNonsense: the shared ladder inherits the
// openai style's refusal to take a number that is not one, for every style now
// using it.
func TestContextWindow_LadderNeverWidensOnNonsense(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_LadderNeverWidensOnNonsense")()
	nonsense := func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"object": "list", "data": []any{
			map[string]any{"id": "the-model", "max_model_len": "not a number", "n_ctx": -5},
		}})
	}
	s := newSwapServer(t, nonsense)
	tokens, source, err := anthropicClientForTest(t, s.srv.URL, "the-model").ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, RestingWindowTokens(), tokens)
	assert.Equal(t, WindowSourceResting, source)
}

// TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead records a path that matters
// for exactly the deployment this change was made for.
//
// An operator pointing `provider: anthropic` at a compatible server has no
// Anthropic key, and anthropic-sdk-go fails Models.Get WITHOUT SENDING ANYTHING
// when none is configured. So the typed read is not merely empty there — it never
// happens — and before 2026-08-05 that meant the derivation had nothing at all and
// went to the floor. The ladder is the only read that occurs.
func TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_NoKeyMeansTheLadderIsTheOnlyRead")()
	t.Setenv("ANTHROPIC_API_KEY", "")
	s := newSwapServer(t, ollamaShaped(131072))
	c := newAnthropicClient(LLMConfig{Provider: "anthropic", BaseURL: s.srv.URL, Model: "the-model"}).(*anthropicClient)

	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, RestingWindowTokens(), tokens)
	assert.Equal(t, WindowSourceResting, source)
	assert.Equal(t, []string{"/v1/models/the-model", "/v1/models"}, s.requested(),
		"no typed read was issued at all — the SDK refused before sending")
}

// TestContextWindow_LiveOllamaAnthropicStyle is the one part of this change that
// can be OBSERVED rather than shaped: ollama really does serve an Anthropic-style
// /v1/messages with OpenAI-shaped models metadata, so it is the compatible server
// this change exists for, present and running.
//
// INERT unless SHOKA_LIVE_OLLAMA=1 is declared — it needs a backend, so it is not
// part of the gate. The ADDRESS and the MODEL are not part of that declaration:
// they come from the deployment's own config file, like every other live path in
// this tree, because a test that names its own model is a second declaration of a
// fact the config already states and two declarations drift. (This one had drifted
// to a compiled-in "gpt-oss:20b" with a SHOKA_LIVE_MODEL per-field override — the
// exact shape 34e5c42 removed everywhere it looked, in a file it did not look at.)
// Run:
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
		"wire format is configured — that equality is the defect this change fixes")
	assert.Equal(t, WindowSourceResting, as, "ollama's models metadata states no window and its own route is not asked")
}
