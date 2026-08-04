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
	"one. When two or more documents describe the SAME fact or decision at different " +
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
	Answer    string // post-strip (control tokens removed)
	RawAnswer string // pre-strip (as the model produced it)
	Calls     []ToolCall
	Trace     Trace // structural facts about how the answer was produced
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
	BudgetChars     int          // the admissible bound for retrieved material
	BudgetTokens    int          // the window the bound was derived from
	BudgetSource    BudgetSource // configured | table | probed | fallback
	AdmittedChars   int          // retrieved material actually admitted
	Strategy        Strategy     // direct | tightened | reduced | refused
	ReduceDepth     int          // summarisation passes performed
	DroppedDocs     []string     // paths admitted as a marker only
	DroppedChunks   int          // chunk-level drops reported by the corpus
	TruncatedChunks int          // pieces cut to fit
	TruncatedChars  int          // characters lost to those cuts

	// Overflow is the BACKEND's verdict on whether a reply was cut short by a token
	// limit, with whatever counts it supplied (2026-08-01). Distinct from the fields
	// above, which describe what SHOKA did: this is what the model reported back.
	// Its zero value means the backend said nothing, and must not be read as "the
	// response was complete".
	Overflow llm.Overflow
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
	l.derived, l.derivedSource, l.corrected = 0, "", 0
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
		l.logger().Debug("librarian: context window not determinable; keeping the floor",
			slog.String("source", source), slog.Any("error", err))
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.derived, l.derivedSource = tokens, BudgetSource(source)
	l.logger().Debug("librarian: context window derived",
		slog.Int("tokens", tokens), slog.String("source", source),
		slog.String("model", l.fp.Model), slog.String("base_url", l.fp.BaseURL))
}

// provisional reports whether a window source is a placeholder rather than a
// statement about the RUNNING configuration. Only two are: the per-kind floor,
// which means nothing answered, and the clamped ceiling, which means the backend
// described the model but not the runner serving it.
//
// This distinction exists because a provisional value is not self-correcting. It
// can only be replaced by asking again.
func provisional(src BudgetSource) bool {
	return src == SourceFloor || src == SourceCeiling || src == SourceFallback
}

// refreshProvisionalWindow re-derives the window when, and only when, the current
// one is provisional, and installs the result if it is an improvement. It reports
// whether it changed anything.
//
// It exists because a local runtime reports the loaded RUNNER's window, and a model
// that is not resident has no runner: /api/ps has no entry for it, the derivation
// falls through to /api/show's trained length, and that is clamped to the floor.
// Deriving once at startup therefore pins a 16x under-estimate for the life of the
// process whenever the model happens to be unloaded at that moment — which, for a
// librarian used intermittently against a runtime that unloads on an idle timer, is
// the normal case rather than the edge one (2026-08-04 investigation §3).
//
// Asking again is the whole fix, and it is safe by construction: the ordering in
// currentWindow is unchanged, so an operator override and a backend correction both
// still outrank whatever this finds, and a re-derivation that learns nothing (or
// learns the same provisional answer) leaves the existing value alone. It never
// widens on a guess — it only replaces a placeholder with something the backend
// stated about the configuration it is actually running.
func (l *Librarian) refreshProvisionalWindow(ctx context.Context) (windowSpec, bool) {
	before := l.currentWindow()
	if !provisional(before.source) {
		return before, false
	}
	l.DeriveWindow(ctx)
	after := l.currentWindow()
	if after.source == before.source && after.tokens == before.tokens {
		return after, false
	}
	l.logger().Debug("librarian: provisional context window replaced",
		slog.Int("was_tokens", before.tokens), slog.String("was_source", string(before.source)),
		slog.Int("now_tokens", after.tokens), slog.String("now_source", string(after.source)))
	return after, true
}

// currentWindow resolves the window under the read lock, in priority order:
//
//  1. the OPERATOR OVERRIDE — an explicit statement always wins;
//  2. a BACKEND CORRECTION from an overflow error — the backend's own limit;
//  3. the DERIVED value — models.get, /api/ps, or the published-name table;
//  4. the FLOOR for this kind of backend — never a guessed number.
//
// Nothing below the override may exceed what a backend actually stated. That is the
// never-widen-on-a-guess rule expressed as an ordering.
func (l *Librarian) currentWindow() windowSpec {
	l.mu.RLock()
	defer l.mu.RUnlock()
	switch {
	case l.contextTokens > 0:
		return windowSpec{tokens: l.contextTokens, source: SourceConfigured}
	case l.corrected > 0:
		return windowSpec{tokens: l.corrected, source: SourceCorrected}
	case l.derived > 0:
		src := l.derivedSource
		if src == "" {
			src = SourceFallback
		}
		return windowSpec{tokens: l.derived, source: src}
	default:
		return windowSpec{tokens: l.fp.Floor(), source: SourceFloor}
	}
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
	if l.RerankEnabled() {
		rr = newReranker(l.currentClient(), req.Question, l.logger())
	}
	tools := buildTools(guard, corpus, rr)
	// The corpus may accept a per-document cap (Layer 1). Optional: a corpus that
	// does not implement it still works, and the bound still holds at admission.
	budgeted, _ := corpus.(BudgetedCorpus)
	// Snapshot the swappable references before the loop so a concurrent
	// SetClient/SetMaxSteps never affects this in-flight call.
	sp := systemPrompt
	if l.systemSuffix != "" {
		sp += " " + l.systemSuffix
	}
	// A window derived at startup may have been taken while the model was not
	// resident, in which case it is a placeholder. Retry it here — the model may
	// have been loaded by anything since — and again inside the loop once this
	// query's own first call has certainly loaded it.
	window, _ := l.refreshProvisionalWindow(ctx)
	answer, calls, lt, err := runLoop(ctx, l.currentClient(), sp, req.Question, tools, l.MaxSteps(), window, budgeted, l.refreshProvisionalWindow, l.logger())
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
	// The silent path: ollama truncates with HTTP 200 rather than erroring, and
	// reports the served window as the pinned prompt count. That is a number the
	// BACKEND supplied, so it may be installed — unlike anything inferred.
	if lt.Overflow.WindowTokens > 0 {
		l.NoteOverflow(l.Fingerprint(), lt.Overflow.WindowTokens)
	}

	res := Result{
		Answer:    stripped,
		RawAnswer: answer,
		Calls:     calls,
		Trace: Trace{
			Steps:           lt.Steps,
			BudgetExhausted: lt.BudgetExhausted,
			ForcedFinal:     lt.ForcedFinal,
			MaxContextChars: lt.MaxContextChars,
			StripPatterns:   patterns,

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

// SetRerank turns the search reranker on or off. It is OFF by default — see the
// rerankOn field for the measurements behind that, in particular the synthesis
// regression that is the reason it is not on.
func (l *Librarian) SetRerank(on bool) {
	l.mu.Lock()
	l.rerankOn = on
	l.mu.Unlock()
}

// RerankEnabled reports whether the search reranker will run.
func (l *Librarian) RerankEnabled() bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.rerankOn
}
