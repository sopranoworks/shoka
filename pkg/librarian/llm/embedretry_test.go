package llm

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestOpenAIEmbedder_A5xxIsOneRequest is open.md item AE's proof, verified rather
// than assumed: the SDK's own retries are off for the embedder (newOpenAIEmbedder,
// option.WithMaxRetries(0)), so an endpoint that refuses with a 5xx is asked once,
// not up to three times, for one Embed call.
func TestOpenAIEmbedder_A5xxIsOneRequest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOpenAIEmbedder_A5xxIsOneRequest")()
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()

	e := newOpenAIEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"})
	_, err := e.Embed(context.Background(), "hi")
	if err == nil {
		t.Fatal("expected an error from a 500 response")
	}
	if got := requests.Load(); got != 1 {
		t.Errorf("embedder made %d requests against a 5xx refusal, want exactly 1 (no SDK retries)", got)
	}
}
