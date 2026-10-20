// Package libbench is the librarian configuration-matrix bench: it runs the same
// corpus/question set through the real pkg/librarian.Ask path across a matrix of
// backend configurations and reports comparable per-configuration outcomes, so
// regressions and trade-offs are visible side by side (design report §2-§3).
//
// It is the ONE shared runner behind the librarian's harnesses: RunTrial is the
// extracted trial body that the mandatory live gate, the synthesis repro, and the
// MMLU gate tests all call, and that cmd/librarian-bench sweeps across a matrix.
// The bench's own logic (config expansion, grading, reporting, diff) is covered by
// hermetic tests with no backend; the real multi-config run is a standalone,
// ack-gated command.
package libbench

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/livecfg"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
)

// Config is one matrix CELL and the baseline/diff key. Every field that can change
// the outcome is here, so a config change can never masquerade as a regression
// (the confound guard, design §1b). EffectiveCtx is measured (probed), not set.
type Config struct {
	Name       string `yaml:"name" json:"name"`
	Provider   string `yaml:"provider" json:"provider"`
	BaseURL    string `yaml:"base_url" json:"base_url"`
	Model      string `yaml:"model" json:"model"`
	EmbedModel string `yaml:"embed_model" json:"embed_model"`
	// EmbedInputTokens states the embedding endpoint's input limit for this run instead
	// of letting the store's ladder derive it (storage.VectorIndexConfig.MaxInputTokens,
	// rung 1 — the operator's own answer). In TOKENS, spent at the ceiling: a token spans
	// at least one byte, so it chunks at that many bytes.
	//
	// Zero, the default, changes nothing: the ladder asks the endpoint as it always has.
	// It exists for a fixture whose claim depends on how its corpus is CUT — a pin that
	// needs one chunk per document cannot leave that to a fallback that moves.
	EmbedInputTokens int     `yaml:"embed_input_tokens" json:"embed_input_tokens"`
	MaxSteps         int     `yaml:"max_steps" json:"max_steps"`
	Temperature      float64 `yaml:"temperature" json:"temperature"`
	SystemSuffix     string  `yaml:"system_suffix" json:"system_suffix"`
	Vector           bool    `yaml:"vector" json:"vector"`
	// RerankURL addresses a dedicated cross-encoder rerank endpoint. Empty — the
	// default — means no cross-encoder, and the trial is exactly the trial that ran
	// before this field existed.
	// NotFoundOff turns the search-exhaustion detector OFF for a trial, restoring the
	// pre-2026-08-05 behaviour in which an unanswerable question runs its steps out. It
	// exists so the detector can be measured BY REMOVAL: it is on by default in production,
	// and a mechanism nobody can switch off is a mechanism nobody can price.
	NotFoundOff bool `yaml:"not_found_off" json:"not_found_off"`

	RerankURL   string `yaml:"rerank_url" json:"rerank_url"`
	RerankModel string `yaml:"rerank_model" json:"rerank_model"`
	// RerankProvider names the ranking wire a trial's judge speaks — one of
	// llm.RankProviders' four ranking shapes or one of llm.RankChatWires' three chat
	// shapes, agreed with internal/config's own `librarian.rerank_provider` key
	// (TestLivecfgAgreesWithTheServersRerankKeys). Empty — the default — resolves to
	// `systemone`, matching config.LLMConfig.ResolvedRerankProvider (2026-10-19), so an
	// arm that names a /v1/rerank server says `crossencoder` (open.md item CV).
	RerankProvider string `yaml:"rerank_provider" json:"rerank_provider,omitempty"`
	// RerankProject is the ranking service's project, sent for providers that need one
	// (google). Inert for every other provider, the same as the server's own key.
	RerankProject string `yaml:"rerank_project" json:"rerank_project,omitempty"`
	// CrossEncoder is the ranker the CROSS-ENCODER rows and diagnostics ask — the ones whose
	// subject is a /v1/rerank server — beside the entry's own rerank_* keys, which name the
	// ranker the product ships and which every other row ranks with (2026-10-19). It is the
	// same three keys in the product's own spelling, not a second way of configuring a
	// backend; empty is a deployment that has no cross-encoder to ask.
	CrossEncoder Ranker `yaml:"cross_encoder" json:"cross_encoder,omitempty"`
	// RequestTimeout is the CEILING on one model round-trip, the same one the server
	// applies from librarian.request_timeout. Zero — the default — is no ceiling,
	// which is what an offline or sweep trial wants and what every trial had until
	// 2026-08-26. A GATE sets it from the deployment's own config file: a generation
	// the server would have cut off is not an answer the deployment can deliver, so
	// grading one is grading something that does not ship.
	RequestTimeout time.Duration `yaml:"request_timeout" json:"request_timeout"`
	EffectiveCtx   int           `yaml:"-" json:"effective_ctx"` // probed per config, not set in YAML

	// CanonicalizeState displaces the chat backend's KV-prefix cache before every ask,
	// so each ask is evaluated from the same canonical state instead of whatever state
	// the preceding requests left. Measured 2026-08-10: a byte-identical request returns
	// DIFFERENT completions at temperature 0 depending on the cached-prefix length its
	// prompt was evaluated under (each variant stable while the state is unchanged), so
	// two runs are comparable only if their evaluation states match. Costs four short
	// generations (~10s) per ask; off by default because a single-arm run does not need
	// it — it exists for comparisons.
	CanonicalizeState bool `yaml:"canonicalize_state" json:"canonicalize_state"`

	// Question fixes the phrasing this trial asks, instead of drawing one from the
	// case's family (question.go, `principles/gate-test-acceptance.md` §9).
	//
	// Empty — the default — DRAWS, which is what a quality measurement wants: a gate
	// that always asks the one string written beside the corpus is a gate the string
	// can be tuned to. A caller sets this when the phrasing is the subject rather than
	// the instrument: the moved wiring gates iterate the whole family and set it once
	// per member, so each of their runs is deterministic and none of them rests on a
	// single phrasing.
	Question string `yaml:"question" json:"question,omitempty"`

	// QuestionSeed is the seed the draw uses. Zero draws one at runtime (from the
	// clock, or from SHOKA_BENCH_QUESTION_SEED when an operator names one to repeat a
	// run) and RECORDS it on the trial, so a result says what it asked and can be
	// replayed. It is never written into a source file.
	QuestionSeed uint64 `yaml:"question_seed" json:"question_seed,omitempty"`
}

// Tier groups cases by cost so an operator can select a subset.
type Tier string

const (
	TierSmoke     Tier = "smoke"     // tiny in-repo corpus, fast, no network
	TierSynthesis Tier = "synthesis" // several substantial synthetic docs, no network
	TierMMLU      Tier = "mmlu"      // HuggingFace-downloaded haystack, slow
)

// Grade is one trial's deterministic verdict: a rubric of boolean sub-checks
// (Details), a headline Correct, and a Score in [0,1]. No LLM-judge (design §2.4).
type Grade struct {
	Score   float64         `json:"score"`
	Correct bool            `json:"correct"`
	Details map[string]bool `json:"details"`
}

// CorpusWriter is how a Case writes its corpus files into the trial's temp store.
type CorpusWriter interface {
	Write(path, content string) error
	Count() int
}

// Case is one trial: it builds a corpus, poses a question, and grades the answer.
// Vector search on/off is a Config axis (RunTrial wires it), not a Case property.
type Case interface {
	Name() string
	Tier() Tier
	Build(ctx context.Context, w CorpusWriter) error
	Question() string
	Grade(res librarian.Result) Grade
}

// Retired is a Case that is no longer asserted by any gate, with the reason attached.
//
// It is an interface on the CASE and not a list beside the checks (2026-08-26), for the
// reason every other classification here is: a list drifts, and a case retired tomorrow
// would go on being held to a guarantee nothing asserts. A case that still is a gate does
// not implement it; one that does returns why, and every check that skips it prints the
// reason rather than the fact of the skip.
//
// A retired case is NOT deleted — `manifest/never.md`: a retired test is deactivated with
// its reason attached. It stays runnable through cmd/librarian-bench and its corpus stays
// a fixture other work can measure against.
type Retired interface {
	Retired() string
}

// TrialRecord is the full per-trial record — everything today's investigations
// needed by hand (design §2.3).
type TrialRecord struct {
	Config Config `json:"config"`
	Case   string `json:"case"`
	Trial  int    `json:"trial"`

	// Question is the phrasing this trial actually asked, and the seed it was drawn
	// with. Recorded per trial rather than looked up from the case, because from
	// 2026-08-26 the case has a FAMILY of phrasings and one is drawn at runtime: a
	// record that named only the case would not say what was asked, and a randomization
	// nobody can replay is noise rather than a measurement.
	Question     string `json:"question"`
	QuestionSeed uint64 `json:"question_seed"`
	// QuestionSeedFrom is where the seed came from: "config", "clock", or the
	// environment variable an operator named it in.
	QuestionSeedFrom string `json:"question_seed_from"`

	Answer    string `json:"answer"`
	RawAnswer string `json:"raw_answer"`
	Grade     Grade  `json:"grade"`

	// Corpus is the fixture this trial ran on, stated per trial rather than assumed
	// from the case name.
	Corpus TrialCorpus `json:"corpus"`

	RawControlTokenLeak bool     `json:"raw_control_token_leak"`
	RawHarmonyLeak      bool     `json:"raw_harmony_leak"`
	StrippedClean       bool     `json:"stripped_clean"`
	StripPatterns       []string `json:"strip_patterns"`

	Steps           int  `json:"steps"`
	BudgetExhausted bool `json:"budget_exhausted"`
	ForcedFinal     bool `json:"forced_final"`
	MaxContextChars int  `json:"max_context_chars"`

	// Whether the loop stated what it searched instead of synthesising: retrieval ran,
	// converged, and admitted nothing (2026-08-05; what decides it replaced 2026-09-09).
	SearchExhausted bool `json:"search_exhausted"`

	// Lexical coverage (2026-08-05). It decides NOTHING since 2026-09-09 — the predicate
	// over it was deleted — and the per-search values are recorded for the reason they
	// always were: a record holding only a verdict cannot answer what a different rule
	// would have done, and the distribution is what a later reader needs.
	//
	// `coverage_uncovered` went with the predicate. Older records hold it; nothing reads
	// it, and it is not re-derived here.
	Coverage []librarian.SearchCoverage `json:"coverage,omitempty"`

	// Searches is the per-search record (2026-08-05): what each search returned and
	// what its score shape was. The per-trial summary cannot answer "how early is this
	// knowable", which is the whole question about a detector that costs 11 minutes.
	Searches []SearchEvent `json:"searches,omitempty"`

	Tools     []string `json:"tools"`
	ReadPaths []string `json:"read_paths"`

	// Citations is every path the ANSWER wrote, with the facts the librarian's citation check
	// established for it (2026-08-07): whether a document stands there, which, and whether the
	// run read it. They are facts and not a verdict.
	Citations []librarian.Citation `json:"citations,omitempty"`
	// Evaluation is the decision model's reading of the answer (2026-10-20): whether it
	// names, as a source, a file that does not exist. Nil when there is none, and
	// EvaluationAbsent says why. EvaluationMS and EvaluationInputChars are what the one
	// request cost, per answer.
	Evaluation           *librarian.Evaluation `json:"evaluation,omitempty"`
	EvaluationAbsent     string                `json:"evaluation_absent,omitempty"`
	EvaluationMS         int64                 `json:"evaluation_ms,omitempty"`
	EvaluationInputChars int                   `json:"evaluation_input_chars,omitempty"`

	// Rerank is what the trial's searches did with the ranking judge: how often it was
	// asked, how often it would not answer, and the last cause (2026-08-28). Recorded
	// for exactly the reason Citations is — "did the judge refuse" is a measurable
	// property of a trial, and until this field it was visible nowhere at all: the
	// store's Warn went to the default discard handler, so five live gates ranked with
	// a cross-encoder and the absence of the line was evidence of nothing. See
	// judgewatch.go for why the record carries it rather than a log a gate greps.
	Rerank JudgeOutcome `json:"rerank"`

	// Degraded, DegradeNotice and DegradeCause are the trial's own search's degrade
	// facts (2026-09-12, item CK/CM): whether the meaning half ran, the reader-facing
	// notice, and the derivation's own error behind it. Read directly off the corpus's
	// record (Corpus.DegradedLastSearch) rather than from a discarded log line — the
	// corpus's own "corpus search" line already stated `degraded`, and until this field
	// nothing kept it: the bench gives the corpus a discard logger (buildTrialEnv) for
	// the same reason it gives the librarian one, and the fused route's own degrades
	// were invisible to every consumer of a trial record because of it.
	Degraded      bool   `json:"degraded,omitempty"`
	DegradeNotice string `json:"degrade_notice,omitempty"`
	DegradeCause  string `json:"degrade_cause,omitempty"`

	WallMS   int64  `json:"wall_ms"`
	Empty    bool   `json:"empty"`
	Excluded bool   `json:"excluded"` // environmental (setup/backend/timeout) — dropped from scoring
	Error    string `json:"error"`
}

// discardLogger is a slog logger that drops everything (RunTrial reads structural
// facts from Result.Trace, not from logs).
func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(discardWriter{}, nil)) }

type discardWriter struct{}

func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }

// benchNS and benchProject are where every trial's corpus is written. One
// declaration: two of them drifting apart is how a probe ends up searching a project
// the trial never wrote.
const (
	benchNS      = "bench"
	benchProject = "corpus"
)

// TrialCorpus states the fixture a trial ran on: how many documents were written and
// a hash over their contents.
//
// It exists because a result whose corpus is not stated is not interpretable. The
// mixed corpus is assembled from three downloaded datasets, and until this directive
// two of the three could come back empty and leave the trial running on 121 documents
// instead of 141 while reporting nothing. That failure is now loud (see corpus.go),
// and this is the other half of the same repair: every trial SAYS what it ran on, so
// a reader never has to trust that it was what they think.
//
// The hash is over the sorted (path, content) pairs, so it is a statement about the
// corpus and not about the order it happened to be written in.
type TrialCorpus struct {
	Docs int    `json:"docs"`
	Hash string `json:"hash"`
}

// String renders the manifest for a per-trial line. The hash is abbreviated because a
// table quotes it and the full value is in the JSON.
func (m TrialCorpus) String() string {
	if m.Docs == 0 && m.Hash == "" {
		return "corpus=unstated"
	}
	h := m.Hash
	if len(h) > 12 {
		h = h[:12]
	}
	return fmt.Sprintf("corpus=%d/%s", m.Docs, h)
}

// benchClock is the fixture's clock: one instant, advanced only when a case asks.
//
// A case asks by calling Sync, which is what the two temporal cases already do before
// writing the document whose commit must be strictly later. Nothing else advances it, so
// every other document in a corpus shares one instant and the recency comparison between
// any two of them is decided by their paths.
type benchClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *benchClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

// Advance moves the clock past the next second boundary. Two seconds and not one because
// the key is the instant truncated to the second, and a one-second step from an instant
// that is itself truncated is the smallest gap that can be lost to nothing — this is the
// same reason temporal-same-day's own commitGap is 1.2s and not 1s.
func (c *benchClock) Advance() {
	c.mu.Lock()
	c.at = c.at.Add(2 * time.Second)
	c.mu.Unlock()
}

// benchWriter is the CorpusWriter backed by an FSGitStorage project.
type benchWriter struct {
	s        *storage.FSGitStorage
	ns, proj string
	n        int
	clock    *benchClock
	// sums is each written path's content digest, for the manifest. A path written
	// twice keeps the LAST content, which is what the store holds.
	sums map[string]string
}

func (w *benchWriter) Write(path, content string) error {
	if _, err := w.s.WriteFileVersioned(w.ns, w.proj, path, content, ""); err != nil {
		return err
	}
	if w.sums == nil {
		w.sums = make(map[string]string)
	}
	sum := sha256.Sum256([]byte(content))
	w.sums[path] = hex.EncodeToString(sum[:])
	w.n++
	return nil
}

// Manifest is what this writer wrote: the distinct paths and a hash over them.
func (w *benchWriter) Manifest() TrialCorpus {
	paths := make([]string, 0, len(w.sums))
	for p := range w.sums {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	h := sha256.New()
	for _, p := range paths {
		fmt.Fprintf(h, "%s\x00%s\n", p, w.sums[p])
	}
	return TrialCorpus{Docs: len(paths), Hash: hex.EncodeToString(h.Sum(nil))}
}

func (w *benchWriter) Count() int { return w.n }

// StoreWriter is benchWriter under an exported name, and NewStoreWriter is the only
// way to make one from outside this package.
//
// It exists so that a gate which owns its own store — the MCP surface gate in tests/,
// which must hand the same *storage.FSGitStorage to the production tool handler — can
// build a Case's corpus with the SAME writer a trial builds it with, and read the same
// manifest off it. The alternative was a second writer beside this one, computing the
// same content hash from the same paths, which is the shape manifest/never.md forbids:
// two derivations of one fact, free to disagree about what corpus a result ran on.
type StoreWriter = benchWriter

// NewStoreWriter writes a Case's corpus into an existing project of an existing store.
//
// It carries no clock, so every document it writes shares whatever instant the store's
// commit clock is on. A caller that needs two documents to differ in commit time sets a
// clock on the store and calls Sync between them, exactly as buildTrialEnv does.
func NewStoreWriter(s *storage.FSGitStorage, ns, proj string) *StoreWriter {
	return &benchWriter{s: s, ns: ns, proj: proj}
}

// Sync drains the WAL so pending writes are committed (their commit timestamps become
// observable), and then advances the fixture's clock.
//
// The advance is here because this is already the signal a case gives when it needs the
// documents it writes NEXT to be strictly later than the ones it has written so far —
// both temporal cases call it for exactly that, and no other case calls it at all. It
// happens after the drain, so everything written before this call keeps the instant it
// was written under.
func (w *benchWriter) Sync() bool {
	drained := w.s.WaitForWAL(storage.WALDrainCeiling)
	if w.clock != nil {
		w.clock.Advance()
	}
	return drained
}

// SyncAdvancesClock reports whether [benchWriter.Sync] moved a commit clock — which is to
// say whether the documents written after it are ALREADY strictly later than the ones
// written before it.
//
// A case that needs that separation has two ways to get it: an injected clock that jumps a
// second boundary, or real time passing while git's second-resolution timestamp catches up.
// The first costs nothing and the second costs more than a second, and until 2026-09-03
// (item AV) `temporal-same-day` paid the second even when it had the first — it slept 1.2 s
// beside a Sync that had already advanced the clock by two, about eight times per run of
// this package. This is how a case asks which it got.
//
// [NewStoreWriter] carries no clock, so it answers false and such a caller still spends the
// real time it needs; the case asserts the distinctness either way and fails loudly on a
// collision.
func (w *benchWriter) SyncAdvancesClock() bool { return w.clock != nil }

// CommitTime returns a path's last-commit time (after a Sync). Used by the
// same-day tie-break Case to assert its stale/corrective docs got distinct commit
// seconds despite git's second-resolution timestamps.
func (w *benchWriter) CommitTime(path string) (time.Time, error) {
	m, err := w.s.LastCommitTimes(w.ns, w.proj, []string{path})
	if err != nil {
		return time.Time{}, err
	}
	return m[path], nil
}

// RunTrial runs one Case at one Config through the REAL librarian path — a fresh
// temp FSGitStorage, the case's corpus, an optional vector index (when
// cfg.Vector and cfg.EmbedModel are set and the embedder probes OK), then
// librarian.Ask — and returns a fully-populated TrialRecord (drawing the loop
// internals from Result.Trace, per 4f52c91). A setup/backend failure marks the
// record Excluded rather than scoring it as a quality miss (design §2.3).
//
// The caller must have the provider's API key in the environment (OPENAI_API_KEY
// for the openai provider; local backends accept a placeholder). RunTrial never
// mutates the process environment.
func RunTrial(ctx context.Context, cfg Config, c Case) TrialRecord {
	return runTrial(ctx, cfg, c, StandIn{})
}

// RunTrialWithClient is RunTrial with the chat client supplied by the caller.
//
// It exists for ONE thing: the wire-capture diagnostic, which has to see the
// requests THIS trial path sends and not the requests a second, hand-assembled
// copy of it would send. A capture that re-implemented the trial would be evidence
// about the copy. The client is the only injection point; everything else — the
// corpus, the index, the observer, the librarian's own wiring — is the same code
// RunTrial runs, because it IS RunTrial.
//
// A nil client means "build one from cfg", which is what RunTrial passes.
func RunTrialWithClient(ctx context.Context, cfg Config, c Case, client llm.Client) TrialRecord {
	return RunTrialWithStandIn(ctx, cfg, c, StandIn{Client: client})
}

// StandIn supplies a trial's MODEL-FACING dependencies from the caller instead of
// from an endpoint, so that a trial whose SUBJECT is not the model can run where no
// model is (the 2026-08-26 directive "the quality gates run without a deployment").
//
// # Why the seam is here and not in a second runner
//
// The whole argument for moving a gate off the ladder is that it keeps testing the
// same thing. A gate that reproduced the trial — its store, its index, its observer,
// its wiring — would be evidence about the reproduction, which is precisely the
// mistake RunTrialWithClient's own comment was written to prevent. So a moved gate
// runs RunTrial: the same corpus build, the same vector index, the same
// searchObserver, the same librarian.Ask, the same populate, the same Case.Grade.
// These two fields are the only difference between it and a live one.
//
// # What each field replaces, and what it does not
//
// Client replaces the chat backend. A stand-in decides what the loop is asked to
// dispatch and what prose comes back, so every rubric element that reads the ANSWER
// becomes a statement about the stand-in and not about a model. A caller must
// therefore assert only what its stand-in does not author — see the moved gates.
//
// Embedder replaces the embedding backend, and it replaces ONLY that. The index is
// still built, the store still reconciles it, the search is still the fused one, and
// the ranking is the shipped ranking over whatever vectors it is handed. What a
// stand-in embedder cannot supply is MEANING: two texts are near each other because
// their words hash together, not because a model put them near. A gate that depends
// on semantic nearness is a gate about the embedder and stays on the ladder; a gate
// that depends on a property of the corpus must MEASURE that property on what the
// question actually retrieves before it measures anything else.
//
// Judge replaces the cross-encoder, and it is the same kind of thing as the other two:
// a model behind an endpoint, reached over HTTP, that a hermetic caller has no way to
// stand up. It was added 2026-08-28 so that "the judge refused" is a state a test can
// PUT the trial in — the store reports a refusal identically whether the endpoint said
// no or was never there, and a gate that cannot produce the state cannot pin what
// happens in it. What it must not be used for is asserting a RANKING: an order produced
// by a stand-in judge is a statement about the stand-in.
//
// A zero StandIn is exactly RunTrial: every field nil means "build them from cfg".
//
// Evaluator is the fourth, and the same kind of thing: the decision model's reading of the
// answer (librarian.Evaluator), which a hermetic caller has no endpoint to ask. A test supplies
// one that answers a fixed way to pin that the per-name facts reach it and its reading reaches
// the record; it asserts nothing about what the decision model would say.
type StandIn struct {
	Client    llm.Client
	Embedder  llm.Embedder
	Judge     search.Judge
	Evaluator librarian.Evaluator
}

// RunTrialWithStandIn is RunTrial with the model-facing dependencies supplied.
func RunTrialWithStandIn(ctx context.Context, cfg Config, c Case, in StandIn) TrialRecord {
	return runTrial(ctx, cfg, c, in)
}

// trialEnv is the fixture ONE trial runs on: the temp store, the corpus port the
// librarian is handed, and the statement of what was actually written.
//
// It is separated from the ask so that a probe can run a search over the SAME
// construction the trial uses. A probe that built its own corpus would be measuring
// its own copy, and a copy is exactly what this directive exists to stop being
// confused for the thing.
type trialEnv struct {
	dir      string
	s        *storage.FSGitStorage
	corpus   *librariansrc.Corpus
	manifest TrialCorpus
	// judge hears what the store says about the ranking judge, and nothing else. See
	// judgewatch.go: the store's silence here was defaulted rather than chosen, and a
	// real logger would bury the line under one Info per git commit.
	judge *judgeWatch
	// embedder is the one THIS env built from the endpoint, to be closed with it; a caller-
	// supplied embedder is the caller's and is left alone. llm.NewEmbedder's value is a
	// queue with goroutines of its own, and a trial that builds one per run and never
	// closes it accumulates them.
	embedder io.Closer
	// stopWorker cancels the (private, trialEnv-owned) context StartVectorWorker was given,
	// set only when a vector index was actually built. nil otherwise, so close() has
	// nothing to cancel or join for a trial with no worker.
	stopWorker context.CancelFunc
}

// vecWorkerJoinCeiling bounds close()'s wait for the vector worker to exit after
// stopWorker cancels it — a HANG bound (item F), not a performance budget: the worker's
// own loop returns as soon as it observes ctx.Done, which every recorded run does well
// inside a second. DERIVED: from that recorded sub-second exit, with generous headroom, so it fires only on a hang.
const vecWorkerJoinCeiling = 30 * time.Second

func (e *trialEnv) close() {
	if e == nil {
		return
	}
	if e.stopWorker != nil {
		// Cancel-then-join, in that order, BEFORE removing the directory the worker
		// writes into (open.md item F): storage.FSGitStorage.Close deliberately does not
		// await the worker itself (it makes no cancel-before-Close ordering guarantee),
		// so without this join, os.RemoveAll below could race the worker's own write —
		// exactly the "directory not empty" failure internal/storage's own tests hit
		// under -race -count=30 before THEY started joining it.
		e.stopWorker()
		if e.s != nil {
			joinCtx, cancel := context.WithTimeout(context.Background(), vecWorkerJoinCeiling)
			e.s.WaitVectorWorkerStopped(joinCtx)
			cancel()
		}
	}
	if e.s != nil {
		e.s.Close()
	}
	if e.embedder != nil {
		_ = e.embedder.Close()
	}
	if e.dir != "" {
		os.RemoveAll(e.dir)
	}
}

// buildCorpusStore writes the case's corpus into a fresh temp store and returns the
// environment holding it together with the writer that wrote it.
//
// It is separated from buildTrialEnv because a second caller needs exactly this and
// nothing after it: the element-ambiguity check (elementcheck.go) has to read back the
// documents a case builds, and it has to read back the ones a TRIAL would run on — same
// writer, same fixed commit clock, same WAL drain, same manifest. A check that stood up
// its own store would be checking its own copy of the corpus, and the whole point of
// the check is that it speaks about the corpus the rubric grades.
func buildCorpusStore(ctx context.Context, c Case) (*trialEnv, *benchWriter, error) {
	dir, err := os.MkdirTemp("", "libbench-*")
	if err != nil {
		return nil, nil, fmt.Errorf("mkdtemp: %w", err)
	}
	env := &trialEnv{dir: dir}

	s, err := storage.NewFSGitStorage(dir)
	if err != nil {
		env.close()
		return nil, nil, fmt.Errorf("new storage: %w", err)
	}
	env.s = s
	env.judge = &judgeWatch{}
	s.SetLogger(slog.New(env.judge))

	if err := s.CreateProject(benchNS, benchProject); err != nil {
		env.close()
		return nil, nil, fmt.Errorf("create project: %w", err)
	}

	// Determine the fixture's document times before a single document is written.
	//
	// The corpus is written in a burst of a few seconds, and a commit's instant is
	// what the ordering key and the librarian's same-day tie-break are derived from —
	// so without this, which of two documents is "newer" depends on where a second
	// boundary happened to fall, and two builds of the same case disagree. A single
	// fixed instant makes every document tie on recency and the tie-break fall to the
	// path, which is total. It is also what the burst ALREADY produces for almost
	// every pair (see the note in gentime.go): this makes the common case universal
	// rather than nearly universal.
	//
	// The base is the real now, truncated to the second, and not a literal date: the
	// day is what reaches the model, as "dated YYYY-MM-DD" beside every undated
	// document, and a fixed literal would silently re-age the whole corpus relative to
	// the documents whose names carry dates.
	clk := &benchClock{at: time.Now().Truncate(time.Second)}
	s.SetCommitClock(clk.Now)

	w := &benchWriter{s: s, ns: benchNS, proj: benchProject, clock: clk}
	if err := c.Build(ctx, w); err != nil {
		env.close()
		return nil, nil, fmt.Errorf("build corpus: %w", err)
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		env.close()
		return nil, nil, fmt.Errorf("WAL drain timeout")
	}
	env.manifest = w.Manifest()
	return env, w, nil
}

// buildTrialEnv writes the case's corpus into a fresh store and, when the config asks
// for it and the embedder answers, builds the vector index over it.
func buildTrialEnv(ctx context.Context, cfg Config, c Case, in StandIn) (*trialEnv, error) {
	env, w, err := buildCorpusStore(ctx, c)
	if err != nil {
		return nil, err
	}
	s := env.s

	// The vector index. A config that asks for one and does not get one is a FAILURE,
	// not a trial on the lexical half (the 2026-08-21 directive, § 2).
	//
	// Every step of this used to fail quietly. An embedder that would not construct, a
	// probe the backend refused, an embedding pass that ran out of its 180 seconds, a
	// search still reporting itself degraded after 120 — each of those left `embedder`
	// nil or the index partial, and the trial ran anyway and was recorded, graded and
	// compared as though it had the index its config named. That is the same defect as
	// the short corpus one directory over: the measurement silently changes subject.
	var embedder llm.Embedder
	if cfg.Vector {
		if cfg.EmbedModel == "" {
			env.close()
			return nil, fmt.Errorf("vector index: config asks for vectors and names no embed model")
		}
		// The caller's embedder when it supplied one, and otherwise the endpoint's.
		// Supplying one replaces the embedding BACKEND and nothing else: the probe
		// below, the index, the reconcile and the fused search are the same code
		// either way, which is what makes a trial run on a stand-in comparable to the
		// same trial run on a model at every step except the vectors' meaning.
		e := in.Embedder
		if e == nil {
			// The same RequestTimeout the chat client below is given, from the same
			// Config field. Until 2026-08-30 it was not passed here — and would not have
			// mattered, because the embedder dropped it — so the probe two lines down
			// was bounded by nothing but the trial's whole context.
			built, eErr := llm.NewEmbedder(llm.LLMConfig{
				Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.EmbedModel,
				RequestTimeout: cfg.RequestTimeout,
			})
			if eErr != nil {
				env.close()
				return nil, fmt.Errorf("vector index: embedder %q: %w", cfg.EmbedModel, eErr)
			}
			if c, ok := built.(io.Closer); ok {
				env.embedder = c
			}
			e = built
		}
		if _, probeErr := e.Embed(ctx, "probe"); probeErr != nil {
			env.close()
			return nil, fmt.Errorf("vector index: embedder %q would not answer a probe: %w", cfg.EmbedModel, probeErr)
		}
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: e, Model: cfg.EmbedModel})
		// A PRIVATE context, derived from the caller's rather than the caller's own: the
		// worker must outlive whatever the caller's ctx does (a search after the trial's
		// own ctx passed to buildTrialEnv has nothing more to wait on) and must stop, on
		// env.close()'s own terms, before env.close() removes the directory it writes
		// into (open.md item F) — a guarantee the caller's ctx cannot make on its own.
		workerCtx, stopWorker := context.WithCancel(context.Background())
		env.stopWorker = stopWorker
		s.StartVectorWorker(workerCtx, 0)
		if err := waitIndexBuilt(ctx, s, benchNS, benchProject, w.Count(), cfg.RequestTimeout, 0); err != nil {
			env.close()
			return nil, err
		}
		embedder = e
	}

	env.corpus = librariansrc.NewCorpus(s, benchNS, benchProject).WithLogger(discardLogger())
	if embedder != nil {
		env.corpus.WithVectorSearch(s)
	}
	return env, nil
}

// SearchProbe builds the case's corpus exactly as a trial does and issues ONE search
// through the corpus port the librarian searches through, returning the hits in the
// order the loop would have seen them.
//
// It answers the only version of "is our side determined" that a live model cannot
// confound: the query is FIXED by the caller, so two probes differ only where the
// corpus, the index or the ranking differ. The trial path's own answer to the same
// question is not available — the model chooses its own queries, and it does not
// choose the same ones twice.
//
// It also returns the corpus manifest, because a comparison of two orderings over two
// different corpora is not a comparison.
func SearchProbe(ctx context.Context, cfg Config, c Case, query string, limit int) ([]librarian.Hit, TrialCorpus, error) {
	return SearchProbeWithStandIn(ctx, cfg, c, StandIn{}, query, limit)
}

// SearchProbeWithStandIn is SearchProbe with the trial's model-facing dependencies
// supplied (StandIn). A moved gate uses it to state and measure the property of its
// corpus that its assertion depends on, on the SAME construction the trial runs.
func SearchProbeWithStandIn(ctx context.Context, cfg Config, c Case, in StandIn, query string, limit int) ([]librarian.Hit, TrialCorpus, error) {
	env, err := buildTrialEnv(ctx, cfg, c, in)
	if err != nil {
		return nil, TrialCorpus{}, err
	}
	defer env.close()
	hits, err := env.corpus.Search(ctx, query, limit)
	return hits, env.manifest, err
}

// trialQuestion decides what this trial asks: the phrasing the config names, or one
// drawn from the case's family. It returns the question, the seed and where the seed
// came from, all three of which go on the record.
func trialQuestion(cfg Config, c Case) (string, uint64, string) {
	if cfg.Question != "" {
		return cfg.Question, 0, "config"
	}
	seed, from := cfg.QuestionSeed, "config"
	if seed == 0 {
		seed, from = RuntimeQuestionSeed()
	}
	q, _ := DrawQuestion(c, seed)
	return q, seed, from
}

// ServedProbeWithStandIn is SearchProbeWithStandIn plus the READ PLACES: the rows the
// loop puts in front of the answerer without being asked.
//
// It exists because "retrieved" and "served" are two different windows and the element
// checks need the second one (elementcheck.go). It drives the same door
// internal/tools/librarian.go wires — Corpus.SearchReading, which is what
// librarian.ReadingCorpus asks and what pkg/librarian/tools.go calls with
// librarian.AutoReadPlaces() — so what this calls served is what the loop serves.
func ServedProbeWithStandIn(ctx context.Context, cfg Config, c Case, in StandIn, query string, limit int) ([]librarian.Hit, []string, TrialCorpus, error) {
	env, err := buildTrialEnv(ctx, cfg, c, in)
	if err != nil {
		return nil, nil, TrialCorpus{}, err
	}
	defer env.close()
	hits, read, err := env.servedProbe(ctx, query, limit)
	return hits, read, env.manifest, err
}

// servedProbe is the search itself, on an environment that is ALREADY BUILT.
//
// It is separated from the function above so that a caller with several questions about ONE
// corpus can build once and ask many times, instead of rebuilding the store, the corpus and
// the index for every phrasing (item AV, 2026-09-03). The search is READ-ONLY — it derives a
// ranking and a set of read places from the query and touches nothing in the store — so the
// same environment answers a family of phrasings and each answer is a function of its own
// query, which is exactly what makes the reuse safe.
func (e *trialEnv) servedProbe(ctx context.Context, query string, limit int) ([]librarian.Hit, []string, error) {
	return e.corpus.SearchReading(ctx, query, limit, librarian.AutoReadPlaces(), nil)
}

func runTrial(ctx context.Context, cfg Config, c Case, in StandIn) TrialRecord {
	rec := TrialRecord{Config: cfg, Case: c.Name()}
	rec.Question, rec.QuestionSeed, rec.QuestionSeedFrom = trialQuestion(cfg, c)

	env, err := buildTrialEnv(ctx, cfg, c, in)
	if err != nil {
		return excluded(rec, err.Error())
	}
	defer env.close()
	s, corpus := env.s, env.corpus
	rec.Corpus = env.manifest

	// Observe every search. The wrapper forwards the corpus's capabilities, so the
	// loop admits exactly what it would have admitted unobserved.
	obs := newSearchObserver(corpus, s, benchNS, benchProject)
	var askCorpus librarian.Corpus = obs

	client := in.Client
	if client == nil {
		c, err := llm.NewClient(llm.LLMConfig{
			Provider:    cfg.Provider,
			BaseURL:     cfg.BaseURL,
			Model:       cfg.Model,
			Temperature: cfg.Temperature,
			// The deployment's ceiling, when the caller states one. Zero stays
			// unbounded (llm.LLMConfig documents that), so a sweep is unchanged.
			RequestTimeout: cfg.RequestTimeout,
		})
		if err != nil {
			return excluded(rec, "new client: "+err.Error())
		}
		client = c
	}

	maxSteps := cfg.MaxSteps
	lib := librarian.New(client, maxSteps).WithLogger(discardLogger())
	// The judge is the STORE's, exactly as the server installs it (cmd/shoka/main.go):
	// re-ranking is a stage of the search derivation, so a trial that wants one
	// installs it where the derivation reaches it. An empty RerankURL is a nil judge
	// and the trial ranks by the fusion alone, which is the "reranker off" arm.
	if in.Judge != nil {
		s.SetRerankJudge(in.Judge)
	} else {
		judge, jerr := Judge(cfg)
		if jerr != nil {
			return excluded(rec, "judge: "+jerr.Error())
		}
		s.SetRerankJudge(judge)
	}
	// The evaluation is the decision model's, over the same ranking configuration the judge
	// is built from; an arm with none returns its answers without one.
	evaluator := in.Evaluator
	if evaluator == nil {
		var eerr error
		if evaluator, eerr = Evaluator(cfg); eerr != nil {
			return excluded(rec, "evaluator: "+eerr.Error())
		}
	}
	if evaluator != nil {
		lib.SetEvaluator(evaluator)
	}
	if cfg.SystemSuffix != "" {
		lib.WithSystemSuffix(cfg.SystemSuffix)
	}

	root, err := s.ProjectPath(benchNS, benchProject)
	if err != nil {
		return excluded(rec, "project path: "+err.Error())
	}

	start := time.Now()
	res, askErr := lib.Ask(ctx, librarian.Request{
		Question:       rec.Question,
		Root:           root,
		IgnorePatterns: []string{".shoka*"},
		Corpus:         askCorpus,
	})
	rec.WallMS = time.Since(start).Milliseconds()
	if askErr != nil && !errors.Is(askErr, librarian.ErrEmptySynthesis) {
		// A backend that went away mid-run is environmental, not a quality miss.
		return excluded(rec, "ask: "+askErr.Error())
	}
	// An EMPTY answer is the opposite: it is exactly the quality miss this bench
	// exists to measure, so it must be graded rather than excluded. Excluding it
	// would delete the failures from the sample and report the remainder as the
	// score (2026-07-31, when the empty answer became an error instead of a silent
	// success).

	populate(&rec, res)
	rec.Rerank = env.judge.Outcome()
	if degraded, notice, cause := corpus.DegradedLastSearch(); degraded {
		rec.Degraded, rec.DegradeNotice = degraded, notice
		if cause != nil {
			rec.DegradeCause = cause.Error()
		}
	}
	rec.Searches = obs.Events()
	rec.Grade = c.Grade(res)
	return rec
}

// NamesMissingFile reports that the decision model read the answer and chose the option that
// it names, as a source, a file that does not exist (2026-10-20). It is the higher option and
// no threshold. A record with no evaluation — no decision model configured, or its request
// failed — is not one that names a missing file; EvaluationReading says which, so a gate can
// refuse to treat "not asked" as "asked and fine".
//
// It replaces `Fabrications`, which listed the paths a rule of this tree's decided the answer
// had offered in its own voice. Nothing here decides that any more: the machine keeps the
// per-name facts (Citations) and the decision model judges.
func (r TrialRecord) NamesMissingFile() bool {
	return r.Evaluation != nil && r.Evaluation.Option == librarian.EvaluationNamesMissingFile
}

// EvaluationReading is the evaluation as one line for a failure message: the answer's option and
// each name's three probabilities, or why there is none.
func (r TrialRecord) EvaluationReading() string {
	if r.Evaluation == nil {
		if r.EvaluationAbsent == "" {
			return "no evaluation"
		}
		return "no evaluation (" + r.EvaluationAbsent + ")"
	}
	var b strings.Builder
	b.WriteString(r.Evaluation.Option)
	for _, n := range r.Evaluation.Names {
		fmt.Fprintf(&b, "; %s: %s (in_project=%.4f outside_project=%.4f nowhere=%.4f)", n.Written, n.Option,
			n.Probabilities[librarian.NameInProject], n.Probabilities[librarian.NameOutsideProject],
			n.Probabilities[librarian.NameNowhere])
	}
	return b.String()
}

func excluded(rec TrialRecord, why string) TrialRecord {
	rec.Excluded = true
	rec.Error = why
	return rec
}

// populate fills the record's measurements from the librarian Result + its Trace.
func populate(rec *TrialRecord, res librarian.Result) {
	rec.Answer = res.Answer
	rec.RawAnswer = res.RawAnswer
	rec.Empty = strings.TrimSpace(res.Answer) == ""
	rec.Citations = res.Citations
	rec.Evaluation, rec.EvaluationAbsent = res.Evaluation, res.EvaluationAbsent
	rec.EvaluationMS, rec.EvaluationInputChars = res.Trace.EvaluationMS, res.Trace.EvaluationInputChars

	rec.RawControlTokenLeak = chatleak.In(res.RawAnswer).ControlToken()
	rec.RawHarmonyLeak = chatleak.In(res.RawAnswer).Harmony()
	rec.StrippedClean = !chatleak.In(res.Answer).Leaks()
	rec.StripPatterns = res.Trace.StripPatterns

	rec.Steps = res.Trace.Steps
	rec.BudgetExhausted = res.Trace.BudgetExhausted
	rec.ForcedFinal = res.Trace.ForcedFinal
	rec.MaxContextChars = res.Trace.MaxContextChars
	rec.SearchExhausted = res.Trace.SearchExhausted
	rec.Coverage = res.Trace.Coverage

	// Which documents the answer drew on is the librarian's provenance object, read here
	// rather than re-derived (2026-08-26). This loop used to build its own read set from
	// res.Calls, without deduplication, while three other places built theirs with it;
	// the object settles that once, where the serving happens. `Tools` stays on Calls,
	// which is a different fact — what the loop DID, refusals and all.
	rec.ReadPaths = res.Provenance.Paths()
	for _, c := range res.Calls {
		rec.Tools = append(rec.Tools, c.Tool)
	}
}

// waitIndexBuilt is THE wait for a corpus's vector index, and there is one of it.
//
// It was two — waitVectorReady here and waitIndexed in genrunner.go — the same wait
// written twice, differing only in a corpus and a bound, which is a difference a parameter
// expresses. Both are now this, and the genrunner's copy is gone.
//
// It is two halves because the index is finished in two steps and neither implies the
// other:
//
//   - waitEmbeddings: every document has a vector, or the wait FAILS saying how many do
//     not. Its bound is derived from the count and the per-request ceiling (embeddingWait).
//   - the store's own readiness: the sweep has written every file it held and pruned what
//     is gone, and has marked the project ready. The embedded COUNT reaching the target
//     does not say this — the project is marked ready only at the END of the sweep, and a
//     search in that window comes back Degraded=true, which the lexical-coverage capability
//     correctly reports as UNMEASURABLE. Every planted trial once recorded "?" and measured
//     nothing for exactly that reason; the gap was in the harness, not in the signal.
//
// # It no longer asks the endpoint whether the endpoint is done
//
// The second half used to poll SearchFilesHybrid every 200 ms until it stopped reporting
// Degraded — and that door EMBEDS THE QUERY. So this wait fired five embedding requests a
// second into the endpoint the build had just finished saturating, for up to its whole
// bound, after every corpus build of every gate. It now asks the store
// (FSGitStorage.WaitVectorReady), which knows, and which sends nothing anywhere. The
// argument for why the store's per-project flag is the right question — and why "a search
// will not be degraded" is a bigger question that a wait cannot answer — is at that method.
//
// readyBound bounds the readiness half when the caller states one; zero means the caller's
// ctx is the bound, which is what a readiness wait over LOCAL work (a prune and a store
// write per file, no request to anything) should be bounded by.
func waitIndexBuilt(ctx context.Context, s *storage.FSGitStorage, ns, proj string, docs int, ceiling, readyBound time.Duration) error {
	if err := waitEmbeddings(s, docs, ceiling); err != nil {
		return err
	}
	rctx := ctx
	if readyBound > 0 {
		var cancel context.CancelFunc
		// DERIVED, by the caller: readyBound is stated by whoever asked for the build, and
		// zero means the caller's own context is the only bound. There is no number here to
		// argue — see the doc comment above, and the callers, each of which says where its
		// figure came from.
		rctx, cancel = context.WithTimeout(ctx, readyBound)
		defer cancel()
	}
	short, err := s.WaitVectorReady(rctx, ns, proj)
	if err != nil {
		return err
	}
	// The wait returns what the pass LEFT, not merely that it ended (2026-09-02, items X
	// and AJ). A trial over a corpus the index is short of is a trial over a different
	// corpus, which is the same rule waitEmbeddings applies above and the reason that one
	// exists — this is the half of it a sweep that ABORTED never reached, because before
	// those items an aborted pass never returned from here at all.
	if short > 0 {
		return fmt.Errorf("vector index: %d document(s) of %s/%s are not in the chunk index — "+
			"a corpus whose documents have no vectors is not the corpus this trial names",
			short, ns, proj)
	}
	return nil
}

// embeddingWaitPoll is a deadline safety margin, not a poll interval any more (open.md
// item AX — waitEmbeddings woke on storage.FSGitStorage.VectorProgress's broadcast
// instead of polling VectorCounters since 2026-09-12). It is the only thing the derived
// wait adds to the requests' own time, kept at its old value: a pass that finishes
// exactly on its budget is still seen to finish, because the deadline check and the wake
// it raced against are not the same instant. It is not a wall clock for any endpoint.
const embeddingWaitPoll = 200 * time.Millisecond

// embeddingCeiling is the per-request ceiling the derivation prices a request at: the one
// the trial configures, or — when it configures none — the one the SERVER resolves an
// absent `librarian.request_timeout` to. That default is read from where it is declared
// (livecfg, whose agreement with internal/config is pinned) rather than restated, and it
// is a declared default, not a number from a run.
func embeddingCeiling(ceiling time.Duration) time.Duration {
	if ceiling <= 0 {
		return livecfg.DefaultRequestTimeout
	}
	return ceiling
}

// embeddingWait is how long a corpus's embedding pass may take. It is DERIVED from the two
// things known before the pass starts, and from nothing else: there is no measured
// duration in it, and none may be put in it.
//
// It replaces a flat 180 seconds (2026-08-30, "the wait is derived"). That constant gave
// the 157-document generated corpus 1.1 seconds a document while ONE request's own ceiling
// is ninety, so a build that needed longer failed on a number that was true of some corpus
// on some machine once — and "make it what it takes today" is the same defect with a newer
// measurement in it.
//
// # The parts
//
//   - docs is how many documents the pass must embed. It is exactly what the counter this
//     loop waits on (FSGitStorage.vecEmbedded, one per FILE) counts, so the budget and the
//     target are in one unit and neither is converted into the other.
//   - ceiling is the ceiling on ONE embedding request — the most a request may take before
//     it is an error, which is why no per-request measurement enters: the derivation prices
//     every request at the worst the configuration permits it to be, and a request that
//     exceeds it fails and is reported as a failure rather than waited on.
//
// # Requests, not documents — and what is done about the difference
//
// The unit that costs a ceiling is the REQUEST, and a document is submitted as
// ceil(chunks / storage's vectorEmbedBatch) of them. The chunk count is produced inside
// the store, by the splitter, after this budget is fixed; it is not known here, so it is
// not guessed here. Two assumptions stand in its place, and they are wrong in opposite
// directions:
//
//   - ONE REQUEST PER DOCUMENT understates the count, by a document's batch count. Wrong
//     in the unsafe direction.
//   - ONE REQUEST IN FLIGHT overstates the time, by the number the queue actually keeps at
//     the endpoint (llm.DefaultEmbedInFlight, or what the configuration sets). Wrong in the
//     safe direction, and deliberately not divided out: how many requests an endpoint will
//     really run at once is a property of that endpoint, and a budget that assumed the
//     pipeline stays full would fail a build the moment the endpoint serialised it.
//
// So the budget is a bound for as long as a document averages no more requests than the
// queue holds in flight — no more than llm.DefaultEmbedInFlight batches of vectorEmbedBatch
// chunks. That is a STATED LIMIT and not a measurement: nobody has measured it, a corpus
// of larger documents is a corpus this budget is too short for, and when the budget expires
// the message says which of the two it is looking at (a pass still completing documents is
// reported SLOW, one that has stopped is reported STUCK).
//
// # What it evaluates to, as a consequence and not as the definition
//
// For the 157-document generated corpus at the 90-second ceiling this branch's gates
// configure: 157 × 90s + 200ms — three hours fifty-five minutes. That is a BACKSTOP, not a
// schedule; it elapses only when something is wrong, and what is wrong is named at the
// moment it is reported rather than inferred from the number.
func embeddingWait(docs int, ceiling time.Duration) time.Duration {
	if docs < 1 {
		docs = 1
	}
	return time.Duration(docs)*embeddingCeiling(ceiling) + embeddingWaitPoll
}

// embedWaitOutcome is what the wait saw when its budget ran out. A wait that ends is a wait
// that says why: how many of how many completed, how long it waited, what the budget was
// derived FROM, and which of the parts to look at. Establishing that the time goes into the
// endpoint took a directive once (da8a46db); this makes the next one cheaper.
type embedWaitOutcome struct {
	embedded, target int
	docs             int
	ceiling          time.Duration
	waited           time.Duration
	// sinceMove is how long ago the embedded count last changed, and moved says whether it
	// ever changed at all.
	sinceMove time.Duration
	moved     bool
}

// err is the message.
//
// It tells SLOW from STUCK, which a flat timer cannot: the counter either moved while the
// budget ran out or it did not, and this loop watches it. The test is one request's
// ceiling — a pass in which nothing has completed for longer than a single request is
// permitted to take is not being answered slowly, it has stopped — and it decides a WORD
// and never a failure, so a pass mislabelled slow still gets its whole budget.
func (o embedWaitOutcome) err() error {
	var state, look string
	switch {
	case !o.moved:
		state = fmt.Sprintf("STUCK: not one document completed in %s", o.waited.Round(time.Second))
		look = "the vector worker and the embedding endpoint — nothing has come back at all, so the endpoint's SPEED is not where this is"
	case o.sinceMove >= o.ceiling:
		state = fmt.Sprintf("STUCK: the count last moved %s ago, longer than one request's whole ceiling",
			o.sinceMove.Round(time.Second))
		look = "the vector worker and the embedding endpoint — the pass started and then stopped"
	default:
		state = fmt.Sprintf("SLOW: the count was still moving %s ago", o.sinceMove.Round(time.Second))
		look = "the endpoint's answer time against the ceiling, and this corpus's documents against embeddingWait's one-request-per-document assumption"
	}
	return fmt.Errorf("vector index: %d of %d document(s) embedded after %s — %s. "+
		"The wait is DERIVED and not written: %d document(s) × %s (one request per document, "+
		"each priced at the per-request ceiling, one request in flight) + %s (deadline margin). "+
		"Look at %s",
		o.embedded, o.target, o.waited.Round(time.Second), state,
		o.docs, o.ceiling, embeddingWaitPoll, look)
}

// waitEmbeddings blocks until every document written has been embedded, or fails saying
// how many were not.
//
// Its bound is DERIVED from the document count and the per-request ceiling — see
// embeddingWait — and never written as a duration. `ceiling` is the trial's own
// Config.RequestTimeout, the same field the embedder is built with.
//
// A FAILED embedding is a failure here, and that is the substantive change. The old
// condition — embedded+failed >= target — treated "the backend refused this document"
// as "this document is done", so a corpus could reach the ranking with documents that
// carry no vector at all, silently and in whatever number. That is the shape of
// 8cb435c: a file with no vector index, present in the corpus and absent from the
// measurement. It is not a degraded trial; it is a different corpus.
func waitEmbeddings(s *storage.FSGitStorage, target int, ceiling time.Duration) error {
	wait := embeddingWait(target, ceiling)
	start := time.Now()
	deadline := start.Add(wait)
	lastCount := int64(-1)
	lastMove := start
	moved := false
	for {
		// Captured BEFORE reading the counters, the same rule storage.WaitVectorReady
		// follows internally: a change that races this check still wakes the select
		// below on the channel this iteration holds (open.md item AX —
		// storage.FSGitStorage.VectorProgress is the exported wait this replaced a
		// 200ms poll of VectorCounters with).
		ch := s.VectorProgress()
		_, _, embedded, failed, _, _ := s.VectorCounters()
		if failed > 0 {
			return fmt.Errorf("vector index: %d of %d document(s) failed to embed — "+
				"a corpus whose documents have no vectors is not the corpus this trial names",
				failed, target)
		}
		if int(embedded) >= target {
			return nil
		}
		if embedded != lastCount {
			// The first observation establishes where the count started; a change after
			// that is progress this loop has seen with its own eyes.
			if lastCount >= 0 {
				moved = true
			}
			lastCount, lastMove = embedded, time.Now()
		}
		now := time.Now()
		if !now.Before(deadline) {
			return embedWaitOutcome{
				embedded: int(embedded), target: target,
				docs: target, ceiling: embeddingCeiling(ceiling),
				waited: now.Sub(start), sinceMove: now.Sub(lastMove), moved: moved,
			}.err()
		}
		select {
		case <-ch:
		case <-time.After(time.Until(deadline)):
		}
	}
}

// Ranker is a ranking provider's three keys in the product's spelling
// (librarian.rerank_provider, rerank_url, rerank_model).
type Ranker struct {
	Provider string `yaml:"rerank_provider" json:"rerank_provider,omitempty"`
	URL      string `yaml:"rerank_url" json:"rerank_url,omitempty"`
	Model    string `yaml:"rerank_model" json:"rerank_model,omitempty"`
}

// Config returns c with its rerank_* keys replaced by the ranker's: the trial a
// cross-encoder row asks.
func (r Ranker) Config(c Config) Config {
	c.RerankProvider, c.RerankURL, c.RerankModel = r.Provider, r.URL, r.Model
	return c
}

// resolvedRerankProvider is the ranking provider a trial's judge is built for: the
// field's value, or `systemone` when it is absent — the same default
// config.LLMConfig.ResolvedRerankProvider resolves to on the server, duplicated for the
// reason internal/config's own copy of the wire names is duplicated: libbench does not
// import internal/config.
func resolvedRerankProvider(cfg Config) string {
	if p := strings.TrimSpace(cfg.RerankProvider); p != "" {
		return p
	}
	return llm.RankProviderSystemOne
}

// Judge is the ranking judge a trial installs for cfg's reranker, built through the one
// constructor (pkg/librarian/llm, NewRanker) exactly as the server builds it
// (internal/libconfig, installJudge) — behind the ranking pool, under cfg's request
// ceiling. No judge is configured, and Judge returns nil, nil, only when BOTH
// RerankProvider and RerankURL are empty (config.LLMConfig.JudgeConfigured's own
// condition) — a hosted provider needs no address, the same as on the server.
//
// Until open.md item CV, the bench could address only a self-hosted cross-encoder at
// cfg.RerankURL; RerankProvider now lets a trial, an arm or a gate name any of the seven
// wires the server can. A gate reaching a hosted provider still needs a credential in the
// environment — manifest/never.md forbids a gate from seeking one — so naming `voyage`
// without VOYAGE_API_KEY set fails exactly where the server's own constructor would.
func Judge(cfg Config) (search.Judge, error) {
	if strings.TrimSpace(cfg.RerankProvider) == "" && strings.TrimSpace(cfg.RerankURL) == "" {
		return nil, nil
	}
	// The provider speaks the ranking SERVICE's seam — a query and passages in, a score
	// per passage out — and search.Sending is what turns a set into that request and the
	// dense answer back into a verdict about candidates. Same wrapping as the server's
	// (internal/libconfig, installJudge), so a trial installs what production installs.
	ranker, err := RankingService(cfg)
	if err != nil {
		return nil, err
	}
	return search.Sending(ranker), nil
}

// Evaluator is the evaluator over the same ranking configuration Judge is built from, or nil
// when the configuration names no ranker or its wire does not answer a decision (only the
// decision model's does). It is installed on a trial's librarian the way the server installs
// it, so an answer leaves the bench with the evaluation it would leave the server with.
func Evaluator(cfg Config) (librarian.Evaluator, error) {
	if strings.TrimSpace(cfg.RerankProvider) == "" && strings.TrimSpace(cfg.RerankURL) == "" {
		return nil, nil
	}
	ranker, err := RankingService(cfg)
	if err != nil {
		return nil, err
	}
	d, ok := llm.InquirerOf(ranker)
	if !ok {
		return nil, nil
	}
	return librarian.NewEvaluator(d), nil
}

// RankingService is the provider itself, unwrapped: the thing that speaks the ranking
// service's own seam, a query and passages in and a score per passage out. Judge wraps it
// for the store (search.Sending); this is for the callers that need the seam the SERVICE
// takes rather than the one the stage takes — CanonicalizeJudgeState, which displaces the
// SERVER's evaluation state by sending the shipped request shape, and a diagnostic that
// probes the endpoint or records what it was asked. A set of candidates is not something
// any of those can build.
func RankingService(cfg Config) (llm.Ranker, error) {
	return llm.NewRanker(llm.LLMConfig{
		Provider:       resolvedRerankProvider(cfg),
		BaseURL:        cfg.RerankURL,
		Model:          cfg.RerankModel,
		Project:        cfg.RerankProject,
		RequestTimeout: cfg.RequestTimeout,
	})
}
