package main

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The two web-UI write paths reach the same place, asserted rather than argued.
//
// They did not. "Reload from config file" installed the client, the step budget, the
// context window, the fingerprint and the classifier; "Base URL" installed the client and
// the step budget and stopped — so after changing the endpoint in Settings the loop's
// FINGERPRINT still named the previous one (and the fingerprint is what the window
// derivation and the model identity are decided against) while the classifier's embedder
// was still pointed at it. Neither installed the ranking judge at all.
//
// Both go through internal/libconfig.Owner.Apply now, and this asserts the consequence:
// starting from the same state, with the same file and the same endpoint, the two paths
// leave the loop, the ranking and the owner's own answers IDENTICAL.

type wpRanking struct {
	judge   search.Judge
	vec     *storage.VectorIndexConfig
	workers int
}

func (r *wpRanking) SetRerankJudge(j search.Judge)                    { r.judge = j }
func (r *wpRanking) SetVectorConfig(c *storage.VectorIndexConfig)     { r.vec = c }
func (r *wpRanking) StartVectorWorker(context.Context, time.Duration) { r.workers++ }

type wpSettings struct{ s uisettings.Settings }

func (m *wpSettings) Get() uisettings.Settings { return m.s }
func (m *wpSettings) SetMaxSteps(n int) error  { m.s.MaxSteps = &n; return nil }
func (m *wpSettings) SetBaseURL(u string) error {
	m.s.BaseURL = &u
	return nil
}

type wpEmbedder struct{}

func (wpEmbedder) Embed(context.Context, string) (*vector.EvaluationVector, error) {
	return vector.New([]float64{1})
}

// wpFileConfig is what the operator's YAML says. The file names endpoint A; the UI is
// about to be told endpoint B.
func wpFileConfig(baseURL string) *config.Config {
	c := &config.Config{}
	c.Librarian = config.LLMConfig{
		Provider: "openai", Model: "gpt-x", BaseURL: baseURL, MaxSteps: 5,
		ContextTokens: 4096,
		RerankURL:     "http://rerank:8080/v1/rerank",
	}
	c.Librarian.Classifier = config.ClassifierConfig{Enabled: true, EmbeddingModel: "embed-x"}
	return c
}

// wpInstalled is everything the two paths are compared on: what reached the loop, what
// reached the ranking, and what the owner answers afterwards.
type wpInstalled struct {
	loop       fakeSwapper
	judge      bool
	vecBaseURL string
	state      libconfig.State
}

func wpRun(t *testing.T, path string, baseURL string,
	drive func(owner *libconfig.Owner, deps reloadDeps, checker statusApplier)) wpInstalled {
	t.Helper()
	loop, rank, store := &fakeSwapper{}, &wpRanking{}, &wpSettings{}
	owner := libconfig.New(loop, rank, store, libconfig.Build{
		Client:   func(llm.LLMConfig) (llm.Client, error) { return nopClient{}, nil },
		Embedder: func(llm.LLMConfig) (llm.Embedder, error) { return wpEmbedder{}, nil },
		Judge:    libconfig.HTTPJudge,
	}, quietLogger())

	deps := reloadDeps{
		// The FILE says endpoint A in both runs; only the route differs.
		loadConfig:  func(string) (*config.Config, error) { return wpFileConfig("http://a"), nil },
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult { return llm.HealthResult{Kind: llm.HealthReady} },
	}
	drive(owner, deps, &fakeApplier{})

	st := owner.State()
	require.Equal(t, baseURL, st.BaseURL, "%s: the endpoint that ended in force", path)
	return wpInstalled{
		loop:       *loop,
		judge:      rank.judge != nil,
		vecBaseURL: rank.vec.BaseURL,
		state:      st,
	}
}

func TestTheUIsTwoWritePathsReachTheSamePlace(t *testing.T) {
	ctx := context.Background()

	// Route 1: the operator edits the file to endpoint B and clicks "Reload from config
	// file". (The fake loader returns endpoint A, so the base URL under test is supplied
	// the same way in both runs — through the persisted override — and the only variable
	// left is the ROUTE.)
	viaFile := wpRun(t, "reload", "http://b", func(owner *libconfig.Owner, deps reloadDeps, checker statusApplier) {
		require.NoError(t, owner.PersistBaseURL("http://b"))
		newLibrarianReloader("ignored.yaml", owner, checker, deps)(ctx)
	})

	// Route 2: the operator types endpoint B into Settings → Librarian.
	viaUI := wpRun(t, "base-url", "http://b", func(owner *libconfig.Owner, deps reloadDeps, checker statusApplier) {
		newLibrarianBaseURLSetter("ignored.yaml", owner, checker, deps)(ctx, "http://b")
	})

	require.Equal(t, viaFile.loop, viaUI.loop,
		"the two routes left the chat loop in different states — the fingerprint, the "+
			"context window or the window derivation reached one and not the other")
	require.Equal(t, viaFile.judge, viaUI.judge, "one route installed the ranking judge and the other did not")
	require.True(t, viaFile.judge, "and the file names a rerank_url, so both must have installed one")
	require.Equal(t, viaFile.vecBaseURL, viaUI.vecBaseURL,
		"one route left the classifier's embedder on the previous endpoint")
	require.Equal(t, "http://b", viaFile.loop.fp.BaseURL,
		"the loop's fingerprint names the endpoint in force, not the one it replaced")
	require.Equal(t, viaFile.state, viaUI.state, "the owner answers differently depending on the route taken")
}
