// Package libconfig owns the librarian's configuration and everything derived from it.
//
// # Why it exists
//
// Before it, the librarian's configuration was resolved in three places and installed in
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
// So there is one Owner. It holds the resolved configuration, it installs into every sink
// there is, and installing a SUBSET is not expressible — Apply is the only way in and it
// does all of them. A caller does not ask whether a judge is configured by looking at a
// pointer; it asks the Owner, which knows because it holds the configuration that decides
// it.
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
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Loop is the running tool-call loop a configuration installs a client into.
// *librarian.Librarian satisfies it.
type Loop interface {
	SetClient(llm.Client)
	SetMaxSteps(int)
	MaxSteps() int
	SetContextWindow(tokens int, model string)
	SetFingerprint(librarian.Fingerprint)
	DeriveWindow(context.Context)
}

// Ranking is the store every tool that searches ranks through. It holds the two things a
// librarian configuration installs there and nothing else asks it for: the judge that gets
// the last word on the order, and the classifier's vector index.
// *storage.FSGitStorage satisfies it.
type Ranking interface {
	SetRerankJudge(search.Judge)
	SetVectorConfig(*storage.VectorIndexConfig)
	StartVectorWorker(context.Context, time.Duration)
}

// Persisted is where a setting the operator changed in the web UI survives a restart.
// *uisettings.Store satisfies it.
type Persisted interface {
	Get() uisettings.Settings
	SetMaxSteps(int) error
	SetBaseURL(string) error
}

// Build is how the derived clients are made. Production passes llm.NewClient,
// llm.NewEmbedder and HTTPJudge; a test passes stand-ins and needs no endpoint.
//
// They are constructors and nothing more: none of the three dials anything, so Apply
// performs no I/O of its own beyond what a sink chooses to do (DeriveWindow asks the
// backend; StartVectorWorker starts one).
type Build struct {
	Client   func(llm.LLMConfig) (llm.Client, error)
	Embedder func(llm.LLMConfig) (llm.Embedder, error)
	Judge    func(url, model string) search.Judge
}

// HTTPJudge is the production judge constructor. The address is the whole of the
// configuration; an empty one is no judge, which the Owner decides from the CONFIGURATION
// rather than from what this returns.
func HTTPJudge(url, model string) search.Judge {
	ce := librarian.NewHTTPCrossEncoder(url, model)
	if ce == nil {
		return nil
	}
	return ce
}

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

// Owner holds the librarian's configuration and installs everything derived from it.
//
// Its data is private. What is exported is what a caller needs done — Apply, SetBaseURL,
// SetMaxSteps — and what a caller needs told: State, and the three questions asked often
// enough to deserve their own name.
type Owner struct {
	loop      Loop
	ranking   Ranking
	persisted Persisted
	build     Build
	log       *slog.Logger

	// mu covers `at` AND the installation, so two reloads cannot interleave and a
	// reader never sees a configuration that is half installed. It is held across the
	// sink calls deliberately: each sink has a lock of its own, so a search in flight
	// sees the old judge or the new one and never a torn pair, but only holding it here
	// makes "the generation rose" mean "every sink was reached".
	mu sync.RWMutex
	at State
}

// New builds the owner. Nothing is installed until Apply is called.
//
// loop may be nil: a server with the chat tool switched off still has a judge and a
// classifier to install, and they are independent capabilities.
func New(loop Loop, ranking Ranking, persisted Persisted, build Build, log *slog.Logger) *Owner {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Owner{loop: loop, ranking: ranking, persisted: persisted, build: build, log: log}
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
	if o.persisted != nil {
		s := o.persisted.Get()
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

	lc := o.Resolve(cfg)
	next := State{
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

	o.installLoop(ctx, lc, cfg, &next)
	o.installJudge(cfg, &next)
	o.installClassifier(ctx, cfg, &next)

	o.at = next
	// Reported when it CHANGES, on every application including the first. It was a
	// startup line once, which made it a statement that a reload could silently
	// falsify — the defect this package was written for.
	o.log.Info("librarian configuration applied",
		slog.Uint64("generation", next.Generation),
		slog.Bool("librarian_configured", next.LibrarianConfigured),
		slog.Bool("judge_configured", next.JudgeConfigured),
		slog.Bool("classifier_enabled", next.ClassifierEnabled),
		slog.Int("max_steps", next.MaxSteps),
		slog.String("model", next.Model),
		slog.Any("failures", next.Failures))
	return next
}

// installLoop swaps the chat loop's client and everything that describes the backend it
// now talks to. The fingerprint and the window go with the client, always: a fingerprint
// naming the previous endpoint is what the base-URL path used to leave behind.
func (o *Owner) installLoop(ctx context.Context, lc llm.LLMConfig, cfg *config.Config, next *State) {
	if o.loop == nil || !next.LibrarianConfigured {
		return
	}
	client, err := o.build.Client(lc)
	if err != nil {
		next.Failures = append(next.Failures, "llm client: "+err.Error())
		return
	}
	o.loop.SetClient(client)
	o.loop.SetMaxSteps(lc.MaxSteps)
	o.loop.SetContextWindow(cfg.Librarian.ContextTokens, lc.Model)
	o.loop.SetFingerprint(librarian.Fingerprint{
		Provider: lc.Provider, BaseURL: lc.BaseURL, Model: lc.Model,
	})
	o.loop.DeriveWindow(ctx)
}

// installJudge installs the ranking judge, or removes it. An empty address is no judge,
// and that is decided HERE, from the configuration — not by a caller looking at what a
// constructor returned.
func (o *Owner) installJudge(cfg *config.Config, next *State) {
	if o.ranking == nil {
		return
	}
	if !next.JudgeConfigured {
		o.ranking.SetRerankJudge(nil)
		return
	}
	o.ranking.SetRerankJudge(o.build.Judge(
		strings.TrimSpace(cfg.Librarian.RerankURL), next.JudgeModel))
}

// installClassifier installs the vector index's embedder, or deactivates it. A disabled
// classifier and an embedder that could not be built end in the same place, because they
// mean the same thing to everything downstream.
func (o *Owner) installClassifier(ctx context.Context, cfg *config.Config, next *State) {
	if o.ranking == nil {
		return
	}
	cc := cfg.Librarian.Classifier
	if !cc.Enabled {
		o.ranking.SetVectorConfig(nil)
		return
	}
	provider := cc.ResolvedProvider(cfg.Librarian.Provider)
	baseURL := cc.ResolvedBaseURL(cfg.Librarian.BaseURL)
	emb, err := o.build.Embedder(llm.LLMConfig{
		Provider: provider, BaseURL: baseURL, Model: cc.EmbeddingModel,
	})
	if err != nil {
		next.Failures = append(next.Failures, "classifier embedder: "+err.Error())
		o.ranking.SetVectorConfig(nil)
		return
	}
	o.ranking.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder:       emb,
		Model:          cc.EmbeddingModel,
		Provider:       provider,
		BaseURL:        baseURL,
		MaxInputTokens: cc.MaxInputTokens,
		MinSimilarity:  cc.MinSimilarity,
		EndpointKind:   cc.EndpointKind,
		ModelIdentity:  cc.ModelIdentity,
	})
	o.ranking.StartVectorWorker(ctx, vectorSweepInterval)
	next.ClassifierEnabled = true
	next.ClassifierModel = cc.EmbeddingModel
}

// vectorSweepInterval is how often the vector worker re-sweeps. It was written twice,
// identically, in the startup path and the reload hook.
const vectorSweepInterval = 5 * time.Minute

// PersistBaseURL records the web UI's base-URL override so it survives a restart and so
// the next Resolve folds it in. It installs nothing: the caller loads the file, resolves,
// gates on health, and then calls Apply — the same three steps the file reload takes,
// which is why the two can no longer install different things.
func (o *Owner) PersistBaseURL(url string) error {
	if o.persisted == nil {
		return nil
	}
	return o.persisted.SetBaseURL(url)
}

// Attach hands the owner the chat loop once the MCP wiring has built it.
//
// It exists because the loop is CONSTRUCTED by the tool registration and OWNED here, and
// those happen in that order at startup. It is a construction-order seam and nothing else:
// it is called once, before anything is applied, and it never decides whether a librarian
// is configured — the configuration decides that.
func (o *Owner) Attach(loop Loop) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.loop = loop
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
	if o.persisted != nil {
		err = o.persisted.SetMaxSteps(n)
	}
	if o.loop != nil {
		o.loop.SetMaxSteps(n)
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
