package main

import (
	"context"
	"strings"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// statusApplier is the subset of *libstatus.Checker the reloader drives: it
// commits a new config + the health result just observed for it.
type statusApplier interface {
	Apply(llm.LLMConfig, llm.HealthResult) libstatus.Snapshot
}

// reloadDeps are the reloader's collaborators — real in production (config.Load /
// llm.CheckHealth), fakes in tests so no config file or cloud call is needed.
//
// It used to carry newClient and onClassifierReload as well. Both were BUILDING, and
// building is internal/libconfig.Owner's; what is left here is the two things this
// function decides — which file to read, and whether the backend answered.
type reloadDeps struct {
	loadConfig  func(string) (*config.Config, error)
	checkHealth func(context.Context, llm.LLMConfig) llm.HealthResult
}

// newLibrarianReloader builds the B-73 Option-2 reload action: an llm-block-only,
// manual config reload. It re-reads the config FILE, resolves the librarian
// configuration it would install, runs the one-call connection test, and on a ready
// outcome hands the whole configuration to its owner. On ANY failure — a config
// load/validation error, no llm block, or a non-ready health kind — the OLD
// configuration stays in force and the typed cause is reported; nothing is applied.
// Shoka NEVER writes config: persistence is the operator's own edit to the
// authoritative YAML, which this re-reads.
//
// # What changed on 2026-08-28
//
// It used to swap the client, the step budget, the window and the fingerprint itself,
// and then call a classifier hook — and it left the ranking judge alone, so an edited
// `rerank_url` did not take until the process restarted while everything else did. The
// installing is one call now (Owner.Apply), and a subset is not expressible.
//
// The one behavioural difference: a client that cannot be BUILT from an otherwise valid
// configuration used to abort the application, and now the owner installs what it can and
// reports the failure. Building a client fails only on an unknown provider, which config
// validation rejects at load, so the case is unreachable from a loaded config — and the
// snapshot still reports it as misconfigured.
func newLibrarianReloader(configPath string, owner *libconfig.Owner, checker statusApplier, deps reloadDeps) func(context.Context) libstatus.Snapshot {
	return func(ctx context.Context) libstatus.Snapshot {
		cfg, err := deps.loadConfig(configPath)
		if err != nil {
			return libstatus.SnapshotFor(llm.LLMConfig{}, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "config reload failed: " + err.Error(),
			})
		}
		lc := owner.Resolve(cfg)
		if !lc.IsConfigured() {
			return libstatus.SnapshotFor(lc, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "the reloaded config has no librarian (llm provider+model) block",
			})
		}
		res := deps.checkHealth(ctx, lc)
		if res.Kind != llm.HealthReady {
			return libstatus.SnapshotFor(lc, res)
		}
		if st := owner.Apply(ctx, cfg); len(st.Failures) > 0 {
			return libstatus.SnapshotFor(lc, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: strings.Join(st.Failures, "; "),
			})
		}
		return checker.Apply(lc, res)
	}
}
