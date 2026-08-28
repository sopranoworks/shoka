package main

import (
	"context"
	"strings"

	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// newLibrarianBaseURLSetter builds the Settings → Librarian base-URL change: persist the
// operator's override, then apply the configuration with it in force.
//
// # It is the reloader's three steps, deliberately
//
// Persist, load, resolve, gate on health, apply. Everything after the persist is
// character-for-character the shape of newLibrarianReloader, and that is the point: this
// used to swap the client and the step budget and stop, leaving the loop's FINGERPRINT
// naming the previous endpoint — which is what the window derivation and the model
// identity are decided against — and the classifier's embedder still pointed at it. A
// setting changed in the UI and a setting changed in the file now reach the same install.
func newLibrarianBaseURLSetter(
	configPath string,
	owner *libconfig.Owner,
	checker statusApplier,
	deps reloadDeps,
) func(context.Context, string) libstatus.Snapshot {
	return func(ctx context.Context, baseURL string) libstatus.Snapshot {
		if err := owner.PersistBaseURL(baseURL); err != nil {
			return libstatus.SnapshotFor(llm.LLMConfig{}, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "failed to persist base URL: " + err.Error(),
			})
		}
		cfg, err := deps.loadConfig(configPath)
		if err != nil {
			return libstatus.SnapshotFor(llm.LLMConfig{}, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "config load failed: " + err.Error(),
			})
		}
		// The override was just persisted, so Resolve folds it in. The base URL is not
		// reapplied by hand here; there is one statement of "the UI's value wins".
		lc := owner.Resolve(cfg)
		if !lc.IsConfigured() {
			return libstatus.SnapshotFor(lc, llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "the config has no librarian (llm provider+model) block",
			})
		}
		res := deps.checkHealth(ctx, lc)
		if res.Kind != llm.HealthReady {
			return checker.Apply(lc, res)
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
