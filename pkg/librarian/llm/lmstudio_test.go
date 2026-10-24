package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// LM Studio (2026-08-05). Both halves of this were measured against LM Studio
// 0.4.19+2 before any of it was written — see
// reports/2026-08-05-verify-lmstudio-vllm-complete.md §1.3, §1.4 and §1.5. The
// shapes below are transcriptions of what that server actually sent, not
// reconstructions from documentation.

// lmStudioShapedFull answers the way the real server does: its OpenAI-compatible
// models endpoint states NOTHING (three fields, loaded or not), while its own
// /api/v0/models carries the window.
//
// loadedContext <= 0 renders the entry as LM Studio renders a model that is not
// loaded: the ceiling only, no loaded_context_length.
func lmStudioShapedFull(loadedContext int) func(http.ResponseWriter, *http.Request) {
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v0/models":
			entry := map[string]any{
				"id": "the-model", "object": "model", "type": "vlm",
				"publisher": "qwen", "arch": "qwen35", "compatibility_type": "gguf",
				"quantization": "Q4_K_M", "state": "not-loaded",
				"max_context_length": 262144,
			}
			if loadedContext > 0 {
				entry["state"] = "loaded"
				entry["loaded_context_length"] = loadedContext
			}
			writeJSON(w, map[string]any{"data": []any{
				// A second model, to prove the walk selects by identity rather than
				// taking the first window it sees.
				map[string]any{"id": "some-other-model", "object": "model",
					"max_context_length": 999999, "loaded_context_length": 888888},
				entry,
			}, "object": "list"})
		case "/v1/models", "/v1/models/the-model":
			// Verbatim shape: three fields, nothing else, whatever is loaded.
			writeJSON(w, map[string]any{"data": []any{
				map[string]any{"id": "the-model", "object": "model",
					"owned_by": "organization_owner"},
			}, "object": "list"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// TestLMStudio_WindowComesFromItsOwnRoute is the defect this change fixes: before
// it, LM Studio landed on the floor because the only endpoint Shoka asked states
// nothing.
func TestLMStudio_WindowComesFromItsOwnRoute(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudio_WindowComesFromItsOwnRoute")()
	s := newSwapServer(t, lmStudioShapedFull(4096))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")

	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 4096, tokens, "the LOADED context, not the 262144 ceiling")
	assert.Equal(t, WindowSourceAPI, source)

	// The order is the point: the style's own endpoint is asked first and states
	// nothing, then the compatible probes in turn. /api/v0/models is never asked
	// before /v1/models.
	assert.Equal(t, []string{
		"/v1/models/the-model", // step 1, per-model resource
		"/v1/models",           // step 1, the list — states nothing
		"/api/show",            // step 2, ollama's probe — 404s here
		"/api/v0/models",       // step 2, LM Studio's probe — answers
	}, s.requested())
}

// TestLMStudio_LoadedBeatsTheCeiling pins the ordering §1.4 measured. A reload at a
// different context must move the derived window, and the model's ceiling must never
// be taken while a loaded value exists — it overstated by 64x on the real server.
func TestLMStudio_LoadedBeatsTheCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudio_LoadedBeatsTheCeiling")()
	for _, loaded := range []int{4096, 16384} {
		s := newSwapServer(t, lmStudioShapedFull(loaded))
		c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
		tokens, _, err := c.ContextWindow(context.Background())
		require.NoError(t, err)
		assert.Equal(t, loaded, tokens, "the derived window must track the loaded context")
	}
}

// TestLMStudio_NotLoadedFallsBackToTheCeiling: with no model loaded LM Studio states
// only max_context_length, and that is then the best available statement — the same
// position ollama's /api/show occupies, where the reported length is used as
// reported rather than clamped.
func TestLMStudio_NotLoadedFallsBackToTheCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudio_NotLoadedFallsBackToTheCeiling")()
	s := newSwapServer(t, lmStudioShapedFull(0))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 262144, tokens)
	assert.Equal(t, WindowSourceAPI, source)
}

// TestLMStudio_ProbeCostsOneRequestOnAnythingElse: a server that is neither ollama
// nor LM Studio pays one 404 per probe and falls through to the floor — the same
// cost /api/show already had against a non-ollama server.
func TestLMStudio_ProbeCostsOneRequestOnAnythingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudio_ProbeCostsOneRequestOnAnythingElse")()
	s := newSwapServer(t, openAIShaped) // answers the models path, 404s everything else
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")

	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, FloorLocal, tokens)
	assert.Equal(t, WindowSourceFallback, source)
	assert.Equal(t, []string{
		"/v1/models/the-model", "/v1/models", "/api/show", "/api/v0/models", "/props",
	}, s.requested(), "exactly one request per probe, no retries")
}

// TestLMStudio_OllamaStillAnswersFirst: adding a probe must not change what an
// ollama deployment does. /api/show answers, so LM Studio's route is never asked.
func TestLMStudio_OllamaStillAnswersFirst(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudio_OllamaStillAnswersFirst")()
	s := newSwapServer(t, ollamaShaped(131072))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "the-model")

	tokens, _, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 131072, tokens)
	for _, p := range s.requested() {
		assert.NotEqual(t, "/api/v0/models", p,
			"a probe that answered must stop the ladder; nothing after it may be asked")
	}
}

// --- the oracle -------------------------------------------------------------

// errAs turns a response body into the error the client seam would carry, which is
// what ClassifyOverflow is given.
func errAs(body string) error { return errors.New(body) }

// lmStudioRefusal is the body LM Studio returned, verbatim, to a ~10,000-token
// prompt against a 4,096 window (report §1.5). It arrived as HTTP 400 in 0.2s,
// without the prompt being evaluated.
const lmStudioRefusal = `{"error":"The number of tokens to keep from the initial ` +
	`prompt is greater than the context length (n_keep: 9014>= n_ctx: 4096). Try to ` +
	`load the model with a larger context length, or provide a shorter input."}`

func TestClassifyOverflow_LMStudioRefusal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflow_LMStudioRefusal")()
	o, ok := ClassifyOverflow(errAs(lmStudioRefusal))
	require.True(t, ok, "LM Studio's refusal was invisible to the oracle before this change")
	assert.Equal(t, Yes, o.Truncated)
	assert.Equal(t, 4096, o.WindowTokens, "n_ctx, bare prose — the quoted regex cannot reach it")
	assert.Equal(t, 9014, o.PromptTokens, "n_keep, the backend's own count for this request")
}

// TestClassifyOverflow_LMStudioWordingWithoutNumbers: the wording without a parseable
// number records the CONDITION and no number. Narrowing on the fact is allowed;
// inventing a size never is.
func TestClassifyOverflow_LMStudioWordingWithoutNumbers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflow_LMStudioWordingWithoutNumbers")()
	o, ok := ClassifyOverflow(errAs(
		`{"error":"The prompt is greater than the context length. Load a larger context."}`))
	require.True(t, ok)
	assert.Equal(t, Yes, o.Truncated)
	assert.Zero(t, o.WindowTokens, "no number stated, so none installed")
	assert.Zero(t, o.PromptTokens)
}

// TestClassifyOverflow_NewMarkerDoesNotOverreach: the marker states the overflow
// condition, so it must not fire on an error that merely mentions context length —
// including LM Studio's own advice sentence, which is why the phrase is the whole
// comparison and not just "context length".
func TestClassifyOverflow_NewMarkerDoesNotOverreach(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflow_NewMarkerDoesNotOverreach")()
	for _, msg := range []string{
		`{"error":"Try to load the model with a larger context length."}`,
		`{"error":"Failed to load model: insufficient memory for context length 131072"}`,
		`{"error":"the requested temperature is greater than the maximum"}`,
		`{"error":"model not found"}`,
	} {
		_, ok := ClassifyOverflow(errAs(msg))
		assert.False(t, ok, "must not classify as an overflow: %s", msg)
	}
}

// TestClassifyOverflow_OllamaStructuredStillWins: ollama's quoted "n_ctx" is a JSON
// field and keeps its own path; the bare-prose regexes must not poach it or change
// what it yields.
func TestClassifyOverflow_OllamaStructuredStillWins(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflow_OllamaStructuredStillWins")()
	o, ok := ClassifyOverflow(errAs(`{"error":{"code":400,"type":"exceed_context_size_error",` +
		`"message":"request (72106 tokens) exceeds the available context size (65536 tokens)",` +
		`"n_prompt_tokens":72106,"n_ctx":65536}}`))
	require.True(t, ok)
	assert.Equal(t, 65536, o.WindowTokens)
	assert.Equal(t, 72106, o.PromptTokens)
}

// TestClassifyOverflow_VLLMRefusal is the other backend measured on 2026-08-05.
// vLLM uses OpenAI's wording, which the oracle already matched; this pins that the
// new marker did not disturb it. PromptTokens stays unreported because vLLM writes
// "you requested N output tokens", which openAIRequested does not match — recorded
// rather than papered over.
func TestClassifyOverflow_VLLMRefusal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyOverflow_VLLMRefusal")()
	o, ok := ClassifyOverflow(errAs(`{"error":{"message":"This model's maximum context ` +
		`length is 1024 tokens. However, you requested 8 output tokens and your prompt ` +
		`contains at least 1017 input tokens, for a total of at least 1025 tokens.",` +
		`"type":"BadRequestError","param":"input_tokens","code":400}}`))
	require.True(t, ok)
	assert.Equal(t, 1024, o.WindowTokens)
	assert.Zero(t, o.PromptTokens)
}

// TestLMStudio_Live is the observation the hermetic shapes above were transcribed
// from, re-run against the real server so the two cannot drift.
//
// INERT unless SHOKA_LIVE_LMSTUDIO is set — it needs LM Studio running, so it is not
// part of the gate. LM Studio must be started with a model loaded CPU-only
// (`lms load <model> --gpu off -c <n> --identifier <id>`) so nothing competes with
// ollama for the GPU. Run:
//
//	SHOKA_LIVE_LMSTUDIO=http://127.0.0.1:1234 SHOKA_LIVE_LMSTUDIO_MODEL=ctxprobe \
//	SHOKA_LIVE_LMSTUDIO_CTX=4096 \
//	  go test ./pkg/librarian/llm/ -run TestLMStudio_Live -v -count=1
func TestLMStudio_Live(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLMStudio_Live")()
	base := os.Getenv("SHOKA_LIVE_LMSTUDIO")
	if base == "" {
		t.Skip("SHOKA_LIVE_LMSTUDIO unset — needs a running LM Studio, not part of the gate")
	}
	model := os.Getenv("SHOKA_LIVE_LMSTUDIO_MODEL")
	if model == "" {
		model = "ctxprobe"
	}
	wantCtx := 0
	if v := os.Getenv("SHOKA_LIVE_LMSTUDIO_CTX"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &wantCtx)
	}
	t.Setenv("OPENAI_API_KEY", "lmstudio")

	tokens, source, err := newOpenAIClientForWindowTest(base+"/v1", model).
		ContextWindow(context.Background())
	t.Logf("derivation: tokens=%d source=%s err=%v", tokens, source, err)
	require.NoError(t, err)
	assert.Equal(t, WindowSourceAPI, source,
		"before this change LM Studio stated nothing on /v1/models and landed on the floor")
	if wantCtx > 0 {
		assert.Equal(t, wantCtx, tokens, "the derived window must be the LOADED context")
	}

	// The refusal, classified. The prompt is deliberately far over whatever is
	// loaded, and LM Studio refuses without evaluating it.
	body, _ := json.Marshal(map[string]any{
		"model": model, "temperature": 0, "max_tokens": 8,
		"messages": []any{map[string]string{"role": "user",
			"content": "Reply OK.\n" + strings.Repeat("The quick brown fox jumps over the lazy dog. ", 4000)}},
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost,
		base+"/v1/chat/completions", bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 120 * time.Second, Transport: testspan.Transport(t, "lmstudio", nil)}).Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	t.Logf("oversized prompt: HTTP %d", resp.StatusCode)
	t.Logf("body (verbatim): %s", string(raw))

	o, ok := ClassifyOverflow(errAs(string(raw)))
	t.Logf("ClassifyOverflow: recognised=%v %s", ok, o.String())
	require.True(t, ok, "LM Studio's refusal must now be recognised as an overflow")
	assert.Equal(t, Yes, o.Truncated)
	assert.Positive(t, o.WindowTokens, "the stated limit must be extracted")
	if wantCtx > 0 {
		assert.Equal(t, wantCtx, o.WindowTokens)
	}
}
