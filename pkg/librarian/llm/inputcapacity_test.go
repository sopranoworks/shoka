package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Asking the endpoint: the parts of it that live in this package.
//
// The ladder as a whole — and whether a project indexes under each shape an endpoint can
// respond in — is pinned in internal/storage, against this package's real client. These pin
// what only this package can be asked about: which paths the metadata read touches, that
// what NewEmbedder returns is what carries the capability, and the probe's own shape.

// pathRecorder answers nothing and records every path it was asked for.
type pathRecorder struct {
	mu    sync.Mutex
	paths []string
}

func (p *pathRecorder) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		p.paths = append(p.paths, r.URL.Path)
		p.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/v1/models") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": []any{
				map[string]any{"id": "m", "object": "model", "owned_by": "llama.cpp"},
			}})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1"
}

func (p *pathRecorder) seen() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := append([]string(nil), p.paths...)
	sort.Strings(out)
	return out
}

func asker(t *testing.T, base string) InputCapacityAsker {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "test")
	e, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: base, Model: "m"})
	require.NoError(t, err)
	a, ok := e.(InputCapacityAsker)
	require.True(t, ok, "what NewEmbedder returns must be askable: %T does not carry the capability", e)
	return a
}

// The wiring pin. A stand-in Embedder must NOT be askable — that is what keeps a probe out
// of every test that has no endpoint — and what NewEmbedder returns must be.
func TestInputCapacity_OnlyAnEmbedderWithAnEndpointIsAskable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputCapacity_OnlyAnEmbedderWithAnEndpointIsAskable")()
	var stand Embedder = &recordingEmbedder{}
	_, ok := stand.(InputCapacityAsker)
	assert.False(t, ok, "a stand-in with no endpoint behind it would be sent a probe request")

	rec := &pathRecorder{}
	asker(t, rec.start(t))
}

// The metadata read asks the documented model paths and NOTHING ELSE. In particular it does
// not ask /props, where llama.cpp serves an n_ctx that belongs to the CHAT model — 32768
// against an embedder serving 512, measured 2026-09-02. Reading it would have looked like
// asking the endpoint and made the bound sixty-four times worse.
func TestInputCapacity_TheMetadataReadDoesNotAskForSomeoneElsesContext(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputCapacity_TheMetadataReadDoesNotAskForSomeoneElsesContext")()
	rec := &pathRecorder{}
	a := asker(t, rec.start(t))

	got := a.StatedInputCapacity(context.Background())
	assert.Equal(t, InputSourceNone, got.Source, "an endpoint carrying no window stated one")
	assert.False(t, got.Stated())

	for _, p := range rec.seen() {
		assert.NotContains(t, p, "props",
			"the read asked for the server's own context, which is not this model's")
		assert.NotContains(t, p, "/api/ps",
			"the read asked a vendor's private residency interface")
	}
	assert.Contains(t, rec.seen(), "/v1/models", "the documented models path was never asked")
}

// The published-name table: one entry, matched as a family prefix, and silent about
// everything else. A caller that gets ok=false must ask the endpoint.
func TestInputCapacity_ThePublishedNameTableAnswersOnlyForWhatItNames(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputCapacity_ThePublishedNameTableAnswersOnlyForWhatItNames")()
	for _, name := range []string{"text-embedding-3-small", "text-embedding-3-large", "TEXT-EMBEDDING-3-LARGE"} {
		n, ok := ManagedEmbedderInput(name)
		assert.True(t, ok, "%s is the family the table is for", name)
		assert.Equal(t, 8191, n)
	}
	for _, name := range []string{"nomic-embed-text", "bge-m3", "", "text-embedding-ada-002"} {
		_, ok := ManagedEmbedderInput(name)
		assert.False(t, ok, "%q was answered from a table that does not name it", name)
	}
}

// A probe is exactly the size it says it is, because that length is the one thing the caller
// knows about it and every derivation downstream uses it as a denominator.
func TestInputCapacity_AProbeIsExactlyTheSizeItWasAskedFor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestInputCapacity_AProbeIsExactlyTheSizeItWasAskedFor")()
	for _, n := range []int{1, 7, len(probeFiller), len(probeFiller) + 1, 5529} {
		assert.Len(t, probeText(n), n, "a probe of %d bytes was not %d bytes", n, n)
	}
	assert.Empty(t, probeText(0))
	assert.Empty(t, probeText(-1))
}
