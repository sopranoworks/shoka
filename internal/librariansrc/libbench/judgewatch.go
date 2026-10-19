package libbench

// What the store says about the ranking judge, and how a trial hears it.
//
// # The silence this closes
//
// `f2c00758` made a judge that stops answering a `Warn` carrying `calls` and `degraded`,
// so that "a configured judge that silently stopped answering" stopped being
// indistinguishable from one that was never configured. It lands in
// `internal/storage.FSGitStorage.noteJudgeOutcome`, which writes through `s.log()`.
//
// `FSGitStorage.Logger()` returns `slog.New(slog.DiscardHandler)` when nothing set a
// logger, and until 2026-08-28 nothing here set one. That silence was **defaulted, not
// deliberate**: this package hands `discardLogger()` to the librarian (bench.go) and to the
// corpus, in both cases explicitly and with a reason — a trial reads structural facts from
// `Result.Trace`, not from logs — and the store simply never came up. So five live gates
// ranked with a cross-encoder and could not say whether it had been asked, and the run
// report for `93ff89a` had to record that the absence of the Warn was evidence of nothing.
//
// # What else becomes audible: nothing
//
// A store logs a great deal — `emit` writes an Info line per git commit, and a corpus build
// writes a hundred and fifty documents — so handing it a real logger would bury the line
// this is for. `judgeWatch` is not a logger for the store; it is a listener for one fact. It
// keeps the judge records and drops every other record on the floor, so exactly one thing
// became audible and the rest of the store is as silent as it was.
//
// # Why the trial RECORD carries the outcome, and not a log the gate greps
//
// The directive's two options were a logger the gate reads and a field on `TrialRecord`.
// The record, for what a gate does with it: `runGateCase` already asserts on a
// `TrialRecord` — the grade, the leak flags, the citations — and a judge that refused is a
// fact about the trial that produced the answer, exactly like the citations beside it. A
// gate reading log text would be parsing prose to decide a verdict, and every consumer of a
// trial that is not a gate — the bench runner's rows, the replay records, a diagnostic's
// table — would still be unable to see it.
//
// The fact is not stated twice. `noteJudgeOutcome` remains its only producer; this is the
// wire it travels on, and nothing else in this package reads that logger.

import (
	"context"
	"log/slog"
	"strings"
	"sync"
)

// judgeRecordPrefix is the message the store writes about the ranking judge, at both
// levels: Warn when it would not answer, Debug when it did.
//
// It is a string shared with `internal/storage/hybrid_search.go` and nothing enforces the
// coupling at compile time. What enforces it is a test that drives a real search through a
// real store with a refusing judge and requires this to have heard it
// (`TestARefusingJudgeReachesTheTrialRecord`), so a rename on either side is red rather
// than a quietly empty column.
const judgeRecordPrefix = "hybrid search: the ranking judge"

// JudgeOutcome is what a trial's searches did with the ranking judge, summed over every
// search the trial made.
type JudgeOutcome struct {
	// Calls is how many times the judge was asked across the trial's searches.
	Calls int
	// Refusals is how many of those it would not answer. The fused order stands in
	// that case, so the answer is unaffected and the refusal is invisible in it.
	Refusals int
	// Error is the last cause reported with a refusal, verbatim from the store.
	Error string
}

// Asked reports whether the judge was reached at all.
func (o JudgeOutcome) Asked() bool { return o.Calls > 0 }

// judgeWatch is the slog.Handler the trial's store writes to. It is safe for concurrent
// use: a store's searches run under the caller's goroutines and its worker's.
type judgeWatch struct {
	mu  sync.Mutex
	out JudgeOutcome
}

// Enabled is true at every level, because the two records this listens for are at two
// levels and the Debug one is the "it answered" half. Everything it lets through and does
// not want is dropped in Handle.
func (w *judgeWatch) Enabled(context.Context, slog.Level) bool { return true }

func (w *judgeWatch) Handle(_ context.Context, r slog.Record) error {
	if !strings.HasPrefix(r.Message, judgeRecordPrefix) {
		return nil
	}
	var calls, degraded int
	var errText string
	r.Attrs(func(a slog.Attr) bool {
		switch a.Key {
		case "calls":
			calls = int(a.Value.Int64())
		case "degraded":
			degraded = int(a.Value.Int64())
		case "error":
			errText = a.Value.String()
		}
		return true
	})
	w.mu.Lock()
	defer w.mu.Unlock()
	w.out.Calls += calls
	w.out.Refusals += degraded
	if degraded > 0 && errText != "" {
		w.out.Error = errText
	}
	return nil
}

// WithAttrs and WithGroup return the same listener: it reads the record's own attributes
// and has no state to scope. A handler that returned a copy here would collect a subset of
// the records into a value nobody reads.
func (w *judgeWatch) WithAttrs([]slog.Attr) slog.Handler { return w }
func (w *judgeWatch) WithGroup(string) slog.Handler      { return w }

// Outcome is what it heard.
func (w *judgeWatch) Outcome() JudgeOutcome {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.out
}
