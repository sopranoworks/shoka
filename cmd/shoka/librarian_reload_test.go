package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// --- fakes (no real config file, no cloud call) ---
//
// What is faked here is what the RELOADER decides: which file to read and whether the
// backend answered. What it installs is not faked at all — the owner builds the client and
// applies it to a real *librarian.Librarian, because building is the owner's now and there
// is no constructor left to hand it. The endpoint each test configures is a loopback
// httptest server that states nothing, so DeriveWindow asks it, is told nothing, and
// leaves the floor in place.

type fakeApplier struct {
	applied int
	cfg     llm.LLMConfig
}

func (f *fakeApplier) Apply(cfg llm.LLMConfig, res llm.HealthResult) libstatus.Snapshot {
	f.applied++
	f.cfg = cfg
	return libstatus.SnapshotFor(cfg, res)
}

type nopClient struct{}

func (nopClient) CreateMessage(context.Context, llm.CreateMessageParams) (llm.Message, error) {
	return llm.Message{}, nil
}

// deadEndpoint is a backend that is reachable and states nothing.
func deadEndpoint(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// ownerFor is the librarian configuration's owner over the real things a configuration is
// applied to. The reloader installs nothing itself — it decides WHETHER to apply — so what
// these tests watch is the loop the owner installed into.
func ownerFor(t *testing.T) (*libconfig.Owner, *librarian.Librarian) {
	t.Helper()
	dir := t.TempDir()
	store, err := storage.NewFSGitStorage(dir)
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	settings, serr := uisettings.New(filepath.Join(dir, "settings.json"))
	if serr != nil {
		t.Fatalf("settings: %v", serr)
	}
	lib := librarian.New(nil, 0).WithLogger(quietLogger())
	return libconfig.New(lib, store, settings, quietLogger()), lib
}

func cfgWith(provider, model string) *config.Config {
	c := &config.Config{}
	c.Librarian = config.LLMConfig{Provider: provider, Model: model}
	return c
}

// cfgAt is cfgWith pointed at a reachable endpoint that states nothing.
func cfgAt(provider, model, baseURL string) *config.Config {
	c := cfgWith(provider, model)
	c.Librarian.BaseURL = baseURL
	return c
}

// A ready reload swaps the live client and commits the new config to the checker.
func TestReloader_GoodModel_Swaps(t *testing.T) {
	applier := &fakeApplier{}
	owner, lib := ownerFor(t)
	ep := deadEndpoint(t)
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig:  func(string) (*config.Config, error) { return cfgAt("openai", "gpt-new", ep), nil },
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult { return llm.HealthResult{Kind: llm.HealthReady} },
	})

	snap := reload(context.Background())
	// The live loop now describes the reloaded backend — the client went with the
	// fingerprint, which is what makes "it swapped" observable without a handle.
	if got := lib.Fingerprint(); got.Model != "gpt-new" || got.BaseURL != ep {
		t.Errorf("the loop's fingerprint = %+v, want the reloaded model and endpoint", got)
	}
	if owner.Generation() != 1 {
		t.Errorf("the configuration was not applied; generation=%d", owner.Generation())
	}
	if applier.applied != 1 || applier.cfg.Model != "gpt-new" {
		t.Errorf("expected the checker to commit the new config; applied=%d model=%q", applier.applied, applier.cfg.Model)
	}
	if snap.Kind != string(llm.HealthReady) || snap.Model != "gpt-new" {
		t.Errorf("snapshot = %+v, want ready with model gpt-new", snap)
	}
}

// A non-ready reload (e.g. the new model name is also wrong) keeps the OLD client
// and reports the typed detail — applies nothing.
func TestReloader_BadModel_KeepsOld(t *testing.T) {
	applier := &fakeApplier{}
	owner, lib := ownerFor(t)
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig: func(string) (*config.Config, error) { return cfgWith("openai", "gpt-typo"), nil },
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult {
			return llm.HealthResult{Kind: llm.HealthModelNotFound, Detail: `the model "gpt-typo" does not exist`}
		},
	})

	snap := reload(context.Background())
	if owner.Generation() != 0 || applier.applied != 0 {
		t.Errorf("a failed reload must apply NOTHING: generation=%d applies=%d", owner.Generation(), applier.applied)
	}
	if lib.Fingerprint().Model != "" {
		t.Errorf("a failed reload reached the loop: %+v", lib.Fingerprint())
	}
	if snap.Kind != string(llm.HealthModelNotFound) || !strings.Contains(snap.Detail, "gpt-typo") {
		t.Errorf("snapshot = %+v, want model_not_found with the typed detail", snap)
	}
	if snap.Model != "gpt-typo" {
		t.Errorf("snapshot model = %q, want the attempted model surfaced", snap.Model)
	}
}

// A config load/validation error fails the reload cleanly — nothing applied, the
// cause reported.
func TestReloader_LoadError_KeepsOld(t *testing.T) {
	applier := &fakeApplier{}
	owner, _ := ownerFor(t)
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig: func(string) (*config.Config, error) {
			return nil, errors.New("invalid configuration: bad key at line 9")
		},
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult {
			t.Fatal("checkHealth must not run on a load error")
			return llm.HealthResult{}
		},
	})

	snap := reload(context.Background())
	if owner.Generation() != 0 || applier.applied != 0 {
		t.Errorf("a load error must apply nothing: generation=%d applies=%d", owner.Generation(), applier.applied)
	}
	if snap.Kind != string(llm.HealthMisconfigured) || !strings.Contains(snap.Detail, "config reload failed") {
		t.Errorf("snapshot = %+v, want misconfigured naming the load failure", snap)
	}
}

// A reloaded file with no librarian block reports that, applies nothing.
func TestReloader_NotConfigured_KeepsOld(t *testing.T) {
	applier := &fakeApplier{}
	owner, _ := ownerFor(t)
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig: func(string) (*config.Config, error) { return &config.Config{}, nil }, // empty llm block
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult {
			t.Fatal("checkHealth must not run when unconfigured")
			return llm.HealthResult{}
		},
	})

	snap := reload(context.Background())
	if owner.Generation() != 0 || applier.applied != 0 {
		t.Errorf("an unconfigured reload must apply nothing: generation=%d applies=%d", owner.Generation(), applier.applied)
	}
	if snap.Kind != string(llm.HealthMisconfigured) || !strings.Contains(snap.Detail, "no librarian") {
		t.Errorf("snapshot = %+v, want misconfigured naming the missing llm block", snap)
	}
}
