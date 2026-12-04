package librariansrc_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// gateCeiling is the ceiling on one embedding request of a ladder row: the configuration's
// `request_timeout`, or, where it names none, the one the server resolves for an omitted key.
func gateCeiling(cfg libbench.Config) time.Duration {
	if cfg.RequestTimeout > 0 {
		return cfg.RequestTimeout
	}
	return livecfg.DefaultRequestTimeout
}

// gateEmbedder is the embedder a ladder row asks. Every route to the endpoint, a single text, a
// batch and a submission, is bounded by the ceiling, which the pool arms at submission.
func gateEmbedder(cfg libbench.Config) (llm.Embedder, error) {
	return llm.NewEmbedder(llm.LLMConfig{
		Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(), Model: cfg.EmbedModel,
		RequestTimeout: gateCeiling(cfg),
	})
}

// A ladder row's request ends at the ceiling against an endpoint that takes it and says nothing,
// and no row builds an embedder any other way.
func TestEveryLadderRowsEmbedderHasTheRequestCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryLadderRowsEmbedderHasTheRequestCeiling")()
	require.Equal(t, livecfg.DefaultRequestTimeout, gateCeiling(libbench.Config{}),
		"a configuration naming no request_timeout")

	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	embedder, err := gateEmbedder(libbench.Config{
		Provider: llm.ProviderOpenAI, BaseURL: srv.URL + "/v1", EmbedModel: "m",
		// CONFIGURED: the ceiling under test, standing for a configuration's request_timeout.
		RequestTimeout: 200 * time.Millisecond,
	})
	require.NoError(t, err)

	dispatcher, ok := embedder.(llm.Dispatcher)
	require.True(t, ok, "the vector worker hands files in through Submit")
	for name, ask := range map[string]func() error{
		"embed": func() error { _, err := embedder.Embed(context.Background(), "probe"); return err },
		"submit": func() error {
			_, err := dispatcher.Submit(context.Background(), []string{"probe"}).Resolve(context.Background())
			return err
		},
	} {
		answered := make(chan error, 1)
		go func() { answered <- ask() }()
		select {
		case err := <-answered:
			require.Error(t, err, name)
		// DERIVED: the endpoint never answers, so the request's own ceiling is all that ends it;
		// the look is many times that and decides only how long a red takes.
		case <-time.After(10 * time.Second):
			t.Fatalf("%s: the request had no end while the endpoint said nothing", name)
		}
	}

	ladder, err := os.ReadFile("testdata/ladder.yaml")
	require.NoError(t, err)
	rows := 0
	for _, line := range strings.Split(string(ladder), "\n") {
		file, found := strings.CutPrefix(strings.TrimSpace(line), "file: internal/librariansrc/")
		if !found {
			continue
		}
		rows++
		src, err := os.ReadFile(file)
		require.NoError(t, err)
		require.False(t, strings.Contains(string(src), "llm.NewEmbedder("), "%s builds an embedder without gateEmbedder", file)
	}
	require.NotZero(t, rows, "the ladder names no row's file")
}
