package librarian

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// The evaluation an answer leaves with (2026-10-20).
//
// # What this replaces
//
// The citation check used to turn what it found into a verdict — Citation.Fabricated, written
// by rules that grew a case at a time: a name the answer reproduced, a name the material
// mentions, a range's shortened end, a placeholder. Each new answer could need another, and
// the verdict was also written into the answer's text. None of that is here any more. The
// machine keeps the FACTS it can establish cheaply for each name the answer writes (the
// Citation statuses), and the decision model judges, last, from the answer and those facts.
//
// # What is evaluated, and only that
//
// Whether the answer names, AS A SOURCE, a file that does not exist. Reading a range, a count
// or a placeholder as a set of real files is not asked; if that is wanted it is a reviewer's
// pass and not a rule here.
//
// # What it is not
//
// It does not loop and it does not block. The answer is returned as it was written, with the
// probability the decision model gave, and the client decides what to do with it. No
// threshold is chosen here: Evaluation.Option names the option with the higher probability,
// and the probabilities go back beside it.
//
// # When there is none
//
// If no decision model is installed, or its request fails, the answer goes back with no
// Evaluation and Result.EvaluationAbsent saying which. The answer is not delayed beyond the
// one request and is never refused for it.

// The two options of the question, and the ids a reply is keyed by.
const (
	// EvaluationNamesMissingFile is the option: the answer names, as a source, a file that does
	// not exist.
	EvaluationNamesMissingFile = "names_missing_file"
	// EvaluationNamesOnlyExistingFiles is the other: it names none that does not exist.
	EvaluationNamesOnlyExistingFiles = "names_only_existing_files"
)

// Why a Result carries no Evaluation.
const (
	// EvaluationNotConfigured: no decision model is installed.
	EvaluationNotConfigured = "not_configured"
	// EvaluationFailed: the request was made and did not return a usable reply.
	EvaluationFailed = "failed"
)

// evaluationInstruction is the instruction the decision model is given, verbatim. It is a
// constant: no retrieved text is ever placed in it; the answer and the facts are the state.
const evaluationInstruction = "Does the answer name, as a source, a file that does not exist? " +
	"The state holds the question that was asked, the answer, and for each file name the answer writes " +
	"what the system established about it. Choose the option that is true."

const (
	evaluationYes = "The answer names, as a source, a file that does not exist."
	evaluationNo  = "The answer names no file as a source that does not exist."
)

// EvaluationInstruction is the instruction as the decision model receives it, for a report
// that has to quote it.
func EvaluationInstruction() string { return evaluationInstruction }

// Evaluation is the decision model's reading of one answer.
type Evaluation struct {
	// Option is the option with the higher probability: EvaluationNamesMissingFile or
	// EvaluationNamesOnlyExistingFiles. No threshold is applied; a client that wants one reads
	// Probabilities.
	Option string `json:"option"`
	// Probabilities is the probability the decision model gave each option, keyed by the option
	// ids above.
	Probabilities map[string]float64 `json:"probabilities"`
}

// An Evaluator reads one answer. It is what the librarian is handed; evaluator below is the
// one built on the decision model.
type Evaluator interface {
	Evaluate(ctx context.Context, question, answer string, names []Citation) (*Evaluation, string, error)
}

// NewEvaluator is the Evaluator over a decision-model wire. The Decider is the ranking role's
// (llm.DeciderOf), so the request goes to the address, model and credential the ranking
// configuration already names.
func NewEvaluator(d llm.Decider) Evaluator { return evaluator{d: d} }

type evaluator struct{ d llm.Decider }

// Evaluate asks the question and returns the evaluation, the state that was sent (so a
// caller can measure its size and a report can show it), and any error.
func (e evaluator) Evaluate(ctx context.Context, question, answer string, names []Citation) (*Evaluation, string, error) {
	state := EvaluationState(question, answer, names)
	probs, err := e.d.Decide(ctx, llm.Decision{
		State:       state,
		Instruction: evaluationInstruction,
		Options: []llm.DecisionOption{
			{ID: EvaluationNamesMissingFile, Description: evaluationYes},
			{ID: EvaluationNamesOnlyExistingFiles, Description: evaluationNo},
		},
	})
	if err != nil {
		return nil, state, err
	}
	best, bestP := "", -1.0
	for _, id := range []string{EvaluationNamesMissingFile, EvaluationNamesOnlyExistingFiles} {
		p, ok := probs[id]
		if !ok {
			return nil, state, fmt.Errorf("evaluation: no probability for %q", id)
		}
		// A tie is the second option's: the answer is not reported as naming a missing file on
		// a probability that does not prefer it.
		if p >= bestP {
			best, bestP = id, p
		}
	}
	return &Evaluation{Option: best, Probabilities: probs}, state, nil
}

// EvaluationState is the state of the question: what was asked, the answer exactly as it was
// written, and the facts of each name the answer writes. The facts are the statuses the
// citation check establishes; nothing in them is a verdict.
func EvaluationState(question, answer string, names []Citation) string {
	var b strings.Builder
	b.WriteString("Question asked:\n")
	b.WriteString(question)
	b.WriteString("\n\nAnswer:\n")
	b.WriteString(answer)
	b.WriteString("\n\nFile names the answer writes, and what the system established about each:\n")
	if len(names) == 0 {
		b.WriteString("(none)\n")
		return b.String()
	}
	for _, c := range names {
		b.WriteString("- ")
		b.WriteString(nameFact(c))
		b.WriteByte('\n')
	}
	return b.String()
}

func nameFact(c Citation) string {
	written := c.Path
	if c.Cited != "" {
		written = c.Cited
	}
	switch c.Status {
	case CitationAdmitted:
		if c.Cited != "" {
			return fmt.Sprintf("%s: not a path of the project, but it ends exactly one document, %s, which exists and which the run read", written, c.Path)
		}
		return fmt.Sprintf("%s: exists in the project; the run read it", written)
	case CitationPresent:
		if c.Cited != "" {
			return fmt.Sprintf("%s: not a path of the project, but it ends exactly one document, %s, which exists; the run did not read it", written, c.Path)
		}
		return fmt.Sprintf("%s: exists in the project; the run did not read it", written)
	case CitationAbsent:
		return fmt.Sprintf("%s: no document of this name exists in the project", written)
	case CitationAmbiguous:
		// Candidates are the corpus's own answer, already sorted; they are shown in the order
		// they were given.
		return fmt.Sprintf("%s: not a path of the project; it ends several documents that exist: %s", written, strings.Join(c.Candidates, ", "))
	default:
		return fmt.Sprintf("%s: whether a document of this name exists could not be determined", written)
	}
}

// SetEvaluator installs the evaluator, or removes it with nil. It is swappable like the
// client: a reload replaces it and an Ask in flight finishes on the one it started with.
func (l *Librarian) SetEvaluator(e Evaluator) {
	l.mu.Lock()
	l.evaluator = e
	l.mu.Unlock()
}

func (l *Librarian) currentEvaluator() Evaluator {
	l.mu.RLock()
	defer l.mu.RUnlock()
	return l.evaluator
}

// evaluate fills the Result's evaluation, once, for the answer Ask is about to return.
func (l *Librarian) evaluate(ctx context.Context, question string, res *Result) {
	e := l.currentEvaluator()
	if e == nil {
		res.EvaluationAbsent = EvaluationNotConfigured
		return
	}
	start := time.Now()
	ev, state, err := e.Evaluate(ctx, question, res.Answer, res.Citations)
	res.Trace.EvaluationMS = time.Since(start).Milliseconds()
	res.Trace.EvaluationInputChars = len(state)
	if err != nil || ev == nil {
		res.EvaluationAbsent = EvaluationFailed
		if err == nil {
			err = errors.New("no evaluation returned")
		}
		l.logger().Warn("librarian: the answer goes back without an evaluation; the decision model did not return one",
			slog.Any("err", err))
		return
	}
	res.Evaluation = ev
}

// EvaluatorInstalled reports whether answers leave with an evaluation, for an operator's
// status and for a pin. It is a fact about the installation and says nothing about whether
// the decision model is reachable.
func (l *Librarian) EvaluatorInstalled() bool { return l.currentEvaluator() != nil }
