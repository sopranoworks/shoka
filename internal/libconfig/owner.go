// Package libconfig owns the librarian's configuration and the work of applying it.
//
// # What it owns
//
// ask_the_librarian is semantic search, so what a librarian configuration determines is the
// search's two model-backed stages: the embedding role's embedder and vector index, and the ranking
// judge. (It also determined a chat model's client, step budget and context window until the
// tool stopped composing answers; the chat block is read now only for the writer of a chat-wire
// judge.) Before this package those were resolved in three places and installed from four, and
// no two of them installed the same set; "the web UI's saved value wins over the file's" was
// written out three times in three different words.
//
// # It holds the doing, not only the state
//
// The construction is here. `llm.NewEmbedder` and `llm.NewRanker` (and `llm.NewClient`, for the
// chat-wire judge's writer) are called in this file and nowhere else outside the benchmark
// harness, and `internal/archlint`'s Anchor-7 rules say so over every non-test file in the
// module. What crosses the boundary is a DESTINATION - which store - never a piece.
//
// # It decides whether a configuration is usable, too
//
//   - WHICH configuration. The owner reads its own file. `Reload` is the web UI's write path
//     and is here; cmd/shoka carries a message to it and a snapshot back.
//   - WHETHER a role is usable. The probes are called here and nowhere else, and each role's
//     last observation is a field here, not a second holder.
//
// # What it is not
//
// It is not a handle-holder. It hands out no embedder and no judge for a caller to nil-check;
// what leaves it is State and libstatus.Snapshot, which are descriptions - strings, numbers and
// booleans that a status card and a log line are made of, and that nothing can act on except by
// asking the Owner to change the configuration.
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
	// LibrarianConfigured is whether ask_the_librarian is wanted: `librarian.enabled`, or the
	// legacy presence of the block. It is read from the configuration, never from whether
	// anything is built - the tool is semantic search and needs no backend of its own.
	LibrarianConfigured bool
	// JudgeConfigured is whether the ranking has a judge: a rerank_provider named, or a
	// rerank_url for the default one. Neither is no judge — absent, not broken — and
	// this is that question answered once, here, instead of at each caller that happens
	// to hold the pointer. JudgeProvider and JudgeModel describe it; a provider whose
	// keys the constructor refused is configured AND in Failures, and no judge is
	// installed.
	JudgeConfigured bool
	JudgeProvider   string
	JudgeModel      string
	// EmbeddingEnabled is whether the vector index has an embedder: switched on AND
	// built. It is what the search path cares about, where "off" and "broken" mean the
	// same thing — no semantic retrieval.
	EmbeddingEnabled bool
	// EmbeddingDeclared is whether the configuration asks for one at all. It exists
	// because one consumer must tell "off" from "broken": an operator alerting on the
	// subsystem-health metric needs a capability that is switched off to read as
	// `disabled` and a capability whose embedder would not build to read as
	// `misconfigured`. Reading it from the config was that consumer's last reason to
	// hold one.
	EmbeddingDeclared bool
	EmbeddingModel    string
	// Failures are what the configuration determined and the owner could not put in
	// force - a judge or an embedder that would not build - carried as text so the report is a description too. An
	// application with failures still happened: the destinations it could reach were
	// updated, and the generation rose.
	Failures []string

	// ChatInFlight, EmbedInFlight and RerankInFlight are the three request pools'
	// RESOLVED bounds (item CL) - what inFlightOr actually returned, read from the
	// operator's own key when it named one and from the argued default otherwise. The chat pool
	// is the one a chat-wire judge's writer queues on; zero for a pool this configuration never
	// resolves (no chat-wire judge, no judge, no embedding).
	ChatInFlight   int
	EmbedInFlight  int
	RerankInFlight int
}

// Owner holds the librarian's configuration, the implementation of applying it, and the
// last observation of whether the backend it names is usable.
//
// Its data is private. What is exported is what a caller needs done — Apply, Reload,
// RefreshStatus, SeedStartupHealth — and what a caller needs told: State, Status, and the questions
// asked often enough to deserve their own name.
type Owner struct {
	// configPath is the file the owner re-reads on a reload. It is the authoritative
	// YAML the operator edits; Shoka never writes it.
	configPath string

	// The destination: which store. Concrete, because "which store" is all that has to cross:
	// an interface here would be a seam whose only purpose is substitution. It is never
	// handed out.
	store *storage.FSGitStorage
	log   *slog.Logger

	// applyMu serializes reading the file and installing it, so two reloads cannot
	// interleave their halves and install a mixture. No network call is made under it: the
	// probes run after it is released, and what a probe finds is recorded only if the
	// configuration it asked about is still the one in force.
	// lock-scope: store, held by TestAReloadIsAnsweredWhileTheProbeBeforeItIsHeld
	applyMu sync.Mutex

	// mu covers `at`, `inForce` and the health observation, AND the installation, so a
	// reader never sees a configuration that is half installed. It is held across the
	// destinations' own setters deliberately: each has a lock of its own, so a search in
	// flight sees the old judge or the new one and never a torn pair, but only holding
	// it here makes "the generation rose" mean "every destination was reached". Nothing
	// that makes a network call is ever done under it.
	// lock-scope: store, memory
	mu sync.RWMutex
	at State
	// cfg is the parsed configuration in force, kept so a refresh can re-probe the roles
	// without a caller deriving one. It never leaves.
	cfg *config.Config
	// detail is the sentence the last operation left for the card: what a reload applied, or
	// why it could not.
	detail string
	// embedHealth and rankHealth are the embedding and ranking roles' own last
	// observations: two roles, two probes, two independent observations (2026-09-12,
	// every-role-is-probed). A probe here only records and reports; it never gates an install.
	embedHealth    llm.HealthResult
	embedCheckedAt time.Time
	rankHealth     llm.HealthResult
	rankCheckedAt  time.Time

	// embedding and judge are the clients currently installed, kept so that the next
	// installation can RETIRE each. The constructors return doors onto the process's pools
	// (pkg/librarian/llm/pool.go); closing a door fails what that client still had queued,
	// sends nothing more through it, and lets what was in flight finish - so a reload never
	// has the old client's backlog and the new client's requests at the endpoint together.
	// Under mu, like the installation they belong to.
	embedding io.Closer
	judge     io.Closer
}

// New builds the owner over the file it reads and the things a configuration is applied to.
// Nothing is installed until Apply or Reload is called.
func New(configPath string, store *storage.FSGitStorage, log *slog.Logger) *Owner {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Owner{configPath: configPath, store: store, log: log}
}

// Resolve is the CHAT configuration cfg's librarian block resolves to. It installs nothing and
// changes nothing.
//
// The chat model has one consumer left: the writer of a chat-wire judge (a `rerank_provider` of
// anthropic, openai or gemini), which falls back per key to this block's address and model. It is
// resolved here, once, so the writer and the startup probe say the same thing.
func (o *Owner) Resolve(cfg *config.Config) llm.LLMConfig {
	return llm.LLMConfig{
		Provider:       cfg.Librarian.Provider,
		BaseURL:        cfg.Librarian.BaseURL,
		Model:          cfg.Librarian.Model,
		Temperature:    cfg.Librarian.Temperature,
		RequestTimeout: cfg.Librarian.RequestTimeout.Std(),
		InFlight:       inFlightOr(cfg.Librarian.InFlight, llm.DefaultChatInFlight),
	}
}

// ResolveEmbedding is the embedding configuration cfg's embedding block would install.
//
// The embedding role inherits the librarian's provider and base URL when it names none of its
// own. That inheritance was written twice — here and in the startup capability probe — and
// the two spellings disagreed about nothing only by luck.
//
// It inherits the RESOLVED base URL, so the chat address reaches the embedder the same way on
// both paths. It was written for the web UI's endpoint override (since removed with the
// settings control, 2026-10): startup used to fold the override into cfg before anything read
// it and a reload did not, so an embedder inherited the UI's endpoint when the process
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
func (o *Owner) ResolveEmbedding(cfg *config.Config) llm.LLMConfig {
	cc := cfg.Librarian.Embedding
	return llm.LLMConfig{
		Provider: cc.ResolvedProvider(cfg.Librarian.Provider),
		BaseURL:  cc.ResolvedBaseURL(o.Resolve(cfg).BaseURL),
		Model:    cc.EmbeddingModel,
		InFlight: inFlightOr(cc.InFlight, llm.DefaultEmbedInFlight),
	}
}

// JudgeConfig is what the ranking role's block resolves to: the provider, and what the
// provider is built with — the address, the model, the project, the passage bound, the
// in-flight count and the request ceiling — resolved the way ResolveEmbedding resolves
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

// CheckEmbedBackend asks whether the embedding role's embedding endpoint answers. It records nothing.
func (o *Owner) CheckEmbedBackend(ctx context.Context, lc llm.LLMConfig) llm.HealthResult {
	return llm.CheckEmbedHealth(ctx, lc)
}

// CheckRankBackend asks whether the ranking role answers: a ranking SERVICE's own smallest
// request for a RANKING WIRE, or the chat probe against the judge's own resolved WRITER
// configuration for a CHAT wire (RanksWithOwnModels). It records nothing.
func (o *Owner) CheckRankBackend(ctx context.Context, jc JudgeConfig) llm.HealthResult {
	if llm.RanksWithOwnModels(jc.Provider) {
		return llm.CheckHealth(ctx, jc.Writer)
	}
	return llm.CheckRankHealth(ctx, jc.llmConfig())
}

// Apply installs everything cfg's librarian block determines, and is the only way in.
//
// The ranking judge; the embedding role's embedder and vector index. A caller cannot install a subset,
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
	return o.apply(ctx, cfg)
}

// apply installs the embedding role and the judge and records what is in force. It never fails: a
// judge or an embedder that cannot be built from an otherwise valid configuration is recorded in
// State.Failures and the rest is still installed.
func (o *Owner) apply(ctx context.Context, cfg *config.Config) State {
	o.mu.Lock()
	defer o.mu.Unlock()

	next := o.resolved(cfg)
	// The embedding role is installed BEFORE the judge, and the order is load-bearing: a chat-wire
	// judge ranks by the cosine between its hypothetical answer and the vectors the index
	// measured, so it is handed THE EMBEDDER THE INDEX IS BUILT WITH - a cosine between two
	// models' vectors is not a number. Both are rebuilt on every apply, so the judge never holds a
	// retired door.
	emb := o.installEmbedding(ctx, cfg, &next)
	o.installJudge(cfg, emb, &next)
	o.at = next
	o.cfg = cfg
	o.report(next)
	return next
}

// resolved is what the next state will SAY, read from the configuration alone. It installs
// nothing, and every question the owner answers is settled here rather than inferred later
// from what a constructor returned.
func (o *Owner) resolved(cfg *config.Config) State {
	next := State{
		Generation:          o.at.Generation + 1,
		LibrarianConfigured: cfg.Librarian.LibrarianActive(),
		JudgeConfigured:     cfg.Librarian.JudgeConfigured(),
		JudgeProvider:       cfg.Librarian.ResolvedRerankProvider(),
		JudgeModel:          strings.TrimSpace(cfg.Librarian.RerankModel),
		EmbeddingDeclared:   cfg.Librarian.Embedding.Enabled,
	}
	if next.JudgeConfigured && llm.RanksWithOwnModels(next.JudgeProvider) {
		// The writer of a chat-wire judge queues on the chat pool: the resolved bound, not the
		// source's default (item CL).
		next.ChatInFlight = o.Resolve(cfg).InFlight
	}
	return next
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
		o.retireJudge(nil)
		return
	}
	jc := o.ResolveJudge(cfg)
	judge, retire, err := buildJudge(jc, emb)
	if err != nil {
		next.Failures = append(next.Failures, "ranking judge: "+err.Error())
		o.store.SetRerankJudge(nil)
		o.retireJudge(nil)
		return
	}
	next.JudgeModel = jc.judgeModel()
	next.RerankInFlight = jc.InFlight
	o.store.SetRerankJudge(judge)
	o.retireJudge(retire)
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
// candidates are, out of two tools: a writer over the chat client, and the embedding role's
// embedder.
//
// A judge that cannot be built is an error here, before anything is installed, exactly as
// a client that will not build is: the previous judge does not stay in force describing a
// configuration that is gone.
func buildJudge(jc JudgeConfig, emb llm.Embedder) (search.Judge, io.Closer, error) {
	if !llm.RanksWithOwnModels(jc.Provider) {
		ranker, err := llm.NewRanker(jc.llmConfig())
		if err != nil {
			return nil, nil, err
		}
		judge := search.Sending(ranker)
		closer, _ := judge.(io.Closer)
		return judge, closer, nil
	}
	if emb == nil {
		// Load-time validation refuses this arm without an enabled embedding
		// (internal/config, validateRerank), so this is the embedder that was
		// declared and would not build — a failure already in Failures, said again
		// here because the judge cannot stand without it.
		return nil, nil, fmt.Errorf("provider %q needs the embedding role's embedder, which is not installed", jc.Provider)
	}
	writer, err := llm.NewClient(jc.Writer)
	if err != nil {
		return nil, nil, fmt.Errorf("the writer of the hypothetical answer: %w", err)
	}
	judge, err := search.Hypothetical(chatWriter{to: writer}, emb)
	if err != nil {
		if c, ok := writer.(io.Closer); ok {
			_ = c.Close()
		}
		return nil, nil, err
	}
	// The writer is what this judge owns and what a reload must retire — a chat request
	// still queued through it then fails without being sent. The embedder is the
	// embedding's and is retired by retireEmbedding; retiring it here would close a
	// door the vector worker is still using.
	closer, _ := writer.(io.Closer)
	return judge, closer, nil
}

// installEmbedding builds the embedding role's embedder and installs the vector index it
// feeds, or deactivates it. A disabled embedding and an embedder that could not be built
// end in the same place, because they mean the same thing to everything downstream.
func (o *Owner) installEmbedding(ctx context.Context, cfg *config.Config, next *State) llm.Embedder {
	if o.store == nil {
		return nil
	}
	cc := cfg.Librarian.Embedding
	if !cc.Enabled {
		o.store.SetVectorConfig(nil)
		o.retireEmbedding(nil)
		return nil
	}
	ec := o.ResolveEmbedding(cfg)
	emb, err := llm.NewEmbedder(ec)
	if err != nil {
		next.Failures = append(next.Failures, "embedding backend: "+err.Error())
		o.store.SetVectorConfig(nil)
		o.retireEmbedding(nil)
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
	o.retireEmbedding(emb)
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
	next.EmbeddingEnabled = true
	next.EmbeddingModel = ec.Model
	next.EmbedInFlight = ec.InFlight
	// Returned so the judge can be handed it: the `self` judge scores against the
	// vectors THIS embedder produced, and there is no second way to reach the one the
	// index is built with.
	return emb
}

// retireEmbedding closes the embedder the store was using and remembers the one it uses
// now, which may be nil. Close retires a door onto the embedding pool: it does not wait
// for requests in flight, so this holds mu for no longer than the store's own setter
// does. See installEmbedding for why it runs before the store is pointed at the
// replacement.
func (o *Owner) retireEmbedding(now llm.Embedder) {
	if o.embedding != nil {
		_ = o.embedding.Close()
	}
	o.embedding, _ = now.(io.Closer)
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
		slog.Bool("ask_the_librarian", st.LibrarianConfigured),
		slog.Bool("judge_configured", st.JudgeConfigured),
		slog.String("judge_provider", st.JudgeProvider),
		slog.String("judge_kind", judgeKind(st)),
		slog.Bool("embedding_enabled", st.EmbeddingEnabled),
		slog.Int("chat_in_flight", st.ChatInFlight),
		slog.Int("embed_in_flight", st.EmbedInFlight),
		slog.Int("rerank_in_flight", st.RerankInFlight),
		slog.Any("failures", st.Failures))
}

// Reload re-reads the configuration file and installs it, reporting what is now in force.
//
// It is the web UI's "Reload from config file" and it is the whole of that operation: which
// file, what a failure leaves in force, and the installing. cmd/shoka carries the message to it
// and the snapshot back.
//
// # The two outcomes
//
//   - The file will not load. Nothing is applied - there is no configuration to apply - and
//     the snapshot says so against what is still in force.
//   - The file loads. The embedding role and the judge are installed from it and the two roles are
//     probed, once each, independently of one another.
//
// # The lock
//
// The probes run holding neither applyMu nor mu, so a backend that does not answer holds up
// the reload that asks it and nothing else: another reload installs, and Status and Generation
// answer throughout. Only the install takes the write lock, and nothing under it makes a call.
func (o *Owner) Reload(ctx context.Context) libstatus.Snapshot {
	cfg, st, failed := o.reload(ctx)
	if failed != nil {
		return *failed
	}
	o.probeRoles(ctx, cfg, st)
	return o.Status()
}

// reload reads the file and installs it, or answers why it could not.
func (o *Owner) reload(ctx context.Context) (*config.Config, State, *libstatus.Snapshot) {
	o.applyMu.Lock()
	defer o.applyMu.Unlock()
	cfg, err := config.Load(o.configPath)
	if err != nil {
		snap := o.record("config reload failed: " + err.Error())
		return nil, State{}, &snap
	}
	st := o.apply(ctx, cfg)
	o.record(reloadDetail(st))
	return cfg, st, nil
}

// probeRoles re-probes the embedding and ranking roles on every reload - a configuration that
// has just been applied is exactly when its reachability is in question (2026-09-12,
// every-role-is-probed) - independently of one another. Neither outcome changes what apply
// already installed: a probe here only records and reports. st is what apply just resolved, so
// an undeclared role is never asked.
func (o *Owner) probeRoles(ctx context.Context, cfg *config.Config, st State) {
	if st.EmbeddingDeclared {
		ec := o.ResolveEmbedding(cfg)
		res := o.CheckEmbedBackend(ctx, ec)
		o.recordEmbed(st.Generation, res)
		o.logRoleHealth("embedding", res, ec.Provider, ec.Model)
	} else {
		o.recordEmbed(st.Generation, llm.HealthResult{})
	}
	if st.JudgeConfigured {
		jc := o.ResolveJudge(cfg)
		res := o.CheckRankBackend(ctx, jc)
		o.recordRank(st.Generation, res)
		o.logRoleHealth("ranking judge", res, jc.Provider, jc.judgeModel())
	} else {
		o.recordRank(st.Generation, llm.HealthResult{})
	}
}

// logRoleHealth is the log line one role's probe writes, on start (seedRankStartupHealth)
// and on every reload (probeRoles) alike — so "what did the last probe find" is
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

// reloadDetail is what the UI is told after a reload. The operator asked for the file to be
// applied and it WAS applied; saying nothing would read as "nothing happened".
func reloadDetail(st State) string {
	var parts []string
	if st.LibrarianConfigured {
		parts = append(parts, "ask_the_librarian is on")
	} else {
		parts = append(parts, "ask_the_librarian is off in the config file (the tool is registered at startup; changing it takes a restart)")
	}
	if st.JudgeConfigured {
		parts = append(parts, "the ranking judge was reconfigured ("+judgeDescription(st)+")")
	} else {
		parts = append(parts, "the ranking judge was removed")
	}
	if st.EmbeddingEnabled {
		parts = append(parts, "the embedding role was reconfigured ("+st.EmbeddingModel+")")
	} else {
		parts = append(parts, "the embedding role is off")
	}
	return strings.Join(parts, "; ")
}

// RefreshStatus re-probes the embedding and ranking roles against the configuration in force
// and records the result. It makes no call for a role that is not configured.
func (o *Owner) RefreshStatus(ctx context.Context) libstatus.Snapshot {
	o.mu.RLock()
	cfg, st := o.cfg, o.at
	o.mu.RUnlock()
	if cfg == nil {
		return o.Status()
	}
	o.probeRoles(ctx, cfg, st)
	return o.Status()
}

// SeedStartupHealth records what is already known about the roles at the end of startup,
// without originating a call for a capability that has just been probed.
//
// A DECLARED embedding has passed verifyDeclaredCapabilities before any listener is bound, so
// its result is recorded rather than asked for again. The ranking role has no synchronous gate
// and is probed here, off the startup path.
func (o *Owner) SeedStartupHealth(ctx context.Context, cfg *config.Config) {
	o.seedEmbedStartupHealth(cfg)
	o.seedRankStartupHealth(ctx, cfg)
}

// seedEmbedStartupHealth records the embedding role's startup observation without
// originating a call of its own. A DECLARED embedding has already passed
// verifyDeclaredCapabilities's synchronous, blocking probe before any listener was bound
// (cmd/shoka/startup_probe.go, declaredProbes) — unlike the chat role, the embedding role has
// no non-blocking "inferred" leniency, so reaching here at all means it was Ready.
func (o *Owner) seedEmbedStartupHealth(cfg *config.Config) {
	if !cfg.Librarian.Embedding.Enabled {
		o.recordEmbed(o.Generation(), llm.HealthResult{})
		return
	}
	o.recordEmbed(o.Generation(), llm.HealthResult{Kind: llm.HealthReady})
}

// seedRankStartupHealth probes the ranking role at startup. Unlike chat and the
// embedding it has no synchronous, blocking gate — verifyDeclaredCapabilities never
// named it, and §3 of 2026-09-12-every-role-is-probed keeps it that way: a server that
// will not start because a ranking service is unreachable is worse than one that says
// so. So this makes the one request itself, off the startup path, the same non-blocking
// shape the legacy INFERRED chat probe above already uses.
func (o *Owner) seedRankStartupHealth(ctx context.Context, cfg *config.Config) {
	at := o.Generation()
	if !cfg.Librarian.JudgeConfigured() {
		o.recordRank(at, llm.HealthResult{})
		return
	}
	jc := o.ResolveJudge(cfg)
	// pass: held by TestAReloadIsAnsweredWhileTheProbeBeforeItIsHeld
	go func() {
		res := o.CheckRankBackend(ctx, jc)
		o.recordRank(at, res)
		o.logRoleHealth("ranking judge", res, jc.Provider, jc.judgeModel())
	}()
}

// roleObservation is one role's last health check and when it was made, read together
// under one lock so a snapshot's embedding and ranking sections are never a torn pair of
// the two (2026-09-12, every-role-is-probed).
type roleObservation struct {
	res llm.HealthResult
	at  time.Time
}

// recordEmbed and recordRank store an observation of the embedding and ranking roles —
// the equivalent of record, above, for the two roles that are never the chat card's own
// Kind/Detail. An observation is of the configuration of one
// generation, and is dropped if another has been installed since it was asked for.
func (o *Owner) recordEmbed(generation uint64, res llm.HealthResult) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.at.Generation != generation {
		return
	}
	o.embedHealth = res
	o.embedCheckedAt = time.Now()
}

func (o *Owner) recordRank(generation uint64, res llm.HealthResult) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.at.Generation != generation {
		return
	}
	o.rankHealth = res
	o.rankCheckedAt = time.Now()
}

// record stores the sentence the last operation leaves for the card and answers with the status
// it makes. The snapshot is built outside the lock: it reads the store for the embedding role's live
// state, and the owner's lock is never held across another component's.
func (o *Owner) record(detail string) libstatus.Snapshot {
	o.mu.Lock()
	o.detail = detail
	at := o.at
	embed := roleObservation{o.embedHealth, o.embedCheckedAt}
	rank := roleObservation{o.rankHealth, o.rankCheckedAt}
	o.mu.Unlock()
	return o.snapshot(at, detail, embed, rank)
}

// Status is what the web UI's card shows: the configuration in force, the last observation of
// each role, and the embedding role's live state. One source, so the card cannot describe a
// configuration nothing is running on.
func (o *Owner) Status() libstatus.Snapshot {
	o.mu.RLock()
	at, detail := o.at, o.detail
	embed := roleObservation{o.embedHealth, o.embedCheckedAt}
	rank := roleObservation{o.rankHealth, o.rankCheckedAt}
	o.mu.RUnlock()
	return o.snapshot(at, detail, embed, rank)
}

// snapshot composes the view.
func (o *Owner) snapshot(at State, detail string, embed, rank roleObservation) libstatus.Snapshot {
	return libstatus.Snapshot{
		Configured: at.LibrarianConfigured,
		Detail:     detail,
		Embedding:  o.embeddingStatus(embed),
		Ranking:    rankingStatus(at, rank),
	}
}

// embeddingStatus reads the LIVE vector config from the store — the one the vector worker
// is actually embedding with — rather than the configuration that was last asked for. The
// panel can then never claim an endpoint the server is not using. embed is the embedding
// role's own last probe, read under the same lock as everything else in the snapshot it
// joins (2026-09-12, every-role-is-probed) — it is not read from the store, which holds no
// health of its own.
func (o *Owner) embeddingStatus(embed roleObservation) *libstatus.EmbeddingStatus {
	if o.store == nil {
		return nil
	}
	vs := o.store.VectorStatus()
	if !vs.Configured {
		return &libstatus.EmbeddingStatus{Enabled: false}
	}
	cs := &libstatus.EmbeddingStatus{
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

// rankingStatus is the ranking judge's own view, on the same terms as embeddingStatus's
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

// State is what is in force now.
func (o *Owner) State() State {
	o.mu.RLock()
	defer o.mu.RUnlock()
	return o.at
}

// JudgeConfigured answers "is a judge configured" — the question that used to be answered
// by whoever happened to hold the pointer.
func (o *Owner) JudgeConfigured() bool { return o.State().JudgeConfigured }

// Generation is how many configurations have been installed. It answers "did the reload
// take": ask before, ask after, compare.
func (o *Owner) Generation() uint64 { return o.State().Generation }
