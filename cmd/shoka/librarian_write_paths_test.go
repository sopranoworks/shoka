package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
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
//
// Nothing here is a stand-in for the installation. The owner builds its own client,
// embedder and judge — that is what it is for — so the destinations are a real
// *librarian.Librarian and a real store, and what is faked is only what the RELOADER
// decides: which file, and whether the backend answered.

// wpFileConfig is what the operator's YAML says. It names a rerank endpoint and an enabled
// classifier, so a route that installs a subset is visible as a subset.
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
	fingerprint librarian.Fingerprint
	maxSteps    int
	judge       bool
	vecBaseURL  string
	state       libconfig.State
}

func wpRun(t *testing.T, route, fileEndpoint, endpoint string,
	drive func(owner *libconfig.Owner, deps reloadDeps, checker statusApplier)) wpInstalled {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = store.Close() })
	settings, serr := uisettings.New(filepath.Join(dir, "settings.json"))
	require.NoError(t, serr)
	lib := librarian.New(nil, 0).WithLogger(quietLogger())
	owner := libconfig.New(lib, store, settings, quietLogger())

	deps := reloadDeps{
		// ONE file, read identically by both runs; the endpoint under test arrives the
		// same way in both, through the persisted override. The only variable left is
		// the ROUTE.
		loadConfig:  func(string) (*config.Config, error) { return wpFileConfig(fileEndpoint), nil },
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult { return llm.HealthResult{Kind: llm.HealthReady} },
	}
	drive(owner, deps, &fakeApplier{})

	st := owner.State()
	require.Equal(t, endpoint, st.BaseURL, "%s: the endpoint that ended in force", route)
	return wpInstalled{
		fingerprint: lib.Fingerprint(),
		maxSteps:    lib.MaxSteps(),
		judge:       store.RerankJudgeInstalled(),
		vecBaseURL:  store.VectorStatus().BaseURL,
		state:       st,
	}
}

func TestTheUIsTwoWritePathsReachTheSamePlace(t *testing.T) {
	ctx := context.Background()
	fileEndpoint, endpoint := deadEndpoint(t), deadEndpoint(t)

	// Route 1: the operator edits the file and clicks "Reload from config file".
	viaFile := wpRun(t, "reload", fileEndpoint, endpoint, func(owner *libconfig.Owner, deps reloadDeps, checker statusApplier) {
		require.NoError(t, owner.PersistBaseURL(endpoint))
		newLibrarianReloader("ignored.yaml", owner, checker, deps)(ctx)
	})

	// Route 2: the operator types the endpoint into Settings → Librarian.
	viaUI := wpRun(t, "base-url", fileEndpoint, endpoint, func(owner *libconfig.Owner, deps reloadDeps, checker statusApplier) {
		newLibrarianBaseURLSetter("ignored.yaml", owner, checker, deps)(ctx, endpoint)
	})

	require.Equal(t, viaFile.fingerprint, viaUI.fingerprint,
		"the two routes left the chat loop describing different backends — the fingerprint "+
			"or the context window reached one and not the other")
	require.Equal(t, endpoint, viaFile.fingerprint.BaseURL,
		"the loop's fingerprint names the endpoint in force, not the one it replaced")
	require.Equal(t, viaFile.maxSteps, viaUI.maxSteps)
	require.Equal(t, viaFile.judge, viaUI.judge, "one route installed the ranking judge and the other did not")
	require.True(t, viaFile.judge, "and the file names a rerank_url, so both must have installed one")
	require.Equal(t, viaFile.vecBaseURL, viaUI.vecBaseURL,
		"one route left the classifier's embedder on the previous endpoint")
	// The classifier inherits the FILE's librarian base URL, not the web UI's chat
	// override — `embedding_base_url` is its own key and the override is the chat
	// endpoint's. Both routes agree on that, which is what this pin is about; whether
	// the override ought to propagate is a product question and is not decided here.
	require.Equal(t, fileEndpoint, viaFile.vecBaseURL)
	require.Equal(t, viaFile.state, viaUI.state, "the owner answers differently depending on the route taken")
}
