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

// LM Studio (2026-08-05). What is left here is the REFUSAL half: the wording LM Studio
// refuses an oversized request with, measured against LM Studio 0.4.19+2 - see
// reports/2026-08-05-verify-lmstudio-vllm-complete.md §1.3 and §1.5. The shapes below are
// transcriptions of what that server actually sent, not reconstructions from documentation.
//
// The other half - its own /api/v0/models route, asked after the models path stated
// nothing - is removed (2026-10-24): a request built for one server. Its backend is covered
// by the refusal below, which states the loaded window (TestRefusalLearning_LMStudio).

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
	// LM Studio's /v1/models states nothing, and its own route is no longer asked
	// (2026-10-24): the ladder lands on the resting window and the REFUSAL below is what
	// states the loaded window.
	assert.Equal(t, WindowSourceResting, source)
	assert.Equal(t, RestingWindowTokens(), tokens)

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
