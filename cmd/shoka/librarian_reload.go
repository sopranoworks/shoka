package main

import (
	"context"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// clientSwapper is the subset of *librarian.Librarian the reloader drives: it
// swaps the live LLM client. (An interface so the reloader is testable without a
// real Librarian or a cloud call.)
type clientSwapper interface {
	SetClient(llm.Client)
	SetMaxSteps(int)
	// SetContextWindow keeps the context budget aligned with the model a reload
	// installed: a window describing the previous model would bound admission
	// against the wrong limit.
	SetContextWindow(tokens int, model string)
	// SetFingerprint installs the full determining triple. A reload can change the
	// endpoint as well as the model, and both change the window.
	SetFingerprint(librarian.Fingerprint)
	// DeriveWindow re-asks the backend after a change. Until it returns, the budget
	// sits at the new floor.
	DeriveWindow(context.Context)
}

// statusApplier is the subset of *libstatus.Checker the reloader drives: it
// commits a new config + the health result just observed for it.
type statusApplier interface {
	Apply(llm.LLMConfig, llm.HealthResult) libstatus.Snapshot
}

// reloadDeps are the reloader's collaborators — real in production (config.Load /
// llm.CheckHealth / llm.NewClient), fakes in tests so no config file or cloud call
// is needed.
type reloadDeps struct {
	loadConfig  func(string) (*config.Config, error)
	checkHealth func(context.Context, llm.LLMConfig) llm.HealthResult
	newClient   func(llm.LLMConfig) (llm.Client, error)
	// onClassifierReload is called after a successful LLM client swap with the
	// new config so the caller can re-wire the classifier and vector index.
	// May be nil (no classifier support).
	onClassifierReload func(context.Context, *config.Config)
}

// newLibrarianReloader builds the B-73 Option-2 reload action: an llm-block-only,
// manual config reload. It re-reads the config FILE, takes only the llm block,
// runs the one-call connection test, and on a ready outcome swaps the live LLM
// client (the model is captured at construction, so this installs a NEW client)
// and commits the new config to the status checker. On ANY failure — a config
// load/validation error, no llm block, a non-ready health kind, or a client-build
// error — the OLD client is kept and the typed cause is reported; nothing is
// applied. Shoka NEVER writes config: persistence is the operator's own edit to
// the authoritative YAML, which this re-reads.
func newLibrarianReloader(configPath string, lib clientSwapper, checker statusApplier, store *uisettings.Store, deps reloadDeps) func(context.Context) libstatus.Snapshot {
	return func(ctx context.Context) libstatus.Snapshot {
		cfg, err := deps.loadConfig(configPath)
		if err != nil {
			return libstatus.SnapshotFor(llm.LLMConfig{}, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "config reload failed: " + err.Error(),
			})
		}
		lc := llmConfig(cfg)
		if !lc.IsConfigured() {
			return libstatus.SnapshotFor(lc, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "the reloaded config has no librarian (llm provider+model) block",
			})
		}
		// WebUI-persisted overrides take precedence over config-file values.
		if store != nil {
			s := store.Get()
			if s.MaxSteps != nil {
				lc.MaxSteps = *s.MaxSteps
			}
			if s.BaseURL != nil {
				lc.BaseURL = *s.BaseURL
			}
		}
		res := deps.checkHealth(ctx, lc)
		if res.Kind != llm.HealthReady {
			return libstatus.SnapshotFor(lc, res)
		}
		newClient, err := deps.newClient(lc)
		if err != nil {
			return libstatus.SnapshotFor(lc, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "cannot build LLM client: " + err.Error(),
			})
		}
		lib.SetClient(newClient)
		lib.SetMaxSteps(lc.MaxSteps)
		// The window comes from the reloaded FILE config, not from lc: llm.LLMConfig
		// carries what the client needs to make a call, and the context window is a
		// budget input rather than a request parameter.
		// The full triple, not just the model: a reload can retarget base_url too,
		// and the window belongs to the whole triple. Changing it drops the budget to
		// the new floor immediately; DeriveWindow raises it again on evidence.
		lib.SetContextWindow(cfg.Librarian.ContextTokens, lc.Model)
		lib.SetFingerprint(librarian.Fingerprint{
			Provider: lc.Provider, BaseURL: lc.BaseURL, Model: lc.Model,
		})
		lib.DeriveWindow(ctx)
		if deps.onClassifierReload != nil {
			deps.onClassifierReload(ctx, cfg)
		}
		return checker.Apply(lc, res)
	}
}
