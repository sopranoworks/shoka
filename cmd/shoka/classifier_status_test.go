package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/vector"
)

type fakeEmbedder struct{}

func (fakeEmbedder) Embed(context.Context, string) (*vector.EvaluationVector, error) {
	return vector.New([]float64{1})
}

func quietLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// ownerOver is the librarian configuration's owner over a store, with a stand-in embedder
// and no chat loop. The classifier used to be installed by a reload hook of its own; it is
// one of the things Apply installs now, so these tests ask Apply.
func ownerOver(s *storage.FSGitStorage, newEmbedder func(llm.LLMConfig) (llm.Embedder, error)) *libconfig.Owner {
	return libconfig.New(nil, s, nil, libconfig.Build{
		Client:   llm.NewClient,
		Embedder: newEmbedder,
		Judge:    libconfig.HTTPJudge,
	}, quietLogger())
}

// classifierCfg is a config whose classifier is enabled with the given embedding
// endpoint (inheriting the librarian provider).
func classifierCfg(embeddingBaseURL string) *config.Config {
	c := &config.Config{}
	c.Librarian = config.LLMConfig{Provider: "openai", Model: "gpt-x"}
	c.Librarian.Classifier = config.ClassifierConfig{
		Enabled:          true,
		EmbeddingModel:   "text-embed-x",
		EmbeddingBaseURL: embeddingBaseURL,
	}
	return c
}

// TestClassifierReloadHook_UsesNewConfigForEmbedderAndStatus is the §3.2 proof:
// a reload with a changed embedding_base_url must (a) build the embedder against
// the NEW endpoint — so the SERVER actually uses it, not merely the panel text —
// and (b) record the NEW endpoint in the live vector config that the status panel
// reads. Before the fix, (a) was correct but the recorded metadata used the
// startup config (main.go bug 3b), and status read the startup cfg entirely (3a).
func TestClassifierReloadHook_UsesNewConfigForEmbedderAndStatus(t *testing.T) {
	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var gotEmbed llm.LLMConfig
	newEmbedder := func(cfg llm.LLMConfig) (llm.Embedder, error) {
		gotEmbed = cfg
		return fakeEmbedder{}, nil
	}

	const newURL = "http://new-endpoint:11434/v1"
	ownerOver(s, newEmbedder).Apply(ctx, classifierCfg(newURL))

	// (a) the embedder was built against the NEW endpoint — the server embeds there.
	if gotEmbed.BaseURL != newURL {
		t.Fatalf("embedder built against %q, want the reloaded endpoint %q", gotEmbed.BaseURL, newURL)
	}
	if gotEmbed.Model != "text-embed-x" {
		t.Fatalf("embedder model = %q, want text-embed-x", gotEmbed.Model)
	}

	// (b) the live vector config the status panel reads records the NEW endpoint.
	vs := s.VectorStatus()
	if !vs.Configured {
		t.Fatalf("vector index not configured after reload")
	}
	if vs.BaseURL != newURL {
		t.Fatalf("live vector config BaseURL = %q, want %q", vs.BaseURL, newURL)
	}
	if vs.Model != "text-embed-x" || vs.Provider != "openai" {
		t.Fatalf("live vector config = %+v, want provider=openai model=text-embed-x", vs)
	}
}

// TestClassifierStatusProvider_ReflectsReload proves the status provider follows a
// live reload: it reports the endpoint the reload installed, and reports disabled
// after a reload that turns the classifier off. This is the fix for the stale
// panel (defect 3): status is sourced from storage, so it can never lag the
// running embedder.
func TestClassifierStatusProvider_ReflectsReload(t *testing.T) {
	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	newEmbedder := func(llm.LLMConfig) (llm.Embedder, error) { return fakeEmbedder{}, nil }
	status := classifierStatusProvider(s)
	owner := ownerOver(s, newEmbedder)

	// Initially inactive (no vector config set).
	if got := status(); got.Enabled {
		t.Fatalf("status Enabled before any config, want disabled: %+v", got)
	}

	// Reload to endpoint A → status reports A.
	owner.Apply(ctx, classifierCfg("http://a:11434/v1"))
	if got := status(); !got.Enabled || got.BaseURL != "http://a:11434/v1" {
		t.Fatalf("after reload A, status = %+v, want enabled BaseURL=http://a:11434/v1", got)
	}

	// Reload to endpoint B → status now reports B (not the stale A).
	owner.Apply(ctx, classifierCfg("http://b:11434/v1"))
	if got := status(); got.BaseURL != "http://b:11434/v1" {
		t.Fatalf("after reload B, status BaseURL = %q, want http://b:11434/v1 (stale)", got.BaseURL)
	}

	// Reload with classifier disabled → status reports disabled.
	disabled := &config.Config{}
	disabled.Librarian = config.LLMConfig{Provider: "openai", Model: "gpt-x"}
	owner.Apply(ctx, disabled)
	if got := status(); got.Enabled {
		t.Fatalf("after disabling reload, status = %+v, want disabled", got)
	}
}

// TestClassifierStatus_StartupCfgClosureWasStale is a RED artifact: it reproduces
// the pre-fix mechanism (a status closure that closes over the immutable startup
// config) and shows it CANNOT reflect a reloaded endpoint — the exact staleness
// removed by sourcing status from live storage. It asserts the contrast: the
// old-style closure stays on the old URL while the new provider follows the reload.
func TestClassifierStatus_StartupCfgClosureWasStale(t *testing.T) {
	startupCfg := classifierCfg("http://old:11434/v1")

	// Pre-fix shape: status derived from the captured STARTUP config.
	oldStyle := func() *libstatus.ClassifierStatus {
		cc := startupCfg.Librarian.Classifier
		return &libstatus.ClassifierStatus{
			Enabled: true,
			BaseURL: cc.ResolvedBaseURL(startupCfg.Librarian.BaseURL),
			Model:   cc.EmbeddingModel,
		}
	}

	// An operator edits the file to a new endpoint and reloads. The old-style
	// closure has no path to observe it — it still reports the old URL (the bug).
	if got := oldStyle().BaseURL; got != "http://old:11434/v1" {
		t.Fatalf("repro precondition: old-style closure = %q", got)
	}

	// The fix: a live-sourced provider reflects the reload.
	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ownerOver(s, func(llm.LLMConfig) (llm.Embedder, error) { return fakeEmbedder{}, nil }).
		Apply(ctx, classifierCfg("http://new:11434/v1"))
	if got := classifierStatusProvider(s)().BaseURL; got != "http://new:11434/v1" {
		t.Fatalf("fixed provider = %q, want http://new:11434/v1", got)
	}
}
