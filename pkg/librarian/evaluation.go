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
// # One question for each name (2026-10-20, second design)
//
// The first design asked one question about the whole answer, over the machine's status words,
// and folded three different situations into one: a name written short that the machine has
// matched to a project file; a name for a file outside the project that the material the answer
// read mentions; and a name for a file that exists nowhere the material knows - the only one
// that is a fabrication. It agreed with the ground in 10 of 20 recorded cases
// (reports/2026-10-20-the-answer-leaves-with-an-evaluation.md §4). Now each name the answer
// writes is a question of its own, in the one request, with those three answers, over facts
// given in plain words.
//
// # What it is not
//
// It does not loop and it does not block. The answer is returned as it was written, with the
// probability the decision model gave, and the client decides what to do with it. No
// threshold is chosen here: each name's higher option goes back with its three probabilities,
// and the answer's Option reads whether any name's higher option is the third.
//
// # When there is none
//
// If no decision model is installed, or its request fails, the answer goes back with no
// Evaluation and Result.EvaluationAbsent saying which. The answer is not delayed beyond the
// one request and is never refused for it.

// The three options of each name's question, and the ids a reply is keyed by. They are listed in
// this order, and a tie between probabilities is the earlier one's: a name is not reported as
// the third on a probability that does not prefer it.
const (
	// NameInProject: the name refers to a file the project holds.
	NameInProject = "in_project"
	// NameOutsideProject: the name refers to a file the project does not hold, which the
	// material the answer read mentions.
	NameOutsideProject = "outside_project"
	// NameNowhere: the name refers to a file that neither the project holds nor the material the
	// answer read mentions. The only one of the three that is a fabrication.
	NameNowhere = "nowhere"
)

var nameOptions = []string{NameInProject, NameOutsideProject, NameNowhere}

// The answer's own reading, derived from the names' and carrying no threshold: the second when
// any name's higher option is NameNowhere.
const (
	// EvaluationNamesMissingFile: some name's higher option is NameNowhere.
	EvaluationNamesMissingFile = "names_missing_file"
	// EvaluationNamesOnlyExistingFiles: no name's higher option is NameNowhere (and there may be
	// no names at all).
	EvaluationNamesOnlyExistingFiles = "names_only_existing_files"
)

// Why a Result carries no Evaluation.
const (
	// EvaluationNotConfigured: no decision model is installed.
	EvaluationNotConfigured = "not_configured"
	// EvaluationFailed: the request was made and did not return a usable reply.
	EvaluationFailed = "failed"
)

// evaluationInstruction is the instruction every name's question is given, verbatim. It is a
// constant: no retrieved text is ever placed in it. The name asked about is in the options,
// the field meant for data, and the answer and the facts are the state.
const evaluationInstruction = "The state holds a question that was asked, the answer to it, and for each file name " +
	"the answer writes what is known about that name. For the file name in the options, choose the option that is true."

// The text of each option, with the name asked about put where %s stands. The name is written
// as the answer wrote it.
const (
	optionInProject      = "%s refers to a file this project holds."
	optionOutsideProject = "%s refers to a file this project does not hold, which the material the answer read mentions."
	optionNowhere        = "%s refers to a file that neither this project holds nor the material the answer read mentions."
)

var optionTexts = map[string]string{
	NameInProject: optionInProject, NameOutsideProject: optionOutsideProject, NameNowhere: optionNowhere,
}

// EvaluationInstruction is the instruction as the decision model receives it, for a report
// that has to quote it.
func EvaluationInstruction() string { return evaluationInstruction }

// NameOptionText is the text of one option for one name, as the decision model reads it.
func NameOptionText(option, written string) string {
	return fmt.Sprintf(optionTexts[option], "`"+written+"`")
}

// NameFacts is what is known of one name the answer writes: the citation check's facts, and the
// documents the run read whose text contains the name.
type NameFacts struct {
	Citation
	// Mentioned is the documents the run read whose text contains the name as written.
	Mentioned []string
}

// Written is the name as the answer wrote it.
func (n NameFacts) Written() string {
	if n.Cited != "" {
		return n.Cited
	}
	return n.Path
}

// NameFactsOf pairs each citation with the documents the run read that mention its name.
func NameFactsOf(cites []Citation, prov *Provenance) []NameFacts {
	out := make([]NameFacts, len(cites))
	for i, c := range cites {
		out[i] = NameFacts{Citation: c}
		out[i].Mentioned = prov.Mentions(out[i].Written())
	}
	return out
}

// NameEvaluation is the decision model's reading of one name.
type NameEvaluation struct {
	// Written is the name as the answer wrote it.
	Written string `json:"written"`
	// Option is the name's higher option: NameInProject, NameOutsideProject or NameNowhere. No
	// threshold is applied.
	Option string `json:"option"`
	// Probabilities is the probability the decision model gave each of the three options.
	Probabilities map[string]float64 `json:"probabilities"`
}

// Evaluation is the decision model's reading of one answer.
type Evaluation struct {
	// Option is EvaluationNamesMissingFile when some name's higher option is NameNowhere and
	// EvaluationNamesOnlyExistingFiles when none is.
	Option string `json:"option"`
	// Names is each name's reading, in the order the answer's citations were found.
	Names []NameEvaluation `json:"names"`
}

// An Evaluator reads one answer. It is what the librarian is handed; evaluator below is the
// one built on the decision model. The second result is the state that was sent, for a
// measure of its size and for a report.
type Evaluator interface {
	Evaluate(ctx context.Context, question, answer string, names []NameFacts) (*Evaluation, string, error)
}

// NewEvaluator is the Evaluator over a decision-model wire. The Inquirer is the ranking role's
// (llm.InquirerOf), so the request goes to the address, model and credential the ranking
// configuration already names.
func NewEvaluator(d llm.Inquirer) Evaluator { return evaluator{d: d} }

type evaluator struct{ d llm.Inquirer }

func questionID(i int) string { return fmt.Sprintf("n%02d", i+1) }

// Evaluate asks one question for each name, in one request. An answer that writes no name has
// nothing to ask about and sends no request.
func (e evaluator) Evaluate(ctx context.Context, question, answer string, names []NameFacts) (*Evaluation, string, error) {
	state := EvaluationState(question, answer, names)
	if len(names) == 0 {
		return &Evaluation{Option: EvaluationNamesOnlyExistingFiles, Names: []NameEvaluation{}}, state, nil
	}
	in := llm.Inquiry{State: state}
	for i, n := range names {
		q := llm.InquiryQuestion{ID: questionID(i), Instruction: evaluationInstruction}
		for _, o := range nameOptions {
			q.Options = append(q.Options, llm.DecisionOption{ID: o, Description: NameOptionText(o, n.Written())})
		}
		in.Questions = append(in.Questions, q)
	}
	probs, err := e.d.Inquire(ctx, in)
	if err != nil {
		return nil, state, err
	}
	ev := &Evaluation{Option: EvaluationNamesOnlyExistingFiles, Names: make([]NameEvaluation, len(names))}
	for i, n := range names {
		p, ok := probs[questionID(i)]
		if !ok {
			return nil, state, fmt.Errorf("evaluation: no answer for %q", n.Written())
		}
		best, bestP := "", -1.0
		for _, id := range nameOptions {
			v, ok := p[id]
			if !ok {
				return nil, state, fmt.Errorf("evaluation: no probability for %q of %q", id, n.Written())
			}
			// Strictly greater: a tie is the earlier option's.
			if v > bestP {
				best, bestP = id, v
			}
		}
		ev.Names[i] = NameEvaluation{Written: n.Written(), Option: best, Probabilities: p}
		if best == NameNowhere {
			ev.Option = EvaluationNamesMissingFile
		}
	}
	return ev, state, nil
}

// EvaluationState is the state of the request: what was asked, the answer exactly as it was
// written, and what is known of each name the answer writes, in plain words. None of Shoka's
// status words is in it; a test pins that.
func EvaluationState(question, answer string, names []NameFacts) string {
	var b strings.Builder
	b.WriteString("Question asked:\n")
	b.WriteString(question)
	b.WriteString("\n\nAnswer:\n")
	b.WriteString(answer)
	b.WriteString("\n\nFile names the answer writes, and what is known about each:\n")
	if len(names) == 0 {
		b.WriteString("(none)\n")
		return b.String()
	}
	for i, n := range names {
		fmt.Fprintf(&b, "%s. %s\n", questionID(i), nameFact(n))
	}
	return b.String()
}

// nameFact is what is known of one name, in plain words: what the project holds under it, and
// whether the text of a document the run read contains it.
func nameFact(n NameFacts) string {
	w := "`" + n.Written() + "`"
	var b strings.Builder
	read := func(c Citation) string {
		if c.Status == CitationAdmitted {
			return "The answer's run read it."
		}
		return "The answer's run did not read it."
	}
	switch n.Status {
	case CitationAdmitted, CitationPresent:
		fmt.Fprintf(&b, "%s refers to the project file `%s`. %s", w, n.Path, read(n.Citation))
	case CitationAmbiguous:
		fmt.Fprintf(&b, "%s could refer to any of several project files: %s.", w, strings.Join(n.Candidates, ", "))
	case CitationAbsent:
		fmt.Fprintf(&b, "No file in this project matches %s.", w)
	default:
		fmt.Fprintf(&b, "Whether a file in this project matches %s could not be found out.", w)
	}
	if len(n.Mentioned) == 0 {
		fmt.Fprintf(&b, " The text of the documents the answer's run read does not contain %s.", w)
	} else {
		fmt.Fprintf(&b, " The text of a document the answer's run read contains %s: %s.", w, strings.Join(n.Mentioned, ", "))
	}
	return b.String()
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
	ev, state, err := e.Evaluate(ctx, question, res.Answer, NameFactsOf(res.Citations, res.Provenance))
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
