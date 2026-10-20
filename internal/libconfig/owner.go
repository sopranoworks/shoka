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
// `llm.NewRanker` are called in this file and nowhere else outside the
// benchmark harness, and `internal/archlint`'s Anchor-7 rules say so over every non-test
// file in the module. What crosses the boundary is a DESTINATION — which librarian, which
// store, which settings file — never a piece: New takes the three concrete things a
// configuration is applied TO, and nothing that helps apply it.
//
// # It decides whether a configuration is usable, too
//
// 9b9a4d23 left four things outside, each named with what it would take. They are in as of
// this commit, because "named and left" was the wrong instruction: a class that holds the
// state with the using of it scattered is the thing being removed, and four scattered users
// is four.
//
//   - WHICH configuration. The owner reads its own file. `Reload` and `SetBaseURL` are the
//     web UI's two write paths and both are here; cmd/shoka carries a message to them and a
//     snapshot back, and branches on nothing.
//   - WHETHER it is usable. `llm.CheckHealth` is called here and nowhere else, and what a
//     failed check leaves in force is decided here — see Reload.
//   - The last health OBSERVATION, which used to be a second holder (libstatus.Checker)
//     carrying its own copy of the configuration beside it. The copy was the owner's state
//     written by a second writer; only the observation was ever the checker's own, and it
//     is a field here now. `libstatus` keeps the two JSON view types the web UI reads.
//   - The chat tool being OFF. A reload on such a server used to return before the owner,
//     so an edited rerank_url did not take on a configuration whose capabilities are
//     documented as independent.
//
// # What it is not
//
// It is not a handle-holder. It hands out no client, no embedder and no judge for a caller
// to nil-check; what leaves it is State and libstatus.Snapshot, which are descriptions —
// strings, numbers and booleans that a status card and a log line are made of, and that
// nothing can act on except by asking the Owner to change the configuration.
package libconfig

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/uisettings"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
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
	// LibrarianConfigured is whether the chat loop has a backend: the capability is
	// active AND a provider and a model are named. It is read from the configuration,
	// never from whether a client is non-nil.
	//
	// It takes `librarian.enabled: false` into account, which the status card it feeds
	// did not: a server with the chat tool switched off and a librarian block left in
	// the file used to be reported as configured, on the strength of two fields nothing
	// was going to use.
	LibrarianConfigured bool
	Provider            string
	BaseURL             string
	Model               string
	MaxSteps            int
	ContextTokens       int
	// JudgeConfigured is whether the ranking has a judge: a rerank_provider named, or a
	// rerank_url for the default one. Neither is no judge — absent, not broken — and
	// this is that question answered once, here, instead of at each caller that happens
	// to hold the pointer. JudgeProvider and JudgeModel describe it; a provider whose
	// keys the constructor refused is configured AND in Failures, and no judge is
	// installed.
	JudgeConfigured bool
	JudgeProvider   string
	JudgeModel      string
	// ClassifierEnabled is whether the vector index has an embedder: switched on AND
	// built. It is what the search path cares about, where "off" and "broken" mean the
	// same thing — no semantic retrieval.
	ClassifierEnabled bool
	// ClassifierDeclared is whether the configuration asks for one at all. It exists
	// because one consumer must tell "off" from "broken": an operator alerting on the
	// subsystem-health metric needs a capability that is switched off to read as
	// `disabled` and a capability whose embedder would not build to read as
	// `misconfigured`. Reading it from the config was that consumer's last reason to
	// hold one.
	ClassifierDeclared bool
	ClassifierModel    string
	// Failures are what the configuration determined and the owner could not put in
	// force — a client or an embedder that would not build, or a chat backend that did
	// not answer its check — carried as text so the report is a description too. An
	// application with failures still happened: the destinations it could reach were
	// updated, and the generation rose.
	Failures []string

	// ChatInFlight, EmbedInFlight and RerankInFlight are the three request pools'
	// RESOLVED bounds (item CL) — what inFlightOr actually returned, read from the
	// operator's own key when it named one and from the argued default otherwise. A
	// row or a caller that built its own client through libbench with no InFlight set
	// ran at its default silently until this was reported; the ladder is the one run
	// against the real backend, and a run whose bound nobody can quote is a run whose
	// figures cannot be set beside the next one's. Zero for a pool this configuration
	// never resolves (no chat backend, no judge, no classifier).
	ChatInFlight   int
	EmbedInFlight  int
	RerankInFlight int
}

// Owner holds the librarian's configuration, the implementation of applying it, and the
// last observation of whether the backend it names is usable.
//
// Its data is private. What is exported is what a caller needs done — Apply, Reload,
// SetBaseURL, SetMaxSteps — and what a caller needs told: State, Status, and the questions
// asked often enough to deserve their own name.
type Owner struct {
	// configPath is the file the owner re-reads on a reload. It is the authoritative
	// YAML the operator edits; Shoka never writes it.
	configPath string

	// The three destinations. Concrete, because "which librarian" and "which store" is
	// all that has to cross: an interface here would be a seam whose only purpose is
	// substitution, and a seam that exists for tidiness is one a caller can assemble
	// wrongly. They are never handed out.
	lib      *librarian.Librarian
	store    *storage.FSGitStorage
	settings *uisettings.Store
	log      *slog.Logger

	// applyMu serializes a whole OPERATION — read the file, check the backend, install
	// — so two reloads cannot interleave their halves and install a mixture. It is not
	// mu: a health check against a hanging backend can take the whole request timeout,
	// and a reader asking what the step budget is must not wait for it.
	applyMu sync.Mutex

	// mu covers `at`, `inForce` and the health observation, AND the installation, so a
	// reader never sees a configuration that is half installed. It is held across the
	// destinations' own setters deliberately: each has a lock of its own, so a search in
	// flight sees the old judge or the new one and never a torn pair, but only holding
	// it here makes "the generation rose" mean "every destination was reached". Nothing
	// that makes a network call is ever done under it.
	mu sync.RWMutex
	at State
	// inForce is the resolved LLM configuration the loop is running on, kept so a
	// refresh can re-check the backend without a caller deriving one. It never leaves.
	inForce   llm.LLMConfig
	health    llm.HealthResult
	checkedAt time.Time
	// embedHealth and rankHealth are the embedding and ranking roles' own last
	// observations, held beside the chat role's above rather than folded into it: three
	// roles, three probes, three independent observations (2026-09-12,
	// every-role-is-probed). Neither is ever asked for a decision the way the chat
	// role's gates installLoop — a probe here only records and reports.
	embedHealth    llm.HealthResult
	embedCheckedAt time.Time
	rankHealth     llm.HealthResult
	rankCheckedAt  time.Time

	// classifier, chat and judge are the three clients currently installed, kept so that
	// the next installation can RETIRE each. The three constructors return doors onto the
	// process's pools (pkg/librarian/llm/pool.go); closing a door fails what that client
	// still had queued, sends nothing more through it, and lets what was in flight
	// finish — so a reload never has the old client's backlog and the new client's
	// requests at the endpoint together. Under mu, like the installation they belong to.
	classifier io.Closer
	chat       io.Closer
	judge      io.Closer
}

// New builds the owner over the file it reads and the things a configuration is applied to.
// Nothing is installed until Apply or Reload is called.
//
// lib may be nil: a server with the chat tool switched off still has a judge and a
// classifier to install, and they are independent capabilities. It is a concrete pointer
// rather than an interface precisely so that nil means nil.
func New(configPath string, lib *librarian.Librarian, store *storage.FSGitStorage, settings *uisettings.Store, log *slog.Logger) *Owner {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Owner{configPath: configPath, lib: lib, store: store, settings: settings, log: log}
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
// It is exported for the one caller that has a parsed configuration in hand and needs to
// know what the librarian block will actually mean: cmd/shoka's startup, which folds the
// overrides back into cfg before the rest of the server is built from it. It is the only
// statement of the override rule; the three copies it replaces each said it in different
// words.
func (o *Owner) Resolve(cfg *config.Config) llm.LLMConfig {
	lc := llm.LLMConfig{
		Provider:       cfg.Librarian.Provider,
		BaseURL:        cfg.Librarian.BaseURL,
		Model:          cfg.Librarian.Model,
		MaxSteps:       cfg.Librarian.MaxSteps,
		Temperature:    cfg.Librarian.Temperature,
		RequestTimeout: cfg.Librarian.RequestTimeout.Std(),
		InFlight:       inFlightOr(cfg.Librarian.InFlight, llm.DefaultChatInFlight),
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

// ResolveClassifier is the embedding configuration cfg's classifier block would install.
//
// The classifier inherits the librarian's provider and base URL when it names none of its
// own. That inheritance was written twice — here and in the startup capability probe — and
// the two spellings disagreed about nothing only by luck.
//
// It inherits the RESOLVED base URL, so the web UI's endpoint override reaches the embedder
// the same way on both paths. Startup used to fold the override into cfg before anything
// read it and a reload did not, so an embedder inherited the UI's endpoint when the process
// started and the file's when the operator pressed reload — the same setting meaning two
// things depending on which path last ran.
//
// It also resolves how many requests the embedder has at the endpoint at once
// (`librarian.embedding.in_flight` → LLMConfig.InFlight). The key is a property of the
// endpoint, so it is read beside the endpoint's address and model; an absent key is the
// client's argued default, llm.DefaultEmbedInFlight, and the resolution is made HERE,
// once, rather than in internal/config — which carries no dependency on pkg/librarian and
// so cannot name the constant — or in each caller of NewEmbedder. Resolve does the same
// for the chat key and installJudge for the rerank key, through inFlightOr.
func (o *Owner) ResolveClassifier(cfg *config.Config) llm.LLMConfig {
	cc := cfg.Librarian.Classifier
	return llm.LLMConfig{
		Provider: cc.ResolvedProvider(cfg.Librarian.Provider),
		BaseURL:  cc.ResolvedBaseURL(o.Resolve(cfg).BaseURL),
		Model:    cc.EmbeddingModel,
		InFlight: inFlightOr(cc.InFlight, llm.DefaultEmbedInFlight),
	}
}

// JudgeConfig is what the ranking role's block resolves to: the provider, and what the
// provider is built with — the address, the model, the project, the passage bound, the
// in-flight count and the request ceiling — resolved the way ResolveClassifier resolves
// the embedder's. It is the ranking role's llm.LLMConfig under this package's names.
type JudgeConfig struct {
	// Provider is `librarian.rerank_provider`, and it IS the wire: one of
	// llm.RankProviders' four ranking shapes, or one of llm.RankChatWires' three chat
	// shapes. There is no second field saying which shape it speaks, because the name
	// says it; `librarian.rerank_wire` was that field for one commit and is gone.
	Provider       string
	URL            string
	Model          string
	Project        string
	PassageTokens  int
	InFlight       int
	RequestTimeout time.Duration
	// Writer is the chat model that writes the hypothetical answer, and it is filled for
	// a CHAT wire — the three names that rank with the deployment's own models — and for
	// no other: the resolved CHAT configuration with the name as its wire and each of the
	// address and the model falling back, per key, to the chat block's when this is the
	// wire the deployment already chats with.
	//
	// It is the resolved one and not the raw block, deliberately. llm.NewClient ends by
	// sizing the chat pool from cfg.InFlight, so building the writer from a
	// configuration whose in-flight count was left at zero would silently reset the
	// operator's `librarian.in_flight` to the role default. Resolving it here — where
	// the resolution already happens, once — makes that call idempotent.
	Writer llm.LLMConfig
}

// judgeModel is the model to describe this judge by: the ranking service's when there is
// one, and the WRITER's for a CHAT wire — the three names that rank with the deployment's
// own models — where the writer's is the only model named.
func (jc JudgeConfig) judgeModel() string {
	if llm.RanksWithOwnModels(jc.Provider) {
		return jc.Writer.Model
	}
	return jc.Model
}

// ResolveJudge is the judge cfg would install. It installs nothing. An absent
// `librarian.rerank_provider` is `systemone` (config.LLMConfig.ResolvedRerankProvider
// says why not the parent's); an absent or zero `librarian.rerank_in_flight` is that
// PROVIDER's argued default, llm.DefaultRankInFlight, resolved HERE like the other two
// roles' counts; the ceiling is `librarian.request_timeout`, the same one the chat role
// takes — the operator's patience is one number for every request on the path.
//
// It also holds the fallbacks of internal/config's rerank rule (validateRerank,
// 2026-09-08), which are all of one kind — a chat block's value standing in for a rerank
// one, for a writer of a hypothetical answer — and each of them is reached only when that
// function has already decided the key may be absent.
//
// A RANKING WIRE inherits nothing, whatever address it is served at: it is nobody's chat
// block, so there is nothing of its own for an absent key to mean. Until 2026-09-08
// `google` inherited a `gemini` chat block's address and model, on the reading that it was
// that vendor's own ranking service rather than a shape like the other three, and that
// inheritance could hand the Cloud Ranking API a chat model's name.
func (o *Owner) ResolveJudge(cfg *config.Config) JudgeConfig {
	prov := cfg.Librarian.ResolvedRerankProvider()
	url := strings.TrimSpace(cfg.Librarian.RerankURL)
	model := strings.TrimSpace(cfg.Librarian.RerankModel)
	var writer llm.LLMConfig
	if llm.RanksWithOwnModels(prov) {
		// A CHAT wire. This judge sends no ranking request: what it has is a WRITER,
		// built from the chat block, resolved, with the name as its wire.
		//
		// Everything of that block that is not overridden is carried on purpose: the
		// in-flight count, the ceiling, the temperature. llm.NewClient ends by sizing
		// the chat pool from cfg.InFlight, so building the writer from a block whose
		// count was left at zero would silently reset `librarian.in_flight`.
		//
		// Each of the other two keys falls back — PER KEY, never as a pair — to the
		// chat block's own when this is the wire the deployment already chats with.
		// That is the case an operator wants when the writer should be a smaller and
		// cheaper model of the same vendor: name the model alone and the address
		// comes with it. When it is a different wire there is no matching block, so
		// an absent address is that vendor's own documented endpoint (empty, which is
		// what llm.NewClient reads as the SDK's default) and an absent model was
		// refused at load.
		//
		// Until 2026-09-08 this arm had a second sub-arm for `self`, which laid both
		// keys over the block unconditionally and took its wire from
		// `rerank_chat_provider`. Both are gone: `self` with an address and a chat
		// wire IS the name with an address, written twice.
		own := prov == strings.TrimSpace(cfg.Librarian.Provider)
		writer = o.Resolve(cfg)
		writer.Provider = prov
		switch {
		case url != "":
			writer.BaseURL = url
		case !own:
			writer.BaseURL = ""
		}
		switch {
		case model != "":
			writer.Model = model
		case !own:
			writer.Model = ""
		}
	}
	return JudgeConfig{
		Writer:         writer,
		Provider:       prov,
		URL:            url,
		Model:          model,
		Project:        strings.TrimSpace(cfg.Librarian.RerankProject),
		PassageTokens:  cfg.Librarian.RerankInputTokens,
		InFlight:       inFlightOr(cfg.Librarian.RerankInFlight, llm.DefaultRankInFlight(prov)),
		RequestTimeout: cfg.Librarian.RequestTimeout.Std(),
	}
}

// llmConfig is the JudgeConfig as the constructor takes it.
func (jc JudgeConfig) llmConfig() llm.LLMConfig {
	return llm.LLMConfig{
		Provider:       jc.Provider,
		BaseURL:        jc.URL,
		Model:          jc.Model,
		Project:        jc.Project,
		InputTokens:    jc.PassageTokens,
		InFlight:       jc.InFlight,
		RequestTimeout: jc.RequestTimeout,
	}
}

// inFlightOr is the one resolution rule for the three in_flight keys: absent or zero is
// the role's argued default, which lives in pkg/librarian/llm and which internal/config
// cannot name.
func inFlightOr(set, def int) int {
	if set <= 0 {
		return def
	}
	return set
}

// CheckBackend asks whether a chat backend answers. It records nothing.
//
// It exists for the startup capability probe, which runs BEFORE anything is applied and
// whose outcome is "serve" or "exit", not "install". The probe is not a second owner: it
// makes no configuration decision, it asks the owner for the configuration to probe and for
// the call that probes it, and the result it obtains is handed back through RecordHealth.
func (o *Owner) CheckBackend(ctx context.Context, lc llm.LLMConfig) llm.HealthResult {
	return llm.CheckHealth(ctx, lc)
}

// CheckEmbedBackend is CheckBackend for the classifier's embedding endpoint.
func (o *Owner) CheckEmbedBackend(ctx context.Context, lc llm.LLMConfig) llm.HealthResult {
	return llm.CheckEmbedHealth(ctx, lc)
}

// CheckRankBackend is CheckBackend for the ranking role: a ranking SERVICE's own
// smallest request for a RANKING WIRE, or the chat role's probe against the judge's own
// resolved WRITER configuration for a CHAT wire (RanksWithOwnModels) — which may name a
// different address or model than the chat role's own (a rerank_model/rerank_url
// override), so this is a second call and never a reuse of the chat role's last
// observation. It records nothing.
func (o *Owner) CheckRankBackend(ctx context.Context, jc JudgeConfig) llm.HealthResult {
	if llm.RanksWithOwnModels(jc.Provider) {
		return llm.CheckHealth(ctx, jc.Writer)
	}
	return llm.CheckRankHealth(ctx, jc.llmConfig())
}

// Apply installs everything cfg's librarian block determines, and is the only way in.
//
// The loop's client, its step budget, its context window and its fingerprint; the ranking
// judge; the classifier's embedder and vector index. A caller cannot install a subset,
// because there is no call that installs a subset — which is the whole point, and is why
// the base-URL change and the file reload can no longer disagree about what a
// configuration change means.
//
// It takes a PARSED configuration rather than re-reading the file, because its caller is
// the startup path: cfg has already been loaded, validated and folded, and the rest of the
// server is built from that same object. Re-reading here would parse the file a second time
// and could pick up an edit made in between, so that startup and the server it starts
// disagreed about their own configuration. The reload path, whose whole purpose is to pick
// up an edit, reads the file itself — see Reload.
//
// It never fails. A client or an embedder that cannot be built from an otherwise valid
// configuration is recorded in State.Failures and the rest is still installed: refusing
// the whole application would leave the previous configuration in force with nothing
// saying so, which is the state this package exists to end.
func (o *Owner) Apply(ctx context.Context, cfg *config.Config) State {
	return o.apply(ctx, cfg, true)
}

// apply is Apply with the one decision the health check makes: whether the chat loop's
// client is replaced. Everything else is installed either way.
func (o *Owner) apply(ctx context.Context, cfg *config.Config, backendUsable bool) State {
	o.mu.Lock()
	defer o.mu.Unlock()

	next := o.resolved(cfg)
	switch {
	case !next.LibrarianConfigured:
		// The file has no chat backend. There is nothing to build and nothing to
		// carry forward: what the loop still holds is last configuration's client,
		// and the MCP tool cannot be unregistered live, but the CONFIGURATION says
		// unconfigured and that is what this describes.
	case backendUsable:
		o.installLoop(ctx, cfg, &next)
	default:
		o.keepLoop(&next)
	}
	// The classifier is installed BEFORE the judge, and the order is load-bearing since
	// 2026-09-08: the `self` judge ranks by the cosine between its hypothetical answer
	// and the vectors the index measured, so it is handed THE EMBEDDER THE INDEX IS
	// BUILT WITH — a cosine between two models' vectors is not a number. Both are
	// rebuilt on every apply, so the judge never holds a retired door.
	emb := o.installClassifier(ctx, cfg, &next)
	o.installJudge(cfg, emb, &next)
	o.at = next
	if next.LibrarianConfigured && backendUsable {
		o.inForce = o.Resolve(cfg)
	}
	o.report(next)
	return next
}

// resolved is what the next state will SAY, read from the configuration alone. It installs
// nothing, and every question the owner answers is settled here rather than inferred later
// from what a constructor returned.
func (o *Owner) resolved(cfg *config.Config) State {
	lc, active := o.chatBackend(cfg)
	next := State{
		Generation:          o.at.Generation + 1,
		LibrarianConfigured: active,
		Provider:            lc.Provider,
		BaseURL:             lc.BaseURL,
		Model:               lc.Model,
		MaxSteps:            lc.MaxSteps,
		ContextTokens:       cfg.Librarian.ContextTokens,
		JudgeConfigured:     cfg.Librarian.JudgeConfigured(),
		JudgeProvider:       cfg.Librarian.ResolvedRerankProvider(),
		JudgeModel:          strings.TrimSpace(cfg.Librarian.RerankModel),
		ClassifierDeclared:  cfg.Librarian.Classifier.Enabled,
	}
	if active {
		// The resolved bound, not the source's default (item CL) — lc is already
		// inFlightOr's answer, read here rather than re-derived.
		next.ChatInFlight = lc.InFlight
	}
	return next
}

// chatBackend is the loop's resolved configuration and whether there is one to install: a
// DECLARED-or-inferred-active capability that names a provider and a model.
//
// The two halves were asked in different places. `librarian.enabled` decided whether the
// tool was registered; provider-and-model decided what the status card said and whether a
// reload proceeded. A server with the chat tool off and a stale librarian block satisfied
// the second and not the first.
func (o *Owner) chatBackend(cfg *config.Config) (llm.LLMConfig, bool) {
	lc := o.Resolve(cfg)
	return lc, cfg.Librarian.LibrarianActive() && lc.IsConfigured()
}

// installLoop builds the chat loop's client and installs it together with everything that
// describes the backend it now talks to. The fingerprint and the window go with the client,
// always: a fingerprint naming the previous endpoint is what the base-URL path used to
// leave behind, and it is what the window derivation and the model identity are decided
// against.
func (o *Owner) installLoop(ctx context.Context, cfg *config.Config, next *State) {
	if o.lib == nil {
		return
	}
	lc := o.Resolve(cfg)
	client, err := llm.NewClient(lc)
	if err != nil {
		next.Failures = append(next.Failures, "llm client: "+err.Error())
		o.keepLoop(next)
		return
	}
	o.lib.SetClient(client)
	o.retireChat(client)
	o.lib.SetMaxSteps(lc.MaxSteps)
	o.lib.SetContextWindow(cfg.Librarian.ContextTokens, lc.Model)
	o.lib.SetFingerprint(librarian.Fingerprint{
		Provider: lc.Provider, BaseURL: lc.BaseURL, Model: lc.Model,
	})
	o.lib.DeriveWindow(ctx)
}

// keepLoop describes the chat backend that is STILL RUNNING, for an application that did
// not replace it.
//
// It is the answer to "what does a failed check leave in force". The check is one call to
// the chat backend: it observed the client, so it gates the client, and the judge and the
// classifier — separate backends it never touched — are installed from the file regardless.
// The description has to follow the client rather than the file, because a card naming a
// model the loop is not running is the fingerprint lie one field over.
func (o *Owner) keepLoop(next *State) {
	next.LibrarianConfigured = o.at.LibrarianConfigured
	next.Provider = o.at.Provider
	next.BaseURL = o.at.BaseURL
	next.Model = o.at.Model
	next.MaxSteps = o.at.MaxSteps
	next.ContextTokens = o.at.ContextTokens
	next.Failures = append(next.Failures,
		"the chat backend the file names did not answer; the loop keeps "+
			describeLoop(o.at))
}

// describeLoop names the chat backend in force, for a human reading a failure line.
func describeLoop(at State) string {
	if !at.LibrarianConfigured {
		return "no backend"
	}
	if at.BaseURL == "" {
		return at.Model + " (" + at.Provider + ", provider default endpoint)"
	}
	return at.Model + " (" + at.Provider + ", " + at.BaseURL + ")"
}

// installJudge builds the ranking judge and installs it, or removes it. No provider and no
// address is no judge, and that is decided from the CONFIGURATION — not by looking at what
// the constructor returned, which is the comparison that used to state the fact once, at
// startup, in a caller with no way of hearing about a reload.
//
// The judge is built through llm.NewRanker, the one constructor for the ranking role,
// with every key of the rerank block: the provider, the address, the model, the project,
// the passage bound (the judge's own, NOT the chunk bound — that is the embedding
// endpoint's number and was bounding this model's requests by accident), the in-flight
// count and the ceiling. A provider whose keys the constructor refuses — a hosted provider
// with no model, google with no project, crossencoder with no address — is recorded in
// Failures and NO judge is installed, the way a client that will not build is handled: the
// previous judge does not stay in force describing a configuration that is gone. Load-time
// validation (internal/config, validateRerank) refuses the same combinations first, so this
// branch is reached only by a configuration that passed it.
func (o *Owner) installJudge(cfg *config.Config, emb llm.Embedder, next *State) {
	if o.store == nil {
		return
	}
	if !next.JudgeConfigured {
		o.store.SetRerankJudge(nil)
		o.installEvaluator(nil)
		o.retireJudge(nil)
		return
	}
	jc := o.ResolveJudge(cfg)
	judge, retire, decider, err := buildJudge(jc, emb)
	if err != nil {
		next.Failures = append(next.Failures, "ranking judge: "+err.Error())
		o.store.SetRerankJudge(nil)
		o.installEvaluator(nil)
		o.retireJudge(nil)
		return
	}
	next.JudgeModel = jc.judgeModel()
	next.RerankInFlight = jc.InFlight
	o.store.SetRerankJudge(judge)
	o.installEvaluator(decider)
	o.retireJudge(retire)
}

// installEvaluator installs the evaluator the answer leaves with, or removes it (2026-10-20).
// It is the decision model of the ranking configuration: the wire the judge speaks, when that
// wire answers a decision (`systemone`), reached through the same ranker — the same address,
// model, credential, pool and ceiling — so there is no key of its own and nothing to configure
// besides the ranking. Any other judge, or none, leaves the librarian with no evaluator and
// its answers say `evaluation_absent: not_configured`.
func (o *Owner) installEvaluator(d llm.Inquirer) {
	if o.lib == nil {
		return
	}
	if d == nil {
		o.lib.SetEvaluator(nil)
		return
	}
	o.lib.SetEvaluator(librarian.NewEvaluator(d))
}

// buildJudge makes the judge jc describes, and hands back what has to be retired when it
// is replaced.
//
// Two kinds of thing, because the work divides in two. A ranking SERVICE — whatever the
// operator called it, on whichever wire — is a client of something that ranks text:
// llm.NewRanker builds one behind the ranking pool, and search.Sending is what turns a set
// of candidates into the request it takes and its dense answer back into a verdict about
// candidates. The judge that ranks with the deployment's OWN models (a CHAT wire's name,
// llm.RanksWithOwnModels) is not a client of anything that
// ranks — it reads the vectors the candidates already carry — so it is built where the
// candidates are, out of two tools: a writer over the chat client, and the classifier's
// embedder.
//
// The third thing returned is the decision wire's other face (llm.InquirerOf): for a
// ranking service whose wire also answers a decision (`systemone`), the same ranker as a
// llm.Inquirer, which installEvaluator hands the librarian so the answer leaves with the
// decision model's reading. It is nil for every other wire and for the chat-wire judge.
//
// A judge that cannot be built is an error here, before anything is installed, exactly as
// a client that will not build is: the previous judge does not stay in force describing a
// configuration that is gone.
func buildJudge(jc JudgeConfig, emb llm.Embedder) (search.Judge, io.Closer, llm.Inquirer, error) {
	if !llm.RanksWithOwnModels(jc.Provider) {
		ranker, err := llm.NewRanker(jc.llmConfig())
		if err != nil {
			return nil, nil, nil, err
		}
		judge := search.Sending(ranker)
		closer, _ := judge.(io.Closer)
		// The same ranker, seen as what a decision wire also answers: a decision rather than a
		// ranking. Nil for a wire that answers only rankings.
		decider, _ := llm.InquirerOf(ranker)
		return judge, closer, decider, nil
	}
	if emb == nil {
		// Load-time validation refuses this arm without an enabled classifier
		// (internal/config, validateRerank), so this is the embedder that was
		// declared and would not build — a failure already in Failures, said again
		// here because the judge cannot stand without it.
		return nil, nil, nil, fmt.Errorf("provider %q needs the classifier's embedder, which is not installed", jc.Provider)
	}
	writer, err := llm.NewClient(jc.Writer)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("the writer of the hypothetical answer: %w", err)
	}
	judge, err := search.Hypothetical(chatWriter{to: writer}, emb)
	if err != nil {
		if c, ok := writer.(io.Closer); ok {
			_ = c.Close()
		}
		return nil, nil, nil, err
	}
	// The writer is what this judge owns and what a reload must retire — a chat request
	// still queued through it then fails without being sent. The embedder is the
	// classifier's and is retired by retireClassifier; retiring it here would close a
	// door the vector worker is still using.
	closer, _ := writer.(io.Closer)
	return judge, closer, nil, nil
}

// installClassifier builds the classifier's embedder and installs the vector index it
// feeds, or deactivates it. A disabled classifier and an embedder that could not be built
// end in the same place, because they mean the same thing to everything downstream.
func (o *Owner) installClassifier(ctx context.Context, cfg *config.Config, next *State) llm.Embedder {
	if o.store == nil {
		return nil
	}
	cc := cfg.Librarian.Classifier
	if !cc.Enabled {
		o.store.SetVectorConfig(nil)
		o.retireClassifier(nil)
		return nil
	}
	ec := o.ResolveClassifier(cfg)
	emb, err := llm.NewEmbedder(ec)
	if err != nil {
		next.Failures = append(next.Failures, "classifier embedder: "+err.Error())
		o.store.SetVectorConfig(nil)
		o.retireClassifier(nil)
		return nil
	}
	// The previous embedder is retired BEFORE the store is pointed at the new one, and
	// before the new one probes. Both embedders are doors onto the one embedding pool,
	// so what the retired one had queued is failed rather than sent, and the new one's
	// input-bound probe (SetVectorConfig → deriveInputBound) waits behind at most one
	// request per slot — the old embedder's requests in flight, which finish — and never
	// behind its backlog. A sweep embed that arrives in the gap meets a retired door,
	// fails without being sent, is logged by the worker, and is re-embedded by the next
	// sweep, exactly as one that was already queued on it.
	o.retireClassifier(emb)
	o.store.SetVectorConfig(&storage.VectorIndexConfig{
		Embedder:       emb,
		Model:          ec.Model,
		Provider:       ec.Provider,
		BaseURL:        ec.BaseURL,
		MaxInputTokens: cc.EmbeddingInputTokens,
		EndpointKind:   cc.EndpointKind,
		ModelIdentity:  cc.ModelIdentity,
	})
	o.store.StartVectorWorker(ctx, vectorSweepInterval)
	next.ClassifierEnabled = true
	next.ClassifierModel = ec.Model
	next.EmbedInFlight = ec.InFlight
	// Returned so the judge can be handed it: the `self` judge scores against the
	// vectors THIS embedder produced, and there is no second way to reach the one the
	// index is built with.
	return emb
}

// retireClassifier closes the embedder the store was using and remembers the one it uses
// now, which may be nil. Close retires a door onto the embedding pool: it does not wait
// for requests in flight, so this holds mu for no longer than the store's own setter
// does. See installClassifier for why it runs before the store is pointed at the
// replacement.
func (o *Owner) retireClassifier(now llm.Embedder) {
	if o.classifier != nil {
		_ = o.classifier.Close()
	}
	o.classifier, _ = now.(io.Closer)
}

// retireChat is the same for the chat loop's client: the retired client's queued steps
// fail and are not sent, a step in flight on it finishes, and an Ask that snapshotted it
// gets a "client closed" error at its next step rather than a round trip to a backend
// the configuration no longer names.
func (o *Owner) retireChat(now llm.Client) {
	if o.chat != nil {
		_ = o.chat.Close()
	}
	o.chat, _ = now.(io.Closer)
}

// retireJudge is the same for the ranking judge. A nil judge (none configured, or one
// that would not build) retires the previous one and remembers nothing.
func (o *Owner) retireJudge(now io.Closer) {
	if o.judge != nil {
		_ = o.judge.Close()
	}
	o.judge = now
}

// judgeDescription names a configured judge for a message: its provider, and its model
// when one is named. Never its address or project — the address is the operator's file's,
// and a project is sent in a header and appears in no line the owner writes.
func judgeDescription(st State) string {
	if st.JudgeModel == "" {
		return st.JudgeProvider
	}
	return st.JudgeProvider + ", " + st.JudgeModel
}

// judgeKind names the mechanism judge_provider resolves to, because two providers a letter
// apart resolve to entirely different judges (open.md item DB): `gemini` is self-rerank — no
// ranking request, one chat generation per search — and `google` is the Cloud Ranking API — a
// dedicated ranking request, an OAuth credential, a bill. judge_provider alone does not say
// which an operator is reading; this does. Empty when no judge is configured, so the field is
// never misread as describing an installed judge.
func judgeKind(st State) string {
	if !st.JudgeConfigured {
		return ""
	}
	if llm.RanksWithOwnModels(st.JudgeProvider) {
		return "self-rerank"
	}
	return "ranking-service"
}

// vectorSweepInterval is how often the vector worker re-sweeps. It was written twice,
// identically, in the startup path and the reload hook.
//
// DERIVED from what the sweep is FOR, which is not keeping the index fresh — the write path
// embeds synchronously and the queue is drained as it fills. The sweep exists to pick up the
// files an embedder REFUSED while it was unhealthy, so the interval is a retry cadence
// against an endpoint that may be coming back, and its floor is the endpoint's own recovery:
// internal/config's defaultStartupProbeTimeout gives a declared-but-unreachable backend 90 s
// to appear at startup, so a sweep faster than that would re-ask an endpoint that has not
// had time to return. Five minutes is 3.3 times that floor, and its ceiling is the operator:
// five minutes is how long a file can be missing from search after the endpoint recovers,
// which is a wait a person notices once and not twice.
const vectorSweepInterval = 5 * time.Minute

// report says what is now in force. It is called on EVERY application, the first included,
// because state reported once at startup is state a reload can silently falsify — which is
// the line this package was written to replace.
func (o *Owner) report(st State) {
	o.log.Info("librarian configuration applied",
		slog.Uint64("generation", st.Generation),
		slog.Bool("librarian_configured", st.LibrarianConfigured),
		slog.Bool("judge_configured", st.JudgeConfigured),
		slog.String("judge_provider", st.JudgeProvider),
		slog.String("judge_kind", judgeKind(st)),
		slog.Bool("classifier_enabled", st.ClassifierEnabled),
		slog.Int("max_steps", st.MaxSteps),
		slog.String("model", st.Model),
		slog.Int("chat_in_flight", st.ChatInFlight),
		slog.Int("embed_in_flight", st.EmbedInFlight),
		slog.Int("rerank_in_flight", st.RerankInFlight),
		slog.Any("failures", st.Failures))
}

// Reload re-reads the configuration file and installs it, reporting what is now in force.
//
// It is the web UI's "Reload from config file" and it is the whole of that operation:
// which file, whether the backend answers, what a failure leaves in force, and the
// installing. cmd/shoka carries the message to it and the snapshot back.
//
// # The three outcomes
//
//   - The file will not load. Nothing is applied — there is no configuration to apply —
//     and the snapshot says so against what is still in force.
//   - The file has no chat backend. There is nothing to check, and the judge and the
//     classifier are installed from it anyway. Those capabilities are independent of the
//     chat tool everywhere else in the server, and this path used to be the one exception:
//     an edited rerank_url did not take on a chat-tool-off server until a restart.
//   - The file has a chat backend. One call decides whether the loop's client is replaced;
//     see keepLoop for what a failure leaves in force. The judge and the classifier are
//     installed either way.
//
// # The lock
//
// The check runs holding applyMu and NOT mu, so a hanging backend blocks the next reload
// and nothing else: MaxSteps, Status and Generation answer throughout. Only the install
// takes the write lock, and nothing under it makes a call.
func (o *Owner) Reload(ctx context.Context) libstatus.Snapshot {
	o.applyMu.Lock()
	defer o.applyMu.Unlock()
	return o.reload(ctx)
}

// SetBaseURL persists the web UI's base-URL override and applies the configuration with it
// in force.
//
// It is Reload with a write in front, deliberately and literally: this used to swap the
// client and the step budget and stop, leaving the loop's FINGERPRINT naming the previous
// endpoint — which is what the window derivation and the model identity are decided against
// — and the classifier's embedder still pointed at it. A setting changed in the UI and a
// setting changed in the file reach the same install because they are the same call.
func (o *Owner) SetBaseURL(ctx context.Context, baseURL string) libstatus.Snapshot {
	o.applyMu.Lock()
	defer o.applyMu.Unlock()
	if o.settings != nil {
		if err := o.settings.SetBaseURL(baseURL); err != nil {
			return o.record(llm.HealthResult{
				Kind:   llm.HealthMisconfigured,
				Detail: "failed to persist base URL: " + err.Error(),
			})
		}
	}
	return o.reload(ctx)
}

// reload is the body both write paths share. applyMu is held.
func (o *Owner) reload(ctx context.Context) libstatus.Snapshot {
	cfg, err := config.Load(o.configPath)
	if err != nil {
		return o.record(llm.HealthResult{
			Kind:   llm.HealthMisconfigured,
			Detail: "config reload failed: " + err.Error(),
		})
	}
	lc, active := o.chatBackend(cfg)
	if !active {
		st := o.apply(ctx, cfg, false)
		o.probeNonChatRoles(ctx, cfg, st)
		return o.record(llm.HealthResult{Detail: chatToolOffDetail(st)})
	}
	res := o.CheckBackend(ctx, lc)
	o.logRoleHealth("librarian", res, lc.Provider, lc.Model)
	st := o.apply(ctx, cfg, res.Kind == llm.HealthReady)
	o.probeNonChatRoles(ctx, cfg, st)
	if res.Kind == llm.HealthReady && len(st.Failures) > 0 {
		res = llm.HealthResult{Kind: llm.HealthMisconfigured, Detail: strings.Join(st.Failures, "; ")}
	}
	return o.record(res)
}

// probeNonChatRoles re-probes the embedding and ranking roles on every reload — a
// configuration that has just been applied is exactly when its reachability is in
// question (2026-09-12, every-role-is-probed) — independently of the chat role's own
// check above and of one another. Neither outcome changes what apply already installed:
// a probe here only records and reports (§2 of that directive). st is what apply just
// resolved, so an undeclared role is never asked.
func (o *Owner) probeNonChatRoles(ctx context.Context, cfg *config.Config, st State) {
	if st.ClassifierDeclared {
		ec := o.ResolveClassifier(cfg)
		res := o.CheckEmbedBackend(ctx, ec)
		o.recordEmbed(res)
		o.logRoleHealth("classifier", res, ec.Provider, ec.Model)
	} else {
		o.recordEmbed(llm.HealthResult{})
	}
	if st.JudgeConfigured {
		jc := o.ResolveJudge(cfg)
		res := o.CheckRankBackend(ctx, jc)
		o.recordRank(res)
		o.logRoleHealth("ranking judge", res, jc.Provider, jc.judgeModel())
	} else {
		o.recordRank(llm.HealthResult{})
	}
}

// logRoleHealth is the log line one role's probe writes, on start (seedRankStartupHealth)
// and on every reload (probeNonChatRoles) alike — so "what did the last probe find" is
// answerable from the log without opening the web UI, which is what 2026-09-12's
// every-role-is-probed directive found missing for the embedding and ranking roles.
func (o *Owner) logRoleHealth(role string, res llm.HealthResult, provider, model string) {
	if res.Kind == llm.HealthReady {
		o.log.Info(role+": ready", slog.String("provider", provider), slog.String("model", model))
		return
	}
	o.log.Warn(role+": not ready", slog.String("kind", string(res.Kind)),
		slog.String("provider", provider), slog.String("model", model), slog.String("detail", res.Detail))
}

// chatToolOffDetail is what the UI is told when the reloaded file has no chat backend. The
// operator asked for the file to be applied and it WAS applied; saying only "unconfigured"
// would read as "nothing happened", which is what this path used to do.
func chatToolOffDetail(st State) string {
	parts := []string{"the chat tool is off in the config file"}
	if st.JudgeConfigured {
		parts = append(parts, "the ranking judge was reconfigured ("+judgeDescription(st)+")")
	} else {
		parts = append(parts, "the ranking judge was removed")
	}
	if st.ClassifierEnabled {
		parts = append(parts, "the classifier was reconfigured ("+st.ClassifierModel+")")
	} else {
		parts = append(parts, "the classifier is off")
	}
	return strings.Join(parts, "; ")
}

// RefreshStatus re-runs the health check against the configuration in force and records
// the result. It makes no call when there is no chat backend to call.
func (o *Owner) RefreshStatus(ctx context.Context) libstatus.Snapshot {
	o.mu.RLock()
	lc, configured := o.inForce, o.at.LibrarianConfigured
	o.mu.RUnlock()
	if !configured {
		return o.Status()
	}
	return o.record(o.CheckBackend(ctx, lc))
}

// SeedStartupHealth records what is already known about the backend at the end of startup,
// without originating a call for a capability that has just been probed.
//
// A DECLARED capability has passed verifyDeclaredCapabilities before any listener is bound,
// so its result is recorded rather than asked for again. The legacy INFERRED case (a
// librarian block with no `enabled`) keeps its non-blocking probe, because fail-fast
// deliberately does not apply to it and a slow endpoint must never delay serving.
//
// It is here rather than in cmd/shoka because "is this backend usable, and how do we know"
// is the question this type answers. What is left at the call site is one call.
func (o *Owner) SeedStartupHealth(ctx context.Context, cfg *config.Config) {
	switch {
	case cfg.Librarian.LibrarianDeclared() && cfg.Librarian.LibrarianActive():
		o.RecordHealth(llm.HealthResult{Kind: llm.HealthReady})
	case cfg.Librarian.LibrarianInferred():
		go func() {
			snap := o.RefreshStatus(ctx)
			if snap.Kind == string(llm.HealthReady) {
				o.log.Info("librarian: ready",
					slog.String("provider", snap.Provider), slog.String("model", snap.Model))
				return
			}
			o.log.Warn("librarian: not ready",
				slog.String("kind", snap.Kind), slog.String("provider", snap.Provider),
				slog.String("model", snap.Model), slog.String("detail", snap.Detail))
		}()
	}
	o.seedEmbedStartupHealth(cfg)
	o.seedRankStartupHealth(ctx, cfg)
}

// seedEmbedStartupHealth records the embedding role's startup observation without
// originating a call of its own. A DECLARED classifier has already passed
// verifyDeclaredCapabilities's synchronous, blocking probe before any listener was bound
// (cmd/shoka/startup_probe.go, declaredProbes) — unlike the chat role, the classifier has
// no non-blocking "inferred" leniency, so reaching here at all means it was Ready.
func (o *Owner) seedEmbedStartupHealth(cfg *config.Config) {
	if !cfg.Librarian.Classifier.Enabled {
		o.recordEmbed(llm.HealthResult{})
		return
	}
	o.recordEmbed(llm.HealthResult{Kind: llm.HealthReady})
}

// seedRankStartupHealth probes the ranking role at startup. Unlike chat and the
// classifier it has no synchronous, blocking gate — verifyDeclaredCapabilities never
// named it, and §3 of 2026-09-12-every-role-is-probed keeps it that way: a server that
// will not start because a ranking service is unreachable is worse than one that says
// so. So this makes the one request itself, off the startup path, the same non-blocking
// shape the legacy INFERRED chat probe above already uses.
func (o *Owner) seedRankStartupHealth(ctx context.Context, cfg *config.Config) {
	if !cfg.Librarian.JudgeConfigured() {
		o.recordRank(llm.HealthResult{})
		return
	}
	jc := o.ResolveJudge(cfg)
	go func() {
		res := o.CheckRankBackend(ctx, jc)
		o.recordRank(res)
		o.logRoleHealth("ranking judge", res, jc.Provider, jc.judgeModel())
	}()
}

// RecordHealth stores a health result observed elsewhere — the startup capability probe, or
// a real ask_the_librarian call that succeeded or failed — against the configuration in
// force. It originates no call of its own.
func (o *Owner) RecordHealth(res llm.HealthResult) libstatus.Snapshot {
	return o.record(res)
}

// roleObservation is one role's last health check and when it was made, read together
// under one lock so a snapshot's classifier and ranking sections are never a torn pair of
// the two (2026-09-12, every-role-is-probed).
type roleObservation struct {
	res llm.HealthResult
	at  time.Time
}

// recordEmbed and recordRank store an observation of the embedding and ranking roles —
// the equivalent of record, above, for the two roles that are never the chat card's own
// Kind/Detail.
func (o *Owner) recordEmbed(res llm.HealthResult) {
	o.mu.Lock()
	o.embedHealth = res
	o.embedCheckedAt = time.Now()
	o.mu.Unlock()
}

func (o *Owner) recordRank(res llm.HealthResult) {
	o.mu.Lock()
	o.rankHealth = res
	o.rankCheckedAt = time.Now()
	o.mu.Unlock()
}

// record stores an observation and answers with the status it makes. The snapshot is built
// outside the lock: it reads the store for the classifier's live state, and the owner's
// lock is never held across another component's.
func (o *Owner) record(res llm.HealthResult) libstatus.Snapshot {
	o.mu.Lock()
	o.health = res
	o.checkedAt = time.Now()
	at, checked := o.at, o.checkedAt
	embed := roleObservation{o.embedHealth, o.embedCheckedAt}
	rank := roleObservation{o.rankHealth, o.rankCheckedAt}
	o.mu.Unlock()
	return o.snapshot(at, res, checked, embed, rank)
}

// Status is what the web UI's card shows: the configuration in force, the last health
// observation of it, and the classifier's live state. One source, so the card cannot
// describe a configuration nothing is running on.
func (o *Owner) Status() libstatus.Snapshot {
	o.mu.RLock()
	at, res, checked := o.at, o.health, o.checkedAt
	embed := roleObservation{o.embedHealth, o.embedCheckedAt}
	rank := roleObservation{o.rankHealth, o.rankCheckedAt}
	o.mu.RUnlock()
	return o.snapshot(at, res, checked, embed, rank)
}

// snapshot composes the view. An unobserved backend is "unknown" when one is configured and
// "unconfigured" when none is — the same two words libstatus.New used to seed, decided from
// the configuration rather than from a constructor's return.
func (o *Owner) snapshot(at State, res llm.HealthResult, checked time.Time, embed, rank roleObservation) libstatus.Snapshot {
	kind := string(res.Kind)
	if kind == "" {
		kind = "unknown"
		if !at.LibrarianConfigured {
			kind = "unconfigured"
		}
	}
	snap := libstatus.Snapshot{
		Configured: at.LibrarianConfigured,
		Provider:   at.Provider,
		Model:      at.Model,
		BaseURL:    at.BaseURL,
		Kind:       kind,
		Detail:     res.Detail,
		MaxSteps:   at.MaxSteps,
		Classifier: o.classifierStatus(embed),
		Ranking:    rankingStatus(at, rank),
	}
	if !checked.IsZero() {
		snap.CheckedAt = checked.UTC().Format(time.RFC3339)
	}
	return snap
}

// classifierStatus reads the LIVE vector config from the store — the one the vector worker
// is actually embedding with — rather than the configuration that was last asked for. The
// panel can then never claim an endpoint the server is not using. embed is the embedding
// role's own last probe, read under the same lock as everything else in the snapshot it
// joins (2026-09-12, every-role-is-probed) — it is not read from the store, which holds no
// health of its own.
func (o *Owner) classifierStatus(embed roleObservation) *libstatus.ClassifierStatus {
	if o.store == nil {
		return nil
	}
	vs := o.store.VectorStatus()
	if !vs.Configured {
		return &libstatus.ClassifierStatus{Enabled: false}
	}
	cs := &libstatus.ClassifierStatus{
		Enabled:      true,
		Provider:     vs.Provider,
		Model:        vs.Model,
		BaseURL:      vs.BaseURL,
		ProjectCount: o.store.VectorProjectCount(),
		Kind:         string(embed.res.Kind),
	}
	if embed.res.Kind != "" && embed.res.Kind != llm.HealthReady {
		cs.Error = embed.res.Detail
	}
	if !embed.at.IsZero() {
		cs.CheckedAt = embed.at.UTC().Format(time.RFC3339)
	}
	return cs
}

// rankingStatus is the ranking judge's own view, on the same terms as classifierStatus's
// Enabled: Configured is false for no judge, and Kind/Detail/CheckedAt are only ever set
// beside Configured:true — a judge that is not there was never asked.
func rankingStatus(at State, rank roleObservation) *libstatus.RankingStatus {
	if !at.JudgeConfigured {
		return &libstatus.RankingStatus{Configured: false}
	}
	rs := &libstatus.RankingStatus{
		Configured: true,
		Provider:   at.JudgeProvider,
		Model:      at.JudgeModel,
		Kind:       string(rank.res.Kind),
		Detail:     rank.res.Detail,
	}
	if !rank.at.IsZero() {
		rs.CheckedAt = rank.at.UTC().Format(time.RFC3339)
	}
	return rs
}

// SetMaxSteps persists the web UI's step-budget override and installs it.
//
// It does not re-read the config file: the budget is the one librarian setting that
// determines nothing else — no client, no window, no judge, no embedder — so applying it
// is one call, and applying the whole configuration for it would re-derive a window and
// re-check a backend for a number the loop already has a setter for.
func (o *Owner) SetMaxSteps(n int) libstatus.Snapshot {
	o.mu.Lock()
	var err error
	if o.settings != nil {
		err = o.settings.SetMaxSteps(n)
	}
	if o.lib != nil {
		o.lib.SetMaxSteps(n)
	}
	o.at.MaxSteps = n
	o.inForce.MaxSteps = n
	at, res, checked := o.at, o.health, o.checkedAt
	embed := roleObservation{o.embedHealth, o.embedCheckedAt}
	rank := roleObservation{o.rankHealth, o.rankCheckedAt}
	o.mu.Unlock()

	if err != nil {
		o.log.Error("librarian step budget: installed but not persisted",
			slog.Int("max_steps", n), slog.String("error", err.Error()))
	}
	o.log.Info("librarian configuration applied",
		slog.Uint64("generation", at.Generation),
		slog.Int("max_steps", n))
	return o.snapshot(at, res, checked, embed, rank)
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
