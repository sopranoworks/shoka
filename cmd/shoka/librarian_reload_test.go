package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// --- fakes (no real config file, no cloud call) ---

type fakeSwapper struct {
	set           int
	client        llm.Client
	maxSteps      int
	contextTokens int
	model         string
	fp            librarian.Fingerprint
	derives       int
}

func (f *fakeSwapper) SetClient(c llm.Client)                  { f.set++; f.client = c }
func (f *fakeSwapper) SetMaxSteps(n int)                       { f.maxSteps = n }
func (f *fakeSwapper) MaxSteps() int                           { return f.maxSteps }
func (f *fakeSwapper) SetFingerprint(fp librarian.Fingerprint) { f.fp = fp }

// DeriveWindow is a no-op here. The reloader's contract is that it CALLS it after a
// fingerprint change — which the counter records — and actually asking a backend is
// the Librarian's own business, covered by its own tests.
func (f *fakeSwapper) DeriveWindow(context.Context) { f.derives++ }

func (f *fakeSwapper) SetContextWindow(tokens int, model string) {
	f.contextTokens, f.model = tokens, model
}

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

// ownerFor is the librarian configuration's owner over a fake loop, with a fake client
// builder. The reloader no longer installs anything itself — it decides whether to apply —
// so what these tests watch is the loop the owner installs into.
func ownerFor(loop libconfig.Loop, newClient func(llm.LLMConfig) (llm.Client, error)) *libconfig.Owner {
	return libconfig.New(loop, nil, nil, libconfig.Build{
		Client:   newClient,
		Embedder: llm.NewEmbedder,
		Judge:    libconfig.HTTPJudge,
	}, quietLogger())
}

func cfgWith(provider, model string) *config.Config {
	c := &config.Config{}
	c.Librarian = config.LLMConfig{Provider: provider, Model: model}
	return c
}

// A ready reload swaps the live client and commits the new config to the checker.
func TestReloader_GoodModel_Swaps(t *testing.T) {
	swapper := &fakeSwapper{}
	applier := &fakeApplier{}
	newC := nopClient{}
	owner := ownerFor(swapper, func(llm.LLMConfig) (llm.Client, error) { return newC, nil })
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig:  func(string) (*config.Config, error) { return cfgWith("openai", "gpt-new"), nil },
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult { return llm.HealthResult{Kind: llm.HealthReady} },
	})

	snap := reload(context.Background())
	if swapper.set != 1 || swapper.client != newC {
		t.Errorf("expected the live client swapped once to the new client; set=%d", swapper.set)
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
	swapper := &fakeSwapper{}
	applier := &fakeApplier{}
	owner := ownerFor(swapper, func(llm.LLMConfig) (llm.Client, error) {
		t.Fatal("no client is built on a non-ready reload, because nothing is applied")
		return nil, nil
	})
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig: func(string) (*config.Config, error) { return cfgWith("openai", "gpt-typo"), nil },
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult {
			return llm.HealthResult{Kind: llm.HealthModelNotFound, Detail: `the model "gpt-typo" does not exist`}
		},
	})

	snap := reload(context.Background())
	if swapper.set != 0 || applier.applied != 0 {
		t.Errorf("a failed reload must apply NOTHING: swaps=%d applies=%d", swapper.set, applier.applied)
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
	swapper := &fakeSwapper{}
	applier := &fakeApplier{}
	owner := ownerFor(swapper, func(llm.LLMConfig) (llm.Client, error) { return nil, nil })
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
	if swapper.set != 0 || applier.applied != 0 {
		t.Errorf("a load error must apply nothing: swaps=%d applies=%d", swapper.set, applier.applied)
	}
	if snap.Kind != string(llm.HealthMisconfigured) || !strings.Contains(snap.Detail, "config reload failed") {
		t.Errorf("snapshot = %+v, want misconfigured naming the load failure", snap)
	}
}

// A reloaded file with no librarian block reports that, applies nothing.
func TestReloader_NotConfigured_KeepsOld(t *testing.T) {
	swapper := &fakeSwapper{}
	applier := &fakeApplier{}
	owner := ownerFor(swapper, func(llm.LLMConfig) (llm.Client, error) { return nil, nil })
	reload := newLibrarianReloader("ignored.yaml", owner, applier, reloadDeps{
		loadConfig: func(string) (*config.Config, error) { return &config.Config{}, nil }, // empty llm block
		checkHealth: func(context.Context, llm.LLMConfig) llm.HealthResult {
			t.Fatal("checkHealth must not run when unconfigured")
			return llm.HealthResult{}
		},
	})

	snap := reload(context.Background())
	if swapper.set != 0 || applier.applied != 0 {
		t.Errorf("an unconfigured reload must apply nothing: swaps=%d applies=%d", swapper.set, applier.applied)
	}
	if snap.Kind != string(llm.HealthMisconfigured) || !strings.Contains(snap.Detail, "no librarian") {
		t.Errorf("snapshot = %+v, want misconfigured naming the missing llm block", snap)
	}
}
