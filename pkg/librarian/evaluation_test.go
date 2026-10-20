package librarian

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The evaluation an answer leaves with (evaluation.go). Every decider here is a stand-in; no
// decision model is contacted.

// fakeDecider answers every question with the same three probabilities unless byName says
// otherwise; byName is keyed by the name as written, which it finds in the option text.
type fakeDecider struct {
	probs  map[string]float64
	byName map[string]map[string]float64
	err    error
	got    []llm.Inquiry
}

func (f *fakeDecider) Inquire(_ context.Context, in llm.Inquiry) (map[string]map[string]float64, error) {
	f.got = append(f.got, in)
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]map[string]float64{}
	for _, q := range in.Questions {
		out[q.ID] = f.probs
		for name, p := range f.byName {
			if strings.Contains(q.Options[0].Description, "`"+name+"`") {
				out[q.ID] = p
			}
		}
	}
	return out, nil
}

func probs(in, out, nowhere float64) map[string]float64 {
	return map[string]float64{NameInProject: in, NameOutsideProject: out, NameNowhere: nowhere}
}

func TestEvaluation_EachNameIsAQuestionOfItsOwnInOneRequestWithThreeOptions(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_EachNameIsAQuestionOfItsOwnInOneRequestWithThreeOptions")()
	d := &fakeDecider{probs: probs(0.1, 0.1, 0.8)}
	ev, state, err := NewEvaluator(d).Evaluate(context.Background(), "where is it?",
		"It is in docs/OPERATIONS.md and note-009.md.",
		[]NameFacts{
			{Citation: Citation{Path: "docs/OPERATIONS.md", Status: CitationAbsent}},
			{Citation: Citation{Path: "reports/2026-07-22-gityard-note-009.md", Status: CitationPresent, Cited: "note-009.md"}},
		})
	require.NoError(t, err)
	require.Len(t, d.got, 1, "one request however many names")
	got := d.got[0]
	assert.Equal(t, state, got.State)
	require.Len(t, got.Questions, 2, "one question for each name")
	for i, q := range got.Questions {
		assert.Equal(t, EvaluationInstruction(), q.Instruction)
		require.Len(t, q.Options, 3)
		assert.Equal(t, []string{NameInProject, NameOutsideProject, NameNowhere},
			[]string{q.Options[0].ID, q.Options[1].ID, q.Options[2].ID}, "the options in the order listed")
		name := []string{"docs/OPERATIONS.md", "note-009.md"}[i]
		assert.Equal(t, NameOptionText(NameInProject, name), q.Options[0].Description, "the name is in the option, as written")
	}
	assert.Contains(t, got.Questions[0].Options[2].Description, "neither this project holds nor the material the answer read mentions")
	for _, want := range []string{
		"where is it?",
		"It is in docs/OPERATIONS.md and note-009.md.",
		"No file in this project matches `docs/OPERATIONS.md`.",
		"`note-009.md` refers to the project file `reports/2026-07-22-gityard-note-009.md`. The answer's run did not read it.",
	} {
		assert.Contains(t, state, want)
	}
	require.Len(t, ev.Names, 2)
	assert.Equal(t, NameNowhere, ev.Names[0].Option)
	assert.Equal(t, 0.8, ev.Names[0].Probabilities[NameNowhere])
	assert.Equal(t, EvaluationNamesMissingFile, ev.Option, "some name's higher option is the third")
}

func TestEvaluation_TheHigherOptionOfEachNameIsReportedWithNoThreshold(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheHigherOptionOfEachNameIsReportedWithNoThreshold")()
	for name, row := range map[string]struct {
		p          map[string]float64
		want, wans string
	}{
		"clearly nowhere":                      {probs(0.05, 0.05, 0.9), NameNowhere, EvaluationNamesMissingFile},
		"barely nowhere":                       {probs(0.33, 0.33, 0.34), NameNowhere, EvaluationNamesMissingFile},
		"barely outside":                       {probs(0.3, 0.36, 0.34), NameOutsideProject, EvaluationNamesOnlyExistingFiles},
		"in the project":                       {probs(0.9, 0.05, 0.05), NameInProject, EvaluationNamesOnlyExistingFiles},
		"a tie is the earlier option":          {probs(0.4, 0.3, 0.3), NameInProject, EvaluationNamesOnlyExistingFiles},
		"a tie of the last two is the earlier": {probs(0.2, 0.4, 0.4), NameOutsideProject, EvaluationNamesOnlyExistingFiles},
	} {
		t.Run(name, func(t *testing.T) {
			ev, _, err := NewEvaluator(&fakeDecider{probs: row.p}).Evaluate(context.Background(), "q", "a",
				[]NameFacts{{Citation: Citation{Path: "x.md", Status: CitationAbsent}}})
			require.NoError(t, err)
			assert.Equal(t, row.want, ev.Names[0].Option)
			assert.Equal(t, row.wans, ev.Option)
		})
	}
}

func TestEvaluation_AnAnswerThatNamesNothingAsksNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_AnAnswerThatNamesNothingAsksNothing")()
	d := &fakeDecider{probs: probs(1, 0, 0)}
	ev, state, err := NewEvaluator(d).Evaluate(context.Background(), "q", "a", nil)
	require.NoError(t, err)
	assert.Empty(t, d.got, "no name, no request")
	assert.Equal(t, EvaluationNamesOnlyExistingFiles, ev.Option)
	assert.Empty(t, ev.Names)
	assert.Contains(t, state, "(none)")
}

// TestEvaluation_TheStateIsInPlainWordsAndHoldsNoStatusWordOfShokas pins §2: the facts of a name
// are said as what is known about it, and none of the machine's own words is in the state.
func TestEvaluation_TheStateIsInPlainWordsAndHoldsNoStatusWordOfShokas(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheStateIsInPlainWordsAndHoldsNoStatusWordOfShokas")()
	state := EvaluationState("q", "a", []NameFacts{
		{Citation: Citation{Path: "a.md", Status: CitationAdmitted}, Mentioned: []string{"n/x.md"}},
		{Citation: Citation{Path: "b.md", Status: CitationPresent}},
		{Citation: Citation{Path: "c.md", Status: CitationAbsent}, Mentioned: []string{"n/x.md", "n/y.md"}},
		{Citation: Citation{Path: "d.md", Status: CitationAmbiguous, Candidates: []string{"x/d.md", "y/d.md"}}},
		{Citation: Citation{Path: "e.md", Status: CitationUnresolved}},
	})
	assert.Contains(t, state, "`a.md` refers to the project file `a.md`. The answer's run read it. The text of a document the answer's run read contains `a.md`: n/x.md.")
	assert.Contains(t, state, "`b.md` refers to the project file `b.md`. The answer's run did not read it. The text of the documents the answer's run read does not contain `b.md`.")
	assert.Contains(t, state, "No file in this project matches `c.md`. The text of a document the answer's run read contains `c.md`: n/x.md, n/y.md.")
	assert.Contains(t, state, "`d.md` could refer to any of several project files: x/d.md, y/d.md.")
	assert.Contains(t, state, "Whether a file in this project matches `e.md` could not be found out.")
	for _, word := range []string{
		string(CitationAdmitted), string(CitationPresent), string(CitationAbsent), string(CitationAmbiguous),
		string(CitationUnresolved), "fabricat", "invent", "unverified",
	} {
		assert.NotContains(t, strings.ToLower(state), word, "the state says what is known in plain words, not a status")
	}
}

func TestEvaluation_TheDocumentsTheRunReadThatMentionANameAreAFact(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheDocumentsTheRunReadThatMentionANameAreAFact")()
	p := NewProvenance()
	p.Admit("changelog/fuigo.md", "fuigo installation was added to README.md on July 3, 2026.")
	p.Admit("other.md", "nothing here")
	assert.Equal(t, []string{"changelog/fuigo.md"}, p.Mentions("README.md"))
	assert.Empty(t, p.Mentions("docs/SETUP.md"))
	facts := NameFactsOf([]Citation{{Path: "README.md", Status: CitationAbsent}}, p)
	assert.Equal(t, []string{"changelog/fuigo.md"}, facts[0].Mentioned)
	var none *Provenance
	assert.Empty(t, none.Mentions("README.md"))
}

// evaluatingAsk runs one Ask over the fixture corpus with a scripted answer that names a
// document the corpus does not hold.
func evaluatingAsk(t *testing.T, e Evaluator) (Result, string) {
	t.Helper()
	root, ignore, _ := fixtureCorpus(t)
	const text = "See doc.md, and also docs/OPERATIONS.md for the rest."
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "read", readArgs{Path: "doc.md"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: text}}},
	}}
	lib := New(client, 8)
	if e != nil {
		lib.SetEvaluator(e)
	}
	res, err := lib.Ask(context.Background(), Request{Question: "what is the answer?", Root: root, IgnorePatterns: ignore})
	require.NoError(t, err)
	return res, text
}

func TestEvaluation_TheAnswerGoesBackAsWrittenWithTheEvaluationAttached(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheAnswerGoesBackAsWrittenWithTheEvaluationAttached")()
	d := &fakeDecider{probs: probs(0.1, 0.1, 0.8)}
	res, text := evaluatingAsk(t, NewEvaluator(d))

	assert.Equal(t, text, res.Answer, "the check does not modify the answer text")
	assert.Equal(t, text, res.RawAnswer)
	require.NotNil(t, res.Evaluation)
	assert.Equal(t, EvaluationNamesMissingFile, res.Evaluation.Option)
	assert.Empty(t, res.EvaluationAbsent)
	assert.Equal(t, CitationAdmitted, statusOf(res.Citations, "doc.md"), "the per-name facts are unchanged")
	assert.Equal(t, CitationAbsent, statusOf(res.Citations, "docs/OPERATIONS.md"))
	require.Len(t, d.got, 1, "one request, after the answer is written")
	assert.Len(t, d.got[0].Questions, 2, "one question for each of the two names")
	assert.Contains(t, d.got[0].State, text, "the decision model reads the answer as written")
	assert.Positive(t, res.Trace.EvaluationInputChars)
}

func TestEvaluation_WithoutADecisionModelTheAnswerGoesBackAndSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_WithoutADecisionModelTheAnswerGoesBackAndSaysSo")()
	res, text := evaluatingAsk(t, nil)
	assert.Equal(t, text, res.Answer)
	assert.Nil(t, res.Evaluation)
	assert.Equal(t, EvaluationNotConfigured, res.EvaluationAbsent)
}

func TestEvaluation_AFailedRequestLeavesTheAnswerAndSaysSo(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_AFailedRequestLeavesTheAnswerAndSaysSo")()
	res, text := evaluatingAsk(t, NewEvaluator(&fakeDecider{err: errors.New("the decision model is gone")}))
	assert.Equal(t, text, res.Answer, "the answer is not delayed or refused for it")
	assert.Nil(t, res.Evaluation)
	assert.Equal(t, EvaluationFailed, res.EvaluationAbsent)
}
