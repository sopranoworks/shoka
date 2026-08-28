// Package libconfig owns the librarian's configuration and the work of applying it.
//
// # Why it exists
//
// Before it, the librarian's configuration was resolved in three places and installed from
// four, and no two of them installed the same set. The startup path installed everything;
// the file reload installed the client, the loop's budget, the window, the fingerprint and
// the classifier but NOT the ranking judge; the web UI's base-URL change installed the
// client and the budget and stopped, leaving the fingerprint naming the previous endpoint
// and the classifier's embedder pointed at it. "The web UI's saved value wins over the
// file's" was written out three times in three different words.
//
// None of those was a typo. They are what happens when the state lives nowhere in
// particular and each caller derives it: a fifth caller would have written a fifth subset,
// and the only way to find out which subset any of them wrote was to read all four.
//
// # It holds the doing, not only the state
//
// 8737e367 gave the configuration one owner and left the DOING outside: the owner drove
// four sinks, one of which handed it the three constructors, so building a client, an
// embedder and a judge still lived in cmd/shoka and was reached through an interface. That
// is the same reach-around from the other side — a caller holding the parts and assembling
// them — and it is the shape every gap the inventory found was an instance of.
//
// So the construction is here. `llm.NewClient`, `llm.NewEmbedder` and
// `librarian.NewHTTPCrossEncoder` are called in this file and nowhere else outside the
// benchmark harness, and `internal/archlint`'s Anchor-7 rules say so over every non-test
// file in the module. What crosses the boundary is a DESTINATION — which librarian, which
// store, which settings file — never a piece: New takes the three concrete things a
// configuration is applied TO, and nothing that helps apply it.
//
// # What it is not
//
// It is not a handle-holder. It hands out no client, no embedder and no judge for a caller
// to nil-check; the only thing that leaves it is State, which is a description — strings,
// numbers and booleans that a status card and a log line are made of, and that nothing can
// act on except by asking the Owner to change the configuration.
package libconfig

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// State is what the Owner will say about itself: a description, not a handle.
//
// Every field is a value. Nothing here can be called, swapped or nil-checked into a
// decision about what to install — that decision is the Owner's, and the only way to
// change it is to give the Owner a new configuration.
type State struct {
	// Generation counts applications. It starts at 0 (nothing applied yet) and rises by
	// one every time a configuration is installed, so "did the reload take" is a
	// question with an answer rather than an inference from a log line.
	Generation uint64
	// LibrarianConfigured is whether the chat loop has a backend: a provider and a
	// model. It is read from the configuration, never from whether a client is non-nil.
	LibrarianConfigured bool
	Provider            string
	BaseURL             string
	Model               string
	MaxSteps            int
	ContextTokens       int
	// JudgeConfigured is whether the ranking has a judge. An empty rerank_url is no
	// judge — absent, not broken — and this is that question answered once, here,
	// instead of at each caller that happens to hold the pointer.
	JudgeConfigured bool
	JudgeModel      string
	// ClassifierEnabled is whether the vector index has an embedder. It is false when
	// the classifier is switched off AND when its embedder could not be built, because
	// both mean the same thing to everything downstream: no semantic retrieval.
	ClassifierEnabled bool
	ClassifierModel   string
	// Failures are what could not be built from the configuration that was otherwise
	// applied — a client, an embedder — carried as text so the report is a description
	// too. An application with failures still happened: the sinks it could reach were
	// updated, and the generation rose.
	Failures []string
}

// Owner holds the librarian's configuration, and the implementation of applying it.
//
// Its data is private. What is exported is what a caller needs done — Apply, SetMaxSteps,
// PersistBaseURL — and what a caller needs told: State, Resolve, and the three questions
// asked often enough to deserve their own name.
type Owner struct {
	// The three destinations. Concrete, because "which librarian" and "which store" is
	// all that has to cross: an interface here would be a seam whose only purpose is
	// substitution, and a seam that exists for tidiness is one a caller can assemble
	// wrongly. They are never handed out.
	lib      *librarian.Librarian
	store    *storage.FSGitStorage
	settings *uisettings.Store
	log      *slog.Logger

	// mu covers `at` AND the installation, so two reloads cannot interleave and a
	// reader never sees a configuration that is half installed. It is held across the
	// destinations' own setters deliberately: each has a lock of its own, so a search
	// in flight sees the old judge or the new one and never a torn pair, but only
	// holding it here makes "the generation rose" mean "every destination was reached".
	mu sync.RWMutex
	at State
}

// New builds the owner over the things a configuration is applied to. Nothing is installed
// until Apply is called.
//
// lib may be nil: a server with the chat tool switched off still has a judge and a
// classifier to install, and they are independent capabilities. It is a concrete pointer
// rather than an interface precisely so that nil means nil.
func New(lib *librarian.Librarian, store *storage.FSGitStorage, settings *uisettings.Store, log *slog.Logger) *Owner {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Owner{lib: lib, store: store, settings: settings, log: log}
}

// Attach hands the owner the chat loop once the MCP wiring has built it.
//
// It exists because the loop is CONSTRUCTED by the tool registration and OWNED here, and
// those happen in that order at startup. It is a construction-order seam and nothing else:
// it is called once, before anything is applied, and it never decides whether a librarian
// is configured — the configuration decides that.
func (o *Owner) Attach(lib *librarian.Librarian) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.lib = lib
}

// Resolve is the LLM configuration cfg would install, with the web UI's persisted
// overrides already folded in. It installs nothing and changes nothing.
//
// It is exported because the health check and the status card are taken FOR a
// configuration and have to name the one that will be in force. It is the only statement
// of the override rule; the three copies it replaces each said it in different words.
func (o *Owner) Resolve(cfg *config.Config) llm.LLMConfig {
	lc := llm.LLMConfig{
		Provider:       cfg.Librarian.Provider,
		BaseURL:        cfg.Librarian.BaseURL,
		Model:          cfg.Librarian.Model,
		MaxSteps:       cfg.Librarian.MaxSteps,
		Temperature:    cfg.Librarian.Temperature,
		RequestTimeout: cfg.Librarian.RequestTimeout.Std(),
	}
	if o.settings != nil {
		s := o.settings.Get()
		if s.MaxSteps != nil {
			lc.MaxSteps = *s.MaxSteps
		}
		if s.BaseURL != nil {
			lc.BaseURL = *s.BaseURL
		}
	}
	return lc
}

// Apply installs everything cfg's librarian block determines, and is the only way in.
//
// The loop's client, its step budget, its context window and its fingerprint; the ranking
// judge; the classifier's embedder and vector index. A caller cannot install a subset,
// because there is no call that installs a subset — which is the whole point, and is why
// the base-URL change and the file reload can no longer disagree about what a
// configuration change means.
//
// It never fails. A client or an embedder that cannot be built from an otherwise valid
// configuration is recorded in State.Failures and the rest is still installed: refusing
// the whole application would leave the previous configuration in force with nothing
// saying so, which is the state this package exists to end.
func (o *Owner) Apply(ctx context.Context, cfg *config.Config) State {
	o.mu.Lock()
	defer o.mu.Unlock()

	next := o.resolved(cfg)
	o.installLoop(ctx, cfg, &next)
	o.installJudge(cfg, &next)
	o.installClassifier(ctx, cfg, &next)
	o.at = next
	o.report(next)
	return next
}

// resolved is what the next state will SAY, read from the configuration alone. It installs
// nothing, and every question the owner answers is settled here rather than inferred later
// from what a constructor returned.
func (o *Owner) resolved(cfg *config.Config) State {
	lc := o.Resolve(cfg)
	return State{
		Generation:          o.at.Generation + 1,
		LibrarianConfigured: lc.IsConfigured(),
		Provider:            lc.Provider,
		BaseURL:             lc.BaseURL,
		Model:               lc.Model,
		MaxSteps:            lc.MaxSteps,
		ContextTokens:       cfg.Librarian.ContextTokens,
		JudgeConfigured:     strings.TrimSpace(cfg.Librarian.RerankURL) != "",
		JudgeModel:          strings.TrimSpace(cfg.Librarian.RerankModel),
	}
}

// installLoop builds the chat loop's client and installs it together with everything that
// describes the backend it now talks to. The fingerprint and the window go with the client,
// always: a fingerprint naming the previous endpoint is what the base-URL path used to
// leave behind, and it is what the window derivation and the model identity are decided
// against.
func (o *Owner) installLoop(ctx context.Context, cfg *config.Config, next *State) {
	if o.lib == nil || !next.LibrarianConfigured {
		return
	}
	lc := o.Resolve(cfg)
	client, err := llm.NewClient(lc)
	if err != nil {
		next.Failures = append(next.Failures, "llm client: "+err.Error())
		return
	}
	o.lib.SetClient(client)
	o.lib.SetMaxSteps(lc.MaxSteps)
	o.lib.SetContextWindow(cfg.Librarian.ContextTokens, lc.Model)
	o.lib.SetFingerprint(librarian.Fingerprint{
		Provider: lc.Provider, BaseURL: lc.BaseURL, Model: lc.Model,
	})
	o.lib.DeriveWindow(ctx)
}

// installJudge builds the ranking judge and installs it, or removes it. An empty address is
// no judge, and that is decided from the CONFIGURATION — not by looking at what the
// constructor returned, which is the comparison that used to state the fact once, at
// startup, in a caller with no way of hearing about a reload.
func (o *Owner) installJudge(cfg *config.Config, next *State) {
	if o.store == nil {
		return
	}
	if !next.JudgeConfigured {
		o.store.SetRerankJudge(nil)
		return
	}
	// A judge is addressed by URL alone; NewHTTPCrossEncoder returns a typed nil for an
	// empty one, which the branch above has already excluded, so what reaches the store
	// is a judge or nothing and never an interface holding nil.
	o.store.SetRerankJudge(librarian.NewHTTPCrossEncoder(
		strings.TrimSpace(cfg.Librarian.RerankURL), next.JudgeModel))
}

// installClassifier builds the classifier's embedder and installs the vector index it
// feeds, or deactivates it. A disabled classifier and an embedder that could not be built
// end in the same place, because they mean the same thing to everything downstream.
func (o *Owner) installClassifier(ctx context.Context, cfg *config.Config, next *State) {
	if o.store == nil {
		return
	}
	cc := cfg.Librarian.Classifier
	if !cc.Enabled {
		o.store.SetVectorConfig(nil)
		return
	}
	provider := cc.ResolvedProvider(cfg.Librarian.Provider)
	baseURL := cc.ResolvedBaseURL(cfg.Librarian.BaseURL)
	emb, err := llm.NewEmbedder(llm.LLMConfig{
		Provider: provider, BaseURL: baseURL, Model: cc.EmbeddingModel,
	})
	if err != nil {
		next.Failures = append(next.Failures, "classifier embedder: "+err.Error())
		o.store.SetVectorConfig(nil)
		return
	}
	o.store.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder:       emb,
		Model:          cc.EmbeddingModel,
		Provider:       provider,
		BaseURL:        baseURL,
		MaxInputTokens: cc.MaxInputTokens,
		MinSimilarity:  cc.MinSimilarity,
		EndpointKind:   cc.EndpointKind,
		ModelIdentity:  cc.ModelIdentity,
	})
	o.store.StartVectorWorker(ctx, vectorSweepInterval)
	next.ClassifierEnabled = true
	next.ClassifierModel = cc.EmbeddingModel
}

// vectorSweepInterval is how often the vector worker re-sweeps. It was written twice,
// identically, in the startup path and the reload hook.
const vectorSweepInterval = 5 * time.Minute

// report says what is now in force. It is called on EVERY application, the first included,
// because state reported once at startup is state a reload can silently falsify — which is
// the line this package was written to replace.
func (o *Owner) report(st State) {
	o.log.Info("librarian configuration applied",
		slog.Uint64("generation", st.Generation),
		slog.Bool("librarian_configured", st.LibrarianConfigured),
		slog.Bool("judge_configured", st.JudgeConfigured),
		slog.Bool("classifier_enabled", st.ClassifierEnabled),
		slog.Int("max_steps", st.MaxSteps),
		slog.String("model", st.Model),
		slog.Any("failures", st.Failures))
}

// PersistBaseURL records the web UI's base-URL override so it survives a restart and so
// the next Resolve folds it in. It installs nothing: the caller loads the file, resolves,
// gates on health, and then calls Apply — the same three steps the file reload takes,
// which is why the two can no longer install different things.
func (o *Owner) PersistBaseURL(url string) error {
	if o.settings == nil {
		return nil
	}
	return o.settings.SetBaseURL(url)
}

// SetMaxSteps persists the web UI's step-budget override and installs it.
//
// It does not re-read the config file: the budget is the one librarian setting that
// determines nothing else — no client, no window, no judge, no embedder — so applying it
// is one call, and applying the whole configuration for it would re-derive a window and
// re-check a backend for a number the loop already has a setter for.
func (o *Owner) SetMaxSteps(n int) (State, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var err error
	if o.settings != nil {
		err = o.settings.SetMaxSteps(n)
	}
	if o.lib != nil {
		o.lib.SetMaxSteps(n)
	}
	o.at.MaxSteps = n
	o.log.Info("librarian configuration applied",
		slog.Uint64("generation", o.at.Generation),
		slog.Int("max_steps", n))
	return o.at, err
}

// State is what is in force now.
func (o *Owner) State() State {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.at
}

// JudgeConfigured answers "is a judge configured" — the question that used to be answered
// by whoever happened to hold the pointer.
func (o *Owner) JudgeConfigured() bool { return o.State().JudgeConfigured }

// MaxSteps is the tool-call loop's budget as the owner last installed it.
func (o *Owner) MaxSteps() int { return o.State().MaxSteps }

// Generation is how many configurations have been installed. It answers "did the reload
// take": ask before, ask after, compare.
func (o *Owner) Generation() uint64 { return o.State().Generation }
