package llm

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// llamaCppShaped answers as a llama.cpp model server does: /v1/models lists the models with no
// window, /v1/models/{id} and the other vendors' routes are not found, /props is a sample
// answer of that server (testdata/llamacpp-props.json, GET /props, the chat template elided).
func llamaCppShaped(t *testing.T) func(http.ResponseWriter, *http.Request) {
	t.Helper()
	props, err := os.ReadFile("testdata/llamacpp-props.json")
	require.NoError(t, err)
	return func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/models":
			writeJSON(w, map[string]any{"object": "list", "data": []any{
				map[string]any{"id": "example-model", "object": "model", "owned_by": "llama.cpp", "instance": "chat"},
				map[string]any{"id": "nomic-embed-text", "object": "model", "owned_by": "llama.cpp", "instance": "embed"},
			}})
		case "/props":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(props)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}
}

// The recorded server states its window nowhere the style's own paths reach; it is derived from /props,
// as the window each slot is served with.
func TestContextWindow_LlamaCppRecordedServerDerivesItsServedWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_LlamaCppRecordedServerDerivesItsServedWindow")()
	s := newSwapServer(t, llamaCppShaped(t))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "example-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 32768, tokens)
	assert.Equal(t, WindowSourceAPI, source)
	assert.Equal(t, []string{"/v1/models/example-model", "/v1/models", "/api/show", "/api/v0/models", "/props"}, s.requested())
}

// A /props that answers for another model (a proxy routing the path to another instance) is not
// this model's window.
func TestContextWindow_LlamaCppPropsOfAnotherModelIsNotRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestContextWindow_LlamaCppPropsOfAnotherModelIsNotRead")()
	s := newSwapServer(t, llamaCppShaped(t))
	c := newOpenAIClientForWindowTest(s.srv.URL+"/v1", "another-model")
	tokens, source, err := c.ContextWindow(context.Background())
	require.NoError(t, err)
	assert.Equal(t, FloorLocal, tokens)
	assert.Equal(t, WindowSourceFallback, source)
}
