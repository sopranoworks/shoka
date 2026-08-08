// Package librarian is the reusable, constraint-bearing LLM query module
// behind the ask_the_librarian MCP tool (backlog B-73). An internal "librarian"
// LLM reads a large corpus through a read-only, root-confined, ignore-filtered,
// symlink-skipping tool set and returns only the ANSWER, so the calling agent's
// context is never filled with the corpus.
//
// This is the Stages 0-2 vertical slice (per the design report): the LLM-client
// seam (pkg/librarian/llm), the constraint kernel (guard.go + ignore.go), and a
// read+list tool set + tool-call loop proven end-to-end against local ollama.
// There is deliberately NO search tool, NO Shoka index/data-source adapter, NO
// MCP registration, and NO result cache yet — those are later stages.
//
// pkg/librarian imports no internal/storage, internal/config, internal/ui, and
// no go-git (the dependency-free IgnoreMatcher keeps the archlint boundary
// green).
package librarian

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// systemPrompt instructs the internal librarian LLM. The constraints it
// describes are advisory framing only — actual enforcement is in the Go guard
// that wraps every tool dispatch (B-49), not in this text.
const systemPrompt = "You are a librarian answering questions about a corpus of files. " +
	"Use the 'search' tool to find relevant files by content, the 'list' tool to " +
	"discover files, and the 'read' tool to read them. " +
	"The search tool automatically reads the top results and includes their content " +
	"in the response — use that content to answer directly. Use 'read' for files not " +
	"in the top results or to read a specific section via offset/limit. " +
	"Your answer must be based on file content, not on search result titles alone. " +
	"Be concise and answer the question directly. When multiple " +
	"documents are relevant, list all of them with a brief description of each — do not " +
	"narrow to a single answer when several candidates exist. " +
	"The corpus accumulates over time. Each search result is shown with its date " +
	"(a `[dated YYYY-MM-DD]` annotation on read files, and a `(dated YYYY-MM-DD)` field " +
	"on other results), and a later document may update, correct, or reverse an earlier " +
	"one. Beside the date, a result may carry its position in time among the results of " +
	"that same search — `newest of 10`, `3rd newest of 10` — which orders documents that " +
	"share a date; results with the same position are documents the corpus does not " +
	"order. That position states when a document was written relative to the others, " +
	"nothing more: it is not itself a statement that one document corrects another. " +
	"When two or more documents describe the SAME fact or decision at different " +
	"dates, treat the most recently dated document as the current state. State that the " +
	"fact CHANGED — and in which direction (that X replaced Y) — ONLY if you have actually " +
	"read the document that records the change, and cite that document; do not assert a " +
	"direction of supersession that no document you read establishes. If you have not read " +
	"a document recording the change, report what the most recent document you read says " +
	"and note that earlier documents disagree, rather than inventing which superseded " +
	"which. If a more-recently dated result bearing on the " +
	"question was not already read for you, read it before answering rather than relying " +
	"only on older documents. Do not present a superseded state as the current fact. This " +
	"does not override the guidance to list all genuinely distinct relevant documents — it " +
	"applies specifically when documents conflict about the same evolving fact: list them, " +
	"but make clear which is current and that the earlier state was superseded. " +
	"Include all relevant source " +
	"paths in your response. All access is read-only and confined to the corpus; some " +
	"paths may be refused."

// Request is one librarian query: a natural-language question over a corpus
// rooted at Root, with Root's contents filtered by IgnorePatterns (".git/" is
// always added by the guard). Corpus is the data source; when nil it defaults
// to a filesystem corpus rooted at Root (the fixture/debug path). Products
// inject their own Corpus (e.g. the Shoka index-backed adapter).
type Request struct {
	Question       string
	Root           string
	IgnorePatterns []string
	Corpus         Corpus
}

// ErrEmptySynthesis reports that the loop finished without an error but produced
// no answer — the model read the corpus and then said nothing usable, or said only
// artifacts that the strip pass removed entirely.
//
// It exists because an empty answer returned as a SUCCESS is indistinguishable, to
// a caller, from a corpus that genuinely has nothing to say. Observed on
// 2026-07-31: ask_the_librarian returned {"answer":"","sources":[…]} with correct
// sources, no error and no WARN, so nothing marked it as a failure. Retrieval had
// worked; only synthesis came back empty.
//
// Ask returns it WITH a populated Result — Calls, RawAnswer and Trace are all
// intact — so a caller can still report which sources were read and an operator can
// see from the trace which loop path produced nothing.
var ErrEmptySynthesis = errors.New("librarian: synthesis produced an empty answer")

// Result is the librarian's answer plus the trace of tool calls it made (the
// paths it read/listed and any refusals) — useful for callers and for the
// structural assertions in tests.
type Result struct {
	Answer    string // post-strip, post-citation-check
	RawAnswer string // pre-strip (as the model produced it)
	Calls     []ToolCall
	Trace     Trace // structural facts about how the answer was produced

	// Citations is every path written INTO the answer text, with what checking it
	// against the corpus established (see citations.go). It is a different thing from
	// the documents the run read: those are in Calls and are true by construction,
	// whereas these are the model's claims about what it is quoting, and 4 of 49 of
	// them were measured to name documents that do not exist.
	//
	// Nil when the answer cites nothing, or when nothing was read and so no extension
	// the corpus uses is known — in which case nothing is claimed about anything,
	// rather than everything being reported as verified.
	Citations []Citation
}

// Trace exposes structural facts about how Ask produced its answer — the same
// facts the tool-call loop and the strip pass already emit as debug/WARN logs,
// surfaced so callers (e.g. the config-bench) can read them without scraping slog.
// The logging is unchanged; this is an additive structured surface.
type Trace struct {
	Steps           int      // main-loop model round-trips (excludes any force-final pass)
	BudgetExhausted bool     // the step budget ran out before the model gave a final answer
	ForcedFinal     bool     // a force-final-answer synthesis pass was invoked
	MaxContextChars int      // peak approximate accumulated context size, in chars
	StripPatterns   []string // names of the strip patterns that fired (nil if none)

	// Context-budget facts (2026-07-31), so an overflow is diagnosable from one log
	// line instead of by reproduction.
	BudgetChars   int          // the admissible bound for retrieved material
	BudgetTokens  int          // the window the bound was derived from
	BudgetSource  BudgetSource // configured | table | probed | fallback
	AdmittedChars int          // retrieved material actually admitted
	Strategy      Strategy     // direct | tightened | reduced | refused

	// SearchExhausted reports that the loop stopped because its searches stopped
	// converging on anything, and Answer is therefore the honest statement of what
	// was searched and not found rather than a synthesis. It is a SUCCESSFUL outcome
	// — err is nil — and callers that need to tell the two apart branch on this.
	SearchExhausted bool

	// RetrievalConverged reports that the loop stopped because searching had stopped
	// surfacing new documents and it synthesised from what it held (served.go). It is
	// a successful outcome and is NOT SearchExhausted's opposite-signed twin: that one
	// says nothing was found, this one says everything findable already had been.
	RetrievalConverged bool

	// RerankCalls / RerankDegraded make a configured-but-silent reranker
	// distinguishable from an absent one. A degrade is invisible from the outside —
	// the query still succeeds, with the ranking it already had — so if it is not in
	// the trace it is nowhere.
	RerankCalls    int  // rerank attempts made (cache hits excluded)
	RerankDegraded int  // of those, attempts that fell back to the retrieval order
	RerankCrossEnc bool // the judge was a cross-encoder rather than the chat model

	// What the transcript held, and what it was spared. A Strategy of `refused`
	// reporting far more documents than DistinctDocs means the budget went on
	// duplicates rather than on material — the failure served.go exists to prevent,
	// left visible so a recurrence is readable instead of requiring a capture.
	DistinctDocs        int // documents admitted at least once
	Searches            int // searches issued
	RedundantAdmissions int // admissions suppressed as already held
	SuppressedChars     int // characters not re-sent (counted where the size was known)

	// Coverage is the per-search lexical coverage and CoverageRun the longest run of
	// consecutive uncovered searches — the statistic SearchExhausted is decided by.
	// They are surfaced for the same reason as every other field here: facts the loop
	// already logs, exposed so a caller reads them structurally instead of scraping
	// slog, and so the run length can be re-judged against a real distribution.
	Coverage    []SearchCoverage
	CoverageRun int

	ReduceDepth     int      // summarisation passes performed
	DroppedDocs     []string // paths admitted as a marker only
	DroppedChunks   int      // chunk-level drops reported by the corpus
	TruncatedChunks int      // pieces cut to fit
	TruncatedChars  int      // characters lost to those cuts

	// Overflow is the BACKEND's verdict on whether a reply was cut short by a token
	// limit, with whatever counts it supplied (2026-08-01). Distinct from the fields
	// above, which describe what SHOKA did: this is what the model reported back.
	// Its zero value means the backend said nothing, and must not be read as "the
	// response was complete".
	Overflow llm.Overflow

	// The blind correction (2026-08-04). When a query is not answered, Ask asks
	// again with a smaller budget rather than diagnosing why — see askOnce and
	// unansweredReason. These three record that, so the next failure is readable
	// from one log line instead of by reproduction.
	//
	// BudgetAttempts is 1 on the overwhelming majority of queries: nothing retried,
	// and the fields below are zero.
	BudgetAttempts     int    // loop runs performed, including the first (>= 1)
	BudgetReducedFrom  int    // the window the FIRST attempt used, when a retry happened
	BudgetReduceReason string // what was observed: empty-answer | overflow-error
}

// Librarian runs ask_the_librarian queries against an injected LLM client.
//
// The client is a SWAPPABLE reference, guarded by mu, so an operator-triggered
// config reload can replace it live (a new model/provider) without a restart.
// The model is captured inside the client at construction (the seam carries no
// per-call model), so a swap means installing a NEW client, not mutating a field
// — see SetClient. Ask snapshots the reference under the lock and releases it
// before the tool-call loop, so no lock ever spans an LLM round-trip and an
// in-flight Ask completes on the client it started with.
type Librarian struct {
	mu           sync.RWMutex
	client       llm.Client
	maxSteps     int
	classifier   Classifier // nil when not configured
	log          *slog.Logger
	systemSuffix string

	// contextTokens is the OPERATOR OVERRIDE, in tokens. It is first in the priority
	// order — an explicit statement always wins — and required by nothing. Zero
	// means unset, which is the normal case: the window is DERIVED from the backend.
	contextTokens int
	// fp identifies what the current window was determined FOR. A window belongs to
	// a (provider, base_url, model) triple; when the triple changes the number is
	// meaningless and must not survive.
	fp Fingerprint
	// derived is the window determined for fp, with its source. Zero means not yet
	// derived, and the floor applies until it is.
	derived       int
	derivedSource BudgetSource
	// corrected is a window the BACKEND stated in an overflow error, scoped to fp.
	// It outranks a derivation because it is the backend describing its own limit.
	corrected int
	// capped is a CEILING learned from experience, scoped to fp: the budget at which
	// this backend answered, after a larger one did not. It is set only when sending
	// less demonstrably fixed a query that had produced nothing — never on a guess
	// about why, and never from a number read out of a response.
	//
	// It exists because the only alternative on a backend that clamps silently is to
	// read the pinned prompt count as the window, and that is a rule about ONE
	// backend's failure mode: a server that refuses with 400 never reaches it, a
	// server reporting no usage never reaches it, and a prompt that legitimately ends
	// at the window reaches it wrongly. What Shoka can know blind is only that it
	// asked and was not answered, and that asking with less worked.
	capped int
	// rerankOn enables the search reranker. The zero value is therefore OFF, and
	// that is a measured decision, not caution.
	//
	// Reranking does what it was built to do: it moves the answering document into
	// the three auto-read slots on 6 of 13 measured phrasings against 3 for ranking
	// alone. But measured end to end it also REGRESSES SYNTHESIS. On the
	// temporal-same-day gate case, with the corrective document read in every run
	// either way, the answer was correct 3 of 3 with the reranker off and 0 of 3
	// with it on — two of those three came back empty. Retrieval improved and the
	// answer got worse. A librarian that finds the right document and then says
	// nothing is worse than one that finds it and answers.
	//
	// It also costs 2.5-5.5x the wall time of a question (measured: 1m18s becomes
	// 3m13s-7m27s), and it demotes: two of thirteen phrasings whose answer ranking
	// had already placed in the top three came back outside it, on both models
	// tested.
	//
	// So it ships, complete and tested, and OFF — available to an operator who
	// wants the recall and can absorb the cost, and not imposed on one who does not.
	// The mechanism behind the synthesis regression is not yet understood and is a
	// follow-up; until it is, ON is not a defensible default.
	rerankOn bool

	// crossEncoder, when non-nil, is the rerank endpoint the operator configured. It
	// is a THIRD API shape — neither chat nor embeddings — so it is its own client
	// with its own address, and its zero value is the whole of "not configured":
	// with none set, nothing about this librarian differs from before it existed.
	//
	// Setting one turns reranking ON for this librarian, because configuring a rerank
	// endpoint is the act of asking for reranking; there is no second flag to keep in
	// agreement with the first.
	crossEncoder CrossEncoder

	// notFoundOff disables the search-exhaustion detector. The zero value is
	// therefore ON, which is the intended state — the detector is what stops an
	// unanswerable question costing three attempts.
	//
	// The switch exists so the FAIL-OPEN path is real rather than notional: with it
	// set, no tracker is created, Trace.SearchExhausted is never true, the loop never
	// stops early, and the budget retry behaves exactly as 796f107 left it. Retrying
	// needlessly is the old behaviour; suppressing a retry that would have worked
	// would be a regression, so the failure direction is chosen deliberately.
	notFoundOff bool
}

// New builds a Librarian over an LLM client. maxSteps caps the tool-call loop's
// model round-trips (<= 0 falls back to a sensible default).
func New(client llm.Client, maxSteps int) *Librarian {
	return &Librarian{client: client, maxSteps: maxSteps}
}

// WithLogger attaches a structured logger for debug diagnostics of the
// tool-call loop. A nil logger (default) discards output.
func (l *Librarian) WithLogger(log *slog.Logger) *Librarian {
	l.log = log
	return l
}

// WithSystemSuffix appends text to the system prompt.
func (l *Librarian) WithSystemSuffix(s string) *Librarian {
	l.systemSuffix = s
	return l
}

// WithContextWindow sets the operator OVERRIDE and the model. tokens <= 0 leaves
// the override unset, which is the normal case — the window is then derived from
// the backend rather than declared.
func (l *Librarian) WithContextWindow(tokens int, model string) *Librarian {
	l.SetContextWindow(tokens, model)
	return l
}

// WithFingerprint records the full determining triple. Prefer it over
// WithContextWindow wherever the provider and endpoint are known: the floor AND the
// derivation both depend on them, and a model name alone cannot distinguish a
// hosted API from a local runtime.
func (l *Librarian) WithFingerprint(tokens int, fp Fingerprint) *Librarian {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.contextTokens = tokens
	l.setFingerprintLocked(fp)
	return l
}

// SetContextWindow swaps the override and the model live, for the same reason
// SetClient exists: a reload can change the model, and a window describing the
// previous one is worse than none.
func (l *Librarian) SetContextWindow(tokens int, model string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.contextTokens = tokens
	fp := l.fp
	fp.Model = model
	l.setFingerprintLocked(fp)
}

// SetFingerprint installs the full triple, re-deriving if it changed.
func (l *Librarian) SetFingerprint(fp Fingerprint) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.setFingerprintLocked(fp)
}

// Fingerprint returns the triple the current window belongs to.
func (l *Librarian) Fingerprint() Fingerprint {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.fp
}

// setFingerprintLocked applies CONSERVATIVE-FIRST: when the triple changes, every
// number determined for the old one is discarded at once and the budget falls to
// the new floor. It rises again only when a fresh derivation or a backend
// correction arrives.
//
// That ordering is what makes not blocking the first query safe. The two directions
// are not equally bad: a budget that is too SMALL is degraded — it may summarise
// material that would have fitted — while one that is too LARGE overflows the
// window, which is the failure this work exists to prevent. So the transient after
// a change is deliberately the small one.
func (l *Librarian) setFingerprintLocked(fp Fingerprint) {
	if fp == l.fp {
		return
	}
	l.fp = fp
	l.derived, l.derivedSource, l.corrected, l.capped = 0, "", 0, 0
}

// NoteOverflow records a window the BACKEND stated in an overflow error — the only
// mechanism correct by construction, and what makes an over-estimate self-correcting
// instead of repeatedly fatal.
//
// A zero window is ignored: a recognised-but-unparseable overflow narrows on the
// FACT and must never set a number. A correction carrying a different fingerprint is
// discarded, because a limit measured against one model says nothing about another.
func (l *Librarian) NoteOverflow(fp Fingerprint, windowTokens int) {
	if windowTokens <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if fp != l.fp {
		return
	}
	l.corrected = windowTokens
	// A stated number supersedes the experiential ceiling. This is the ONE path by
	// which a budget may rise, and it is the never-widen rule's exact exception: the
	// backend has described its own limit, which outranks Shoka's record of what it
	// happened to get away with.
	l.capped = 0
}

// noteCap records that this backend answered at windowTokens after failing to
// answer at more. It only ever LOWERS: a second, larger observation is not evidence
// that the first was wrong, and raising on one would undo the correction that just
// worked.
func (l *Librarian) noteCap(fp Fingerprint, windowTokens int) {
	if windowTokens <= 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if fp != l.fp {
		return
	}
	if l.capped == 0 || windowTokens < l.capped {
		l.capped = windowTokens
	}
}

// DeriveWindow asks the client for its window and installs it for the current
// fingerprint. Called at startup and after a fingerprint change. A client that does
// not implement llm.ContextWindower, or that fails, leaves the floor in place — it
// NEVER widens on a guess.
func (l *Librarian) DeriveWindow(ctx context.Context) {
	w, ok := l.currentClient().(llm.ContextWindower)
	if !ok {
		return
	}
	tokens, source, err := w.ContextWindow(ctx)
	if err != nil || tokens <= 0 {
		l.warnFallback(source, err)
		return
	}
	if BudgetSource(source) == SourceFallback {
		// The client answered, but with the floor and an honest admission that
		// nothing stated a window. That is a gap in what this backend exposes, and
		// an operator should learn it from a log line rather than from an answer
		// that was quietly composed against a small budget.
		l.warnFallback(source, nil)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.derived, l.derivedSource = tokens, BudgetSource(source)
	l.logger().Debug("librarian: context window derived",
		slog.Int("tokens", tokens), slog.String("source", source),
		slog.String("model", l.fp.Model), slog.String("base_url", l.fp.BaseURL))
}

// warnFallback reports, at WARN, that every source was asked and none stated a
// window. It names what was asked about so the gap is actionable without being an
// instruction: the model, the API style, and the floor now in use.
//
// This is deliberately not phrased as "set context_tokens". That override exists
// for someone who wants one, but it is not the expected configuration — a caller
// who chose a hosted or cloud model did so precisely to avoid having to know its
// window, and asking them for the number would put the design's gap on them.
func (l *Librarian) warnFallback(source string, err error) {
	fp := l.Fingerprint()
	attrs := []any{
		slog.String("model", fp.Model),
		slog.String("style", string(fp.Provider)),
		slog.String("base_url", fp.BaseURL),
		slog.String("source", source),
		slog.Int("floor_tokens", fp.Floor()),
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	l.logger().Warn("librarian: no source stated a context window; using the floor", attrs...)
}

// currentWindow resolves the window under the read lock, in priority order:
//
//  1. the OPERATOR OVERRIDE — an explicit statement always wins;
//  2. a BACKEND CORRECTION from an overflow error — the backend's own limit;
//  3. the DERIVED value — a blind read of the configured style's models
//     endpoint, or the published-name table;
//  4. the FLOOR for this kind of backend — never a guessed number.
//
// Nothing below the override may exceed what a backend actually stated. That is the
// never-widen-on-a-guess rule expressed as an ordering.
//
// The experiential CEILING (capped) is then applied over the result. It is not part
// of the ordering because it is not a rival source of the number — it is a bound on
// whatever the ordering produced, and it can only bring that number down. It applies
// over the override too: an operator who declared a window this backend does not
// answer at is describing an intention, and the failed query is describing what
// happened.
func (l *Librarian) currentWindow() windowSpec {
	l.mu.RLock()
	defer l.mu.RUnlock()
	var spec windowSpec
	switch {
	case l.contextTokens > 0:
		spec = windowSpec{tokens: l.contextTokens, source: SourceConfigured}
	case l.corrected > 0:
		spec = windowSpec{tokens: l.corrected, source: SourceCorrected}
	case l.derived > 0:
		src := l.derivedSource
		if src == "" {
			src = SourceFallback
		}
		spec = windowSpec{tokens: l.derived, source: src}
	default:
		spec = windowSpec{tokens: l.fp.Floor(), source: SourceFloor}
	}
	if l.capped > 0 && l.capped < spec.tokens {
		return windowSpec{tokens: l.capped, source: SourceCapped}
	}
	return spec
}

// WithClassifier returns the Librarian with the given classifier attached.
// Pass nil to leave the classifier unconfigured.
func (l *Librarian) WithClassifier(c Classifier) *Librarian {
	l.classifier = c
	return l
}

// Classifier returns the attached classifier, or nil if not configured.
func (l *Librarian) Classifier() Classifier {
	return l.classifier
}

// SetClient atomically swaps the live LLM client (e.g. after a config reload to a
// new model/provider). In-flight Ask calls already snapshotted the previous
// client and finish on it; the next Ask picks up the new one.
func (l *Librarian) SetClient(client llm.Client) {
	l.mu.Lock()
	l.client = client
	l.mu.Unlock()
}

// SetMaxSteps atomically swaps the tool-call loop budget. In-flight Ask calls
// already snapshotted the previous value; the next Ask picks up the new one.
func (l *Librarian) SetMaxSteps(n int) {
	l.mu.Lock()
	l.maxSteps = n
	l.mu.Unlock()
}

// MaxSteps returns the current tool-call loop budget.
func (l *Librarian) MaxSteps() int {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.maxSteps
}

// currentClient returns the live client reference under the read lock. The caller
// uses the returned value without holding the lock, so a concurrent SetClient can
// proceed and no lock spans the subsequent round-trips.
func (l *Librarian) currentClient() llm.Client {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.client
}

func (l *Librarian) logger() *slog.Logger {
	if l.log != nil {
		return l.log
	}
	return slog.New(discardHandler{})
}

type discardHandler struct{}

func (discardHandler) Enabled(context.Context, slog.Level) bool  { return false }
func (discardHandler) Handle(context.Context, slog.Record) error { return nil }
func (d discardHandler) WithAttrs([]slog.Attr) slog.Handler      { return d }
func (d discardHandler) WithGroup(string) slog.Handler           { return d }

// Ask answers a question over the request's corpus root. It builds a fresh
// guard + tool set for the root, runs the tool-call loop, and returns the
// answer and the call trace. The corpus bytes live only in the loop's
// conversation, which is discarded when Ask returns — that nesting is the
// feature (the caller's context never sees the corpus).
//
// # Not answered means ask again with less
//
// A query that produces no answer is retried at a smaller budget, up to
// maxBudgetRetries times, before Ask returns. That is deliberately a response to
// what Shoka can observe — it asked and was not answered — and not to any theory
// about why. It is therefore correct against a backend that refuses an oversized
// request, one that clamps it silently, and one that clamps and reports nothing:
// all three produce the same observable, and sending less is the right answer to
// all three. A backend that fails for an unrelated reason is NOT retried
// (unansweredReason), and a backend that answers normally never reaches this at all.
func (l *Librarian) Ask(ctx context.Context, req Request) (Result, error) {
	guard := NewGuard(req.Root, req.IgnorePatterns)
	corpus := req.Corpus
	if corpus == nil {
		corpus = NewFSCorpus(req.Root)
	}
	// Reranking is one extra model round-trip per DISTINCT search. It is the only
	// measured intervention that reaches the auto-read set, and it is also the
	// dominant cost of a question — see rerank.go for both numbers.
	var rr *reranker
	if ce := l.currentCrossEncoder(); ce != nil {
		rr = newCrossEncoderReranker(ce, req.Question, l.logger())
	} else if l.RerankEnabled() {
		rr = newReranker(l.currentClient(), req.Question, l.logger())
	}
	// The corpus may accept a per-document cap (Layer 1). Optional: a corpus that
	// does not implement it still works, and the bound still holds at admission.
	budgeted, _ := corpus.(BudgetedCorpus)
	// Snapshot the swappable references before the loop so a concurrent
	// SetClient/SetMaxSteps never affects this in-flight call.
	sp := systemPrompt
	if l.systemSuffix != "" {
		sp += " " + l.systemSuffix
	}

	first := l.currentWindow()
	window := first
	reason := ""
	for attempt := 0; ; attempt++ {
		// The tracker and the tool set are built PER ATTEMPT. A retry re-runs the loop
		// from an empty transcript, so its searches start from an empty seen-set too;
		// carrying the previous attempt's paths over would make the second attempt
		// look consolidated purely because the first had already returned everything.
		sx := l.newSearchExhaustion()
		// The served-passage memo is per attempt for the same reason the tracker is:
		// a retry starts from an empty transcript, so nothing has been served yet.
		mem := newServedMemo()
		tools := buildTools(guard, corpus, rr, sx, mem)
		res, err := l.askOnce(ctx, sp, req.Question, tools, window, budgeted, sx, mem, corpus, guard)
		res.Trace.BudgetAttempts = attempt + 1
		res.Trace.RerankCalls, res.Trace.RerankDegraded = rr.stat()
		res.Trace.RerankCrossEnc = rr != nil && rr.ce != nil
		if attempt > 0 {
			res.Trace.BudgetReducedFrom = first.tokens
			res.Trace.BudgetReduceReason = reason
		}
		if err == nil {
			// Installing the ceiling only on a retry that SUCCEEDED is what keeps an
			// unrelated failure from shrinking the budget permanently: a backend that
			// was merely slow or broken is not fixed by sending less, so it never gets
			// here. A refusal is excluded for the same reason — Layer 3 declining to
			// answer is not evidence that the smaller budget works.
			// A window the backend STATED needs no experiential ceiling on top of it;
			// it is already the authoritative number, and recording a cap equal to it
			// would only blur what `capped` means.
			if attempt > 0 && res.Trace.Strategy != StrategyRefused && window.source != SourceCorrected {
				l.noteCap(l.Fingerprint(), window.tokens)
				l.logger().Warn("librarian: answered after reducing the budget; capping it for this backend",
					slog.String("reason", reason),
					slog.Int("from_tokens", first.tokens),
					slog.String("from_source", string(first.source)),
					slog.Int("to_tokens", window.tokens),
					slog.Int("attempts", attempt+1))
			}
			return res, nil
		}
		reason = unansweredReason(err)
		if reason == "" || attempt >= maxBudgetRetries {
			return res, err
		}
		// THE GATE (2026-08-05). An empty answer is evidence that the budget was too
		// large ONLY when retrieval was consolidating normally. When the searches had
		// already stopped converging, the same empty answer is evidence that there was
		// nothing to find, and the budget is not implicated at all — sending less
		// cannot make an absent fact present, and the recorded failure spent three
		// attempts and 11m26s proving that.
		//
		// The two are NOT distinguishable from the failure itself: a genuine
		// over-large context also runs its steps out, also forces a final, and also
		// returns ErrEmptySynthesis. They separate on the retrieval that preceded it,
		// and both recorded runs where this correction fired CORRECTLY score a longest
		// low run of 0, so the gate keeps every case the correction was built for.
		//
		// `overflow-error` is deliberately not gated: a classified overflow is the
		// backend stating something about size, which is direct evidence and needs no
		// corroboration from the retrieval trace.
		//
		// Fails OPEN: with the detector disabled, SearchExhausted is never set and this
		// branch is unreachable, leaving the retry exactly as 796f107 wrote it.
		if reason == "empty-answer" && res.Trace.SearchExhausted {
			l.logger().Warn("librarian: empty answer after the searches stopped converging; not retrying with less",
				slog.Int("budget_tokens", window.tokens),
				slog.String("budget_source", string(window.source)),
				slog.Int("attempt", attempt+1))
			return res, err
		}
		next := l.reducedWindow(window)
		if next.tokens <= 0 || next.tokens >= window.tokens {
			// Already as small as this backend's floor allows. Report the failure
			// rather than spending another round-trip on the same budget.
			return res, err
		}
		l.logger().Warn("librarian: no answer at this budget; asking again with less",
			slog.String("reason", reason),
			slog.Int("budget_tokens", window.tokens),
			slog.String("budget_source", string(window.source)),
			slog.Int("next_tokens", next.tokens),
			slog.String("next_source", string(next.source)),
			slog.Int("attempt", attempt+1),
			slog.Int("max_attempts", maxBudgetRetries+1))
		window = next
	}
}

// maxBudgetRetries bounds the reduction. Each attempt's window is strictly smaller
// than the last (reducedWindow returns the floor at worst, and Ask stops when the
// next value is not smaller), so the sequence is finite by construction; this fixed
// count bounds it in round-trips as well, which is what a caller waiting on a slow
// backend actually cares about. Two retries take a window down by a factor of four,
// which covers every over-derivation observed — 131,072 against a served 65,536 is
// corrected by the first.
const maxBudgetRetries = 2

// unansweredReason names what was observed, or "" when the failure is not one that
// sending less could fix.
//
// The distinction is the whole of §3.5: a transport error, a timeout, a 500 or a
// dead backend all return an error, and none of them is evidence that the budget is
// too large. Only two observations qualify, and neither requires knowing anything
// about the backend:
//
//   - Shoka asked for an answer and got nothing (ErrEmptySynthesis);
//   - the backend refused the request for being too long (ClassifyOverflow).
func unansweredReason(err error) string {
	switch {
	case errors.Is(err, ErrEmptySynthesis):
		return "empty-answer"
	case func() bool { _, ok := llm.ClassifyOverflow(err); return ok }():
		return "overflow-error"
	default:
		return ""
	}
}

// reducedWindow picks the next attempt's window.
//
// A number the backend STATED during the failed attempt wins: the error oracle has
// already installed it, so currentWindow returns it, and it is the backend
// describing its own limit rather than Shoka guessing. Otherwise halve — the one
// reduction that needs no theory of why the last attempt failed. The floor is the
// stopping point; below it the budget stops being a budget.
func (l *Librarian) reducedWindow(prev windowSpec) windowSpec {
	if s := l.currentWindow(); s.tokens > 0 && s.tokens < prev.tokens {
		return s
	}
	next := windowSpec{tokens: prev.tokens / 2, source: SourceCapped}
	if floor := l.Fingerprint().Floor(); next.tokens < floor {
		next = windowSpec{tokens: floor, source: SourceFloor}
	}
	return next
}

// askOnce is one full run of the tool-call loop at a given window, plus everything
// that reads its result: the strip pass, the error oracle, the trace, and the
// empty-answer contract. Ask calls it once per attempt.
func (l *Librarian) askOnce(ctx context.Context, sp, question string, tools []tool, window windowSpec, budgeted BudgetedCorpus, sx *searchExhaustion, mem *servedMemo, corpus Corpus, guard *Guard) (Result, error) {
	answer, calls, lt, err := runLoop(ctx, l.currentClient(), sp, question, tools, l.MaxSteps(), window, budgeted, sx, mem, l.logger())
	// The statistic is logged on EVERY question, including — especially — when it does
	// not fire. The threshold was set from one model family on two corpora, and the
	// separation it rests on is a margin of one search in each direction; the only way
	// to know whether that margin holds elsewhere is to be able to read the values off
	// a real deployment rather than to assume they transfer.
	cov, covRun, fired := sx.stat()
	// Logged on EVERY question, including when coverage is full. The distribution is what
	// lets the run length be re-judged on a new corpus rather than assumed from the
	// planted one, and a signal logged only when it looks interesting cannot be watched.
	if len(cov) > 0 {
		l.logger().Info("librarian: lexical coverage",
			slog.String("question", truncate(question, 160)),
			slog.String("per_search", formatCoverage(cov)),
			slog.Int("searches", len(cov)),
			slog.Int("uncovered_searches", countUncovered(cov)),
			slog.Int("longest_uncovered_run", covRun),
			slog.Int("fires_at", uncoveredRun),
			slog.Bool("fired", fired))
	}
	stripped, removals := stripModelArtifactsReport(answer)
	// Names of the strip patterns that fired, in order — reused by both the WARN
	// below and the structured Result.Trace. Nil when nothing was stripped.
	var patterns []string
	// Stripping is invisible to the tool caller (only RawAnswer keeps the removed
	// bytes), so whenever a pattern actually removes content, WARN — naming WHICH
	// pattern(s) fired and previewing what they took — so this class of silent data
	// loss stays debuggable from the logs (standing requirement from commit
	// 767f614). A clean answer strips nothing and logs nothing.
	if len(removals) > 0 {
		patterns = make([]string, len(removals))
		var removed []string
		total := 0
		for i, r := range removals {
			patterns[i] = r.Pattern
			removed = append(removed, r.Removed...)
			total += len(r.Removed)
		}
		preview := strings.Join(removed, " ")
		if len(preview) > 200 {
			preview = preview[:200] + "…"
		}
		l.logger().Warn("librarian: stripped model artifacts from answer",
			slog.String("patterns", strings.Join(patterns, ",")),
			slog.Int("removed_count", total),
			slog.String("removed_preview", preview))
		l.logger().Debug("librarian: stripped model artifacts (full raw)",
			slog.String("raw_answer", answer))
	}
	// The error oracle: when the backend refused the request and STATED its limit,
	// that number is authoritative — it is the backend describing itself — so install
	// it for the current fingerprint. A recognised-but-unparseable overflow carries
	// no number and correctly installs none.
	if o, isOverflow := llm.ClassifyOverflow(err); isOverflow {
		l.NoteOverflow(l.Fingerprint(), o.WindowTokens)
	}
	// A window a backend STATES on a successful response is installed on the same
	// terms as one stated in an error. No backend measured so far does this, which
	// is why the field is usually zero.
	//
	// What is deliberately NOT done here: promoting Overflow.PromptTokens. On a
	// backend that clamps silently the pinned prompt count LOOKS like the window,
	// and reading it as one would encode that backend's failure mode — a backend
	// that refuses never supplies it, a backend reporting no usage never supplies
	// it, and a prompt that legitimately ends at the window supplies it while
	// nothing is wrong. The count is a statement about the REQUEST ("I processed N
	// tokens of what you sent"); "therefore the window is N" is an inference about
	// the BACKEND, and it is sound only if the backend clamps. Ask corrects by
	// asking again with less instead, which needs none of that.
	if lt.Overflow.WindowTokens > 0 {
		l.NoteOverflow(l.Fingerprint(), lt.Overflow.WindowTokens)
	}

	// Check the paths the ANSWER cites against the corpus, after stripping (so a path
	// inside a harmony artifact is never checked or marked) and before the Result is
	// built. A fabricated citation is decidable in one lookup and must not leave here
	// looking like a real one.
	stripped, cites := verifyCitations(ctx, corpus, guard, stripped, readPaths(calls), l.logger())

	res := Result{
		Answer:    stripped,
		RawAnswer: answer,
		Calls:     calls,
		Citations: cites,
		Trace: Trace{
			Steps:           lt.Steps,
			BudgetExhausted: lt.BudgetExhausted,
			ForcedFinal:     lt.ForcedFinal,
			MaxContextChars: lt.MaxContextChars,
			SearchExhausted: lt.SearchExhausted,
			Coverage:        cov,
			CoverageRun:     covRun,
			StripPatterns:   patterns,

			RetrievalConverged:  lt.RetrievalConverged,
			DistinctDocs:        lt.DistinctDocs,
			Searches:            lt.Searches,
			RedundantAdmissions: lt.RedundantAdmissions,
			SuppressedChars:     lt.SuppressedChars,

			BudgetChars:     lt.Budget.AdmissibleChars,
			BudgetTokens:    lt.Budget.WindowTokens,
			BudgetSource:    lt.Budget.Source,
			AdmittedChars:   lt.AdmittedChars,
			Strategy:        lt.Strategy,
			ReduceDepth:     lt.ReduceDepth,
			DroppedDocs:     lt.DroppedDocs,
			DroppedChunks:   lt.DroppedChunks,
			TruncatedChunks: lt.TruncatedChunks,
			TruncatedChars:  lt.TruncatedChars,
			Overflow:        lt.Overflow,
		},
	}
	// A backend-reported truncation is worth a line on its own: it means the model
	// did not see everything that was sent, which the budget fields alone would not
	// reveal (they describe what Shoka admitted, not what survived the backend).
	if lt.Overflow.Truncated == llm.Yes {
		l.logger().Warn("librarian: the backend reported a truncated reply",
			slog.String("overflow", lt.Overflow.String()),
			slog.Int("budget_chars", lt.Budget.AdmissibleChars),
			slog.Int("admitted_chars", lt.AdmittedChars),
			slog.String("strategy", string(lt.Strategy)))
	}
	// Whenever the budget changed what the model saw, say so — an answer built from
	// truncated or summarised material must not be indistinguishable from one built
	// from the whole corpus.
	if lt.Strategy != StrategyDirect {
		l.logger().Warn("librarian: context budget engaged",
			slog.String("strategy", string(lt.Strategy)),
			slog.Int("budget_chars", lt.Budget.AdmissibleChars),
			slog.Int("budget_tokens", lt.Budget.WindowTokens),
			slog.String("budget_source", string(lt.Budget.Source)),
			slog.Int("admitted_chars", lt.AdmittedChars),
			slog.Int("reduce_depth", lt.ReduceDepth),
			slog.Int("dropped_docs", len(lt.DroppedDocs)),
			slog.String("dropped_paths", strings.Join(lt.DroppedDocs, ",")),
			slog.Int("truncated_chunks", lt.TruncatedChunks),
			slog.Int("truncated_chars", lt.TruncatedChars),
			slog.String("overflow", lt.Overflow.String()))
	}
	// An empty answer is a FAILURE, not a successful empty result. Both loop paths
	// that can produce one — an empty mid-loop reply whose forced synthesis is also
	// empty, and budget exhaustion whose forced synthesis and intermediate-text
	// fallback are both empty — return ("", nil) from runLoop, so without this the
	// caller receives {"answer":""} and cannot tell anything went wrong. Report it,
	// and carry the trace in the log so WHICH path produced nothing is visible
	// without reproducing the query.
	//
	// The Result is returned fully populated alongside the error: Calls still names
	// the sources that were read (retrieval typically succeeded — it is synthesis
	// that failed), and RawAnswer keeps any pre-strip text.
	if err == nil && strings.TrimSpace(stripped) == "" {
		l.logger().Warn("librarian: synthesis produced an empty answer",
			slog.Int("steps", lt.Steps),
			slog.Bool("budget_exhausted", lt.BudgetExhausted),
			slog.Bool("forced_final", lt.ForcedFinal),
			slog.Int("max_context_chars", lt.MaxContextChars),
			slog.Int("tool_calls", len(calls)),
			slog.Int("raw_answer_len", len(answer)),
			slog.String("strip_patterns", strings.Join(patterns, ",")))
		return res, ErrEmptySynthesis
	}
	return res, err
}

// SetNotFoundDetection turns the search-exhaustion detector on or off. It is ON by
// default. Turning it off restores the pre-2026-08-05 behaviour exactly: an
// unanswerable question runs its steps out and the budget correction retries at
// successively smaller windows.
func (l *Librarian) SetNotFoundDetection(on bool) {
	l.mu.Lock()
	l.notFoundOff = !on
	l.mu.Unlock()
}

// NotFoundDetectionEnabled reports whether the detector will run.
func (l *Librarian) NotFoundDetectionEnabled() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return !l.notFoundOff
}

// newSearchExhaustion returns the per-attempt tracker, or nil when detection is off.
// A nil tracker is inert at every call site, which is what makes the gate fail open by
// construction rather than by a branch someone has to remember.
func (l *Librarian) newSearchExhaustion() *searchExhaustion {
	if !l.NotFoundDetectionEnabled() {
		return nil
	}
	return newSearchExhaustion()
}

// SetRerank turns the search reranker on or off. It is OFF by default — see the
// rerankOn field for the measurements behind that, in particular the synthesis
// regression that is the reason it is not on.
func (l *Librarian) SetRerank(on bool) {
	l.mu.Lock()
	l.rerankOn = on
	l.mu.Unlock()
}

// SetCrossEncoder installs (or, with nil, removes) the rerank endpoint. Installing one
// turns reranking on for this librarian; removing it restores the previous state exactly.
func (l *Librarian) SetCrossEncoder(ce CrossEncoder) {
	l.mu.Lock()
	l.crossEncoder = ce
	l.mu.Unlock()
}

func (l *Librarian) currentCrossEncoder() CrossEncoder {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.crossEncoder
}

// RerankEnabled reports whether the search reranker will run.
func (l *Librarian) RerankEnabled() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.rerankOn || l.crossEncoder != nil
}
