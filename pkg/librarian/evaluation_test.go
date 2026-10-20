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

type fakeDecider struct {
	probs map[string]float64
	err   error
	got   []llm.Decision
}

func (f *fakeDecider) Decide(_ context.Context, d llm.Decision) (map[string]float64, error) {
	f.got = append(f.got, d)
	return f.probs, f.err
}

func TestEvaluation_TheQuestionIsPutAsTwoOptionsWithTheAnswerAndTheFactsAsState(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheQuestionIsPutAsTwoOptionsWithTheAnswerAndTheFactsAsState")()
	d := &fakeDecider{probs: map[string]float64{EvaluationNamesMissingFile: 0.9, EvaluationNamesOnlyExistingFiles: 0.1}}
	ev, state, err := NewEvaluator(d).Evaluate(context.Background(), "where is it?",
		"It is in docs/OPERATIONS.md and note-009.md.",
		[]Citation{
			{Path: "docs/OPERATIONS.md", Status: CitationAbsent},
			{Path: "reports/2026-07-22-gityard-note-009.md", Status: CitationPresent, Cited: "note-009.md"},
		})
	require.NoError(t, err)
	require.Len(t, d.got, 1, "one request")
	got := d.got[0]
	assert.Equal(t, EvaluationInstruction(), got.Instruction)
	assert.Equal(t, state, got.State)
	require.Len(t, got.Options, 2)
	assert.Equal(t, EvaluationNamesMissingFile, got.Options[0].ID)
	assert.Equal(t, EvaluationNamesOnlyExistingFiles, got.Options[1].ID)
	for _, want := range []string{
		"where is it?",
		"It is in docs/OPERATIONS.md and note-009.md.",
		"docs/OPERATIONS.md: no document of this name exists in the project",
		"note-009.md: not a path of the project, but it ends exactly one document, reports/2026-07-22-gityard-note-009.md, which exists; the run did not read it",
	} {
		assert.Contains(t, state, want)
	}
	assert.Equal(t, EvaluationNamesMissingFile, ev.Option, "the option with the higher probability")
	assert.Equal(t, 0.9, ev.Probabilities[EvaluationNamesMissingFile])
}

func TestEvaluation_TheHigherOptionIsReportedWithNoThreshold(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheHigherOptionIsReportedWithNoThreshold")()
	for name, row := range map[string]struct {
		missing, existing float64
		want              string
	}{
		"clearly missing":   {0.9, 0.1, EvaluationNamesMissingFile},
		"barely missing":    {0.51, 0.49, EvaluationNamesMissingFile},
		"barely existing":   {0.49, 0.51, EvaluationNamesOnlyExistingFiles},
		"clearly existing":  {0.02, 0.98, EvaluationNamesOnlyExistingFiles},
		"a tie is existing": {0.5, 0.5, EvaluationNamesOnlyExistingFiles},
	} {
		t.Run(name, func(t *testing.T) {
			d := &fakeDecider{probs: map[string]float64{EvaluationNamesMissingFile: row.missing, EvaluationNamesOnlyExistingFiles: row.existing}}
			ev, _, err := NewEvaluator(d).Evaluate(context.Background(), "q", "a", nil)
			require.NoError(t, err)
			assert.Equal(t, row.want, ev.Option)
		})
	}
}

func TestEvaluation_TheStateHoldsTheFactsAndNoVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEvaluation_TheStateHoldsTheFactsAndNoVerdict")()
	state := EvaluationState("q", "a", []Citation{
		{Path: "a.md", Status: CitationAdmitted},
		{Path: "b.md", Status: CitationPresent},
		{Path: "c.md", Status: CitationAbsent},
		{Path: "d.md", Status: CitationAmbiguous, Candidates: []string{"x/d.md", "y/d.md"}},
		{Path: "e.md", Status: CitationUnresolved},
	})
	assert.Contains(t, state, "a.md: exists in the project; the run read it")
	assert.Contains(t, state, "b.md: exists in the project; the run did not read it")
	assert.Contains(t, state, "c.md: no document of this name exists in the project")
	assert.Contains(t, state, "d.md: not a path of the project; it ends several documents that exist: x/d.md, y/d.md")
	assert.Contains(t, state, "e.md: whether a document of this name exists could not be determined")
	for _, verdict := range []string{"fabricat", "invent", "unverified"} {
		assert.NotContains(t, strings.ToLower(state), verdict)
	}
	assert.Contains(t, EvaluationState("q", "a", nil), "(none)")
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
	d := &fakeDecider{probs: map[string]float64{EvaluationNamesMissingFile: 0.8, EvaluationNamesOnlyExistingFiles: 0.2}}
	res, text := evaluatingAsk(t, NewEvaluator(d))

	assert.Equal(t, text, res.Answer, "the check does not modify the answer text")
	assert.Equal(t, text, res.RawAnswer)
	require.NotNil(t, res.Evaluation)
	assert.Equal(t, EvaluationNamesMissingFile, res.Evaluation.Option)
	assert.Empty(t, res.EvaluationAbsent)
	assert.Equal(t, CitationAdmitted, statusOf(res.Citations, "doc.md"), "the per-name facts are unchanged")
	assert.Equal(t, CitationAbsent, statusOf(res.Citations, "docs/OPERATIONS.md"))
	require.Len(t, d.got, 1, "one request, after the answer is written")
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
