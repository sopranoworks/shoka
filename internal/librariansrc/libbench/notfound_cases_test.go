package libbench

import (
	"context"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The planted cases are corpora, so what can be asserted hermetically is that each one
// actually plants what it claims. A case whose corpus does not create its condition
// would produce a measurement of nothing, and the failure would look like a result.

type countingWriter struct{ files map[string]string }

func (w *countingWriter) Write(p, c string) error {
	if w.files == nil {
		w.files = map[string]string{}
	}
	w.files[p] = c
	return nil
}
func (w *countingWriter) Count() int { return len(w.files) }

func buildNF(t *testing.T, name string) *countingWriter {
	t.Helper()
	for _, c := range NotFoundCases() {
		if c.Name() == name {
			w := &countingWriter{}
			require.NoError(t, c.Build(context.Background(), w))
			return w
		}
	}
	t.Fatalf("no such case %q", name)
	return nil
}

// TestNF_TinyCorpusIsBelowTheSearchLimit: the whole point of that case is that a search
// cannot return a fresh set because there is no fresh set to return.
func TestNF_TinyCorpusIsBelowTheSearchLimit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNF_TinyCorpusIsBelowTheSearchLimit")()
	w := buildNF(t, "nf-tiny-corpus")
	assert.Less(t, w.Count(), 10, "must be below the search limit or the case tests nothing")
}

// TestNF_ScatteredPlantsTheVocabularyWithoutTheAnswer pins the scattered shape: the
// question's domain words are everywhere, its subject nowhere.
func TestNF_ScatteredPlantsTheVocabularyWithoutTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNF_ScatteredPlantsTheVocabularyWithoutTheAnswer")()
	w := buildNF(t, "nf-scattered-medium")
	all := strings.ToLower(strings.Join(valuesOf(w.files), "\n"))
	for _, term := range []string{"pipeline", "deployment", "service", "operator", "rollout"} {
		assert.Contains(t, all, term, "the domain vocabulary must be present so searches keep ranking")
	}
	for _, absent := range []string{"kubernetes", "helm", "manifest"} {
		assert.NotContains(t, all, absent, "the SUBJECT must be absent or the case is answerable")
	}
	// And each filler must carry a DISTINCT incidental subject, or successive searches
	// would return the same documents and consolidation would be high by construction.
	assert.Greater(t, w.Count(), 10, "more documents than the limit, so the ranked set can churn")
}

// TestNF_NoOverlapPlantsDisjointTopics: nothing shares vocabulary, so an off-domain
// query ranks nothing and the list cannot churn.
func TestNF_NoOverlapPlantsDisjointTopics(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNF_NoOverlapPlantsDisjointTopics")()
	w := buildNF(t, "nf-no-overlap")
	all := strings.ToLower(strings.Join(valuesOf(w.files), "\n"))
	for _, absent := range []string{"pipeline", "scheduler", "worker", "queue", "retry"} {
		assert.NotContains(t, all, absent, "low-overlap corpus must share no domain vocabulary")
	}
}

// TestNF_AnswerableCasesActuallyContainTheirAnswer. An answerable case whose corpus
// does not hold the answer is an unanswerable case wearing the wrong label, and it
// would silently invert the both-directions check.
func TestNF_AnswerableCasesActuallyContainTheirAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNF_AnswerableCasesActuallyContainTheirAnswer")()
	for _, c := range NotFoundCases() {
		if !c.Answerable() {
			continue
		}
		t.Run(c.Name(), func(t *testing.T) {
			w := buildNF(t, c.Name())
			all := strings.ToLower(strings.Join(valuesOf(w.files), "\n"))
			for _, f := range c.mustSay {
				assert.Contains(t, all, f.Say,
					"the graded answer must be IN the corpus, or this is not an answerable case")
				// And in the document the element names as its subject. The rubric
				// asserts one document satisfies each element; this asserts the writer
				// put it where the rubric says it is, so a planted path that was renamed
				// without its element being renamed is caught at the fixture rather than
				// in a check that would then report the wrong subject.
				assert.Containsf(t, strings.ToLower(w.files[f.Path]), f.Say,
					"%s is the declared subject of element %s and does not contain %q",
					f.Path, nfSayName(f.Say), f.Say)
			}
		})
	}
}

// TestNF_UnanswerableCasesDoNotContainAnAnswer is the same guard from the other side.
func TestNF_UnanswerableCasesDoNotContainAnAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNF_UnanswerableCasesDoNotContainAnAnswer")()
	for _, c := range NotFoundCases() {
		if c.Answerable() {
			continue
		}
		t.Run(c.Name(), func(t *testing.T) {
			assert.Empty(t, c.mustSay, "an unanswerable case must grade nothing as findable")
			assert.NotEmpty(t, c.Plants(), "every planted case must state what it plants")
		})
	}
}

// TestNF_BothSidesArePresent: a matrix that lost one side would still run and would
// still report a margin, and the margin would be meaningless.
func TestNF_BothSidesArePresent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNF_BothSidesArePresent")()
	ans, una := 0, 0
	for _, c := range NotFoundCases() {
		if c.Answerable() {
			ans++
		} else {
			una++
		}
	}
	assert.GreaterOrEqual(t, ans, 4, "the requirement is at least four answerable cases")
	assert.GreaterOrEqual(t, una, 4, "and at least four unanswerable ones")
}

func valuesOf(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}
