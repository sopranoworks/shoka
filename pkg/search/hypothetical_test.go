package search

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// stubWriter is a Writer that answers with fixed text, or refuses. It records what it was
// asked so a pin can assert that the prompt is the judge's and the question is the
// question's.
type stubWriter struct {
	answer     string
	err        error
	calls      int
	gotSystem  string
	gotQuestio string
}

func (w *stubWriter) Write(_ context.Context, system, question string) (string, error) {
	w.calls++
	w.gotSystem, w.gotQuestio = system, question
	if w.err != nil {
		return "", w.err
	}
	return w.answer, nil
}

// stubEmbedder embeds by table: a text it knows becomes the vector the table names, and
// one it does not is an error. It is not a model and asserts nothing about meaning — what
// it lets a pin state is which vectors were compared with which.
type stubEmbedder struct {
	by    map[string][]float64
	err   error
	calls int
}

func (e *stubEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	e.calls++
	if e.err != nil {
		return nil, e.err
	}
	v, ok := e.by[text]
	if !ok {
		return nil, errors.New("stubEmbedder: no vector for " + text)
	}
	return mustVec(v), nil
}

// hypotheticalFixture is a set of `withVector` candidates carrying vectors and
// `withoutVector` carrying none, admitted best-first in that order, in a field whose
// answer offers all of them.
func hypotheticalFixture(t *testing.T, withVector, withoutVector int) C {
	t.Helper()
	total := withVector + withoutVector
	q := askOf(t, &testCorpus{name: "hypothetical"}, "what does the ledger say", total)
	c := q.candidates(noBound, aPool)
	for i := 0; i < withVector; i++ {
		v := make([]float64, withVector+1)
		v[i+1] = 1
		mustSeat(t, &c, string(rune('a'+i))+".md", float64(total-i), v)
	}
	for i := 0; i < withoutVector; i++ {
		mustSeatNoVector(t, &c, string(rune('u'+i))+".md", float64(withoutVector-i))
	}
	return c
}

// TestTheHypotheticalJudgeScoresOnlyWhatTheIndexMeasured is §3's pin, and the whole of
// this judge's rule.
//
// A set half of whose candidates carry no vector yields scores for the others and NO
// ENTRY for those — not a zero, not an estimate, and not a freshly embedded substitute.
// The unscored keep their fused position, which is what the stage does with any candidate
// the verdict does not name.
//
// The alternative — embedding the passages that carry no vector — is what makes a ranking
// out of two kinds of number: a vector the index measured over the window a question chose,
// and a vector taken here over the 300-rune excerpt grown around it. One judge, one basis.
func TestTheHypotheticalJudgeScoresOnlyWhatTheIndexMeasured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHypotheticalJudgeScoresOnlyWhatTheIndexMeasured")()
	c := hypotheticalFixture(t, 3, 2)
	require.Equal(t, []string{"a.md", "b.md", "c.md", "u.md", "v.md"}, c.Keys())

	// The hypothetical answer embeds ONTO c.md's direction, so c.md — last of the three
	// measured candidates in the fused order — is what the judge promotes.
	w := &stubWriter{answer: "the ledger records the harbour dues"}
	e := &stubEmbedder{by: map[string][]float64{
		"the ledger records the harbour dues": {0, 0, 0, 1},
	}}
	j, err := Hypothetical(w, e)
	require.NoError(t, err)

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, 1, res.Calls)
	require.Equal(t, 0, res.Degraded)
	require.NoError(t, res.Err)

	require.Equal(t, 1, w.calls, "one hypothetical answer per ranking")
	require.Equal(t, 1, e.calls, "ONE text embedded — the hypothetical, and no passage")
	require.Equal(t, hypotheticalPrompt, w.gotSystem, "the prompt is the judge's own")
	require.Equal(t, "what does the ledger say", w.gotQuestio, "and the question is the question")

	require.Equal(t, []string{"a.md", "c.md", "b.md", "u.md", "v.md"}, out.Keys(),
		"the measured candidate nearest the hypothetical is raised, to second and not first, "+
			"because nothing passes place 1; the two carrying no vector gain nothing and keep their fused places")
	require.Equal(t, c.Len(), out.Len(), "nothing is dropped")

	// The verdict itself, since an order alone cannot tell a score of zero from no
	// score at all: the judge names the three candidates the index measured and NO
	// OTHERS. A zero here would be a number nothing measured, sitting in a ranking
	// beside three that were.
	scores, rerr := j.Rank(context.Background(), c.q.in.phrase, c.head(additions(c.q.in.limit)))
	require.NoError(t, rerr)
	require.Equal(t, []int{0, 1, 2}, atsOf(scores),
		"one entry per measured candidate, and no entry for u.md or v.md")
}

// atsOf is the positions a verdict names, in the order it names them.
func atsOf(scores []Score) []int {
	out := make([]int, len(scores))
	for i, s := range scores {
		out[i] = s.At
	}
	return out
}

// TestTheHypotheticalJudgeRefusesASetItCannotMeasure. Every candidate carrying no vector
// is an unbuilt or partial index: there is nothing for this judge to rank, so it refuses,
// the caller's order stands and the degrade is counted.
//
// It refuses BEFORE writing anything, which is why the writer's call count is the
// assertion: a set this judge cannot rank must not cost a generation.
func TestTheHypotheticalJudgeRefusesASetItCannotMeasure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHypotheticalJudgeRefusesASetItCannotMeasure")()
	c := hypotheticalFixture(t, 0, 4)
	w := &stubWriter{answer: "anything at all"}
	e := &stubEmbedder{by: map[string][]float64{"anything at all": {1, 0}}}
	j, err := Hypothetical(w, e)
	require.NoError(t, err)

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, c.Keys(), out.Keys(), "the fused order stands")
	require.Equal(t, 1, res.Calls)
	require.Equal(t, 1, res.Degraded)
	require.ErrorIs(t, res.Err, ErrNothingMeasured)
	require.Equal(t, 0, w.calls, "no generation is spent on a set that cannot be ranked")
	require.Equal(t, 0, e.calls)
}

// TestTheHypotheticalJudgesRefusals: the role's rule applied to each of this judge's own
// unhappy paths. Any error keeps the order the caller had.
func TestTheHypotheticalJudgesRefusals(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHypotheticalJudgesRefusals")()
	t.Run("the writer will not answer", func(t *testing.T) {
		boom := errors.New("the chat endpoint is unreachable")
		c := hypotheticalFixture(t, 3, 0)
		j, err := Hypothetical(&stubWriter{err: boom}, &stubEmbedder{})
		require.NoError(t, err)
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Degraded)
		require.ErrorIs(t, res.Err, boom)
	})

	t.Run("the writer answers with nothing", func(t *testing.T) {
		c := hypotheticalFixture(t, 3, 0)
		e := &stubEmbedder{}
		j, err := Hypothetical(&stubWriter{answer: "   \n  "}, e)
		require.NoError(t, err)
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Degraded)
		require.ErrorIs(t, res.Err, ErrNoHypothetical)
		require.Equal(t, 0, e.calls,
			"and the question is NOT embedded instead: that would re-score the set by the "+
				"number the meaning retrieval already produced and call it a verdict")
	})

	t.Run("the embedder will not answer", func(t *testing.T) {
		boom := errors.New("the embedding endpoint is unreachable")
		c := hypotheticalFixture(t, 3, 0)
		j, err := Hypothetical(&stubWriter{answer: "an answer"}, &stubEmbedder{err: boom})
		require.NoError(t, err)
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Degraded)
		require.ErrorIs(t, res.Err, boom)
	})

	t.Run("the hypothetical was embedded by another model", func(t *testing.T) {
		// A vector of a different width is a different model, and every cosine
		// against the index's vectors would be meaningless — so the WHOLE ranking is
		// refused rather than partially reported.
		c := hypotheticalFixture(t, 3, 0)
		e := &stubEmbedder{by: map[string][]float64{"an answer": {1, 0, 0, 0, 0, 0, 0}}}
		j, err := Hypothetical(&stubWriter{answer: "an answer"}, e)
		require.NoError(t, err)
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Degraded)
		require.ErrorContains(t, res.Err, "cannot be compared with the index's vectors")
	})
}

// TestTheHypotheticalJudgeNeedsBothTools. A judge missing one of them could rank nothing,
// so it is refused where it is built rather than at the first search.
func TestTheHypotheticalJudgeNeedsBothTools(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHypotheticalJudgeNeedsBothTools")()
	_, err := Hypothetical(nil, &stubEmbedder{})
	require.ErrorContains(t, err, "writer")
	_, err = Hypothetical(&stubWriter{}, nil)
	require.ErrorContains(t, err, "embedder")
}

// TestAJudgeSeesTheCandidates is the seam's own pin, and the reason this change exists: a
// judge is handed the candidates, so it can read the document a candidate names, the words
// at the position it names, and the vector the index measured for that position.
//
// It is asserted THROUGH THE DOOR — the shipped derivation, ToCvec, reaching its judge
// through CTX — rather than by calling the stage, because what is being pinned is that the
// path hands these over and not that a method can.
func TestAJudgeSeesTheCandidates(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAJudgeSeesTheCandidates")()
	corpus := &testCorpus{name: "sees", vec: mustVec(unit(1, 0, 0))}
	for i, k := range []string{"a.md", "b.md", "c.md"} {
		v := make([]float64, 3)
		v[i] = 1
		corpus.meanings = append(corpus.meanings, chunkWithVec(k, 0, v))
	}
	var saw []Candidate
	corpus.judge = judgePin(func(_ context.Context, _ string, cs []Candidate) ([]Score, error) {
		saw = cs
		out := make([]Score, len(cs))
		for i := range out {
			out[i] = Score{At: i, Value: float64(len(cs) - i)}
		}
		return out, nil
	})

	q := askOf(t, corpus, "a question", 3)
	_, outcome, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Calls)
	require.Len(t, saw, 3)

	for _, it := range saw {
		require.NotEmpty(t, it.Key(), "a judge can see which document a candidate names")
		require.Equal(t, it.Key(), it.Chunk().File().Path())
		require.NotNil(t, it.Chunk().Vector(),
			"and the vector the index measured for the part it names — which is what the "+
				"string seam could not carry and what the self judge ranks by")
	}
}

// TestSending_ProjectsTheWordsAndPairsTheAnswerBack is the four ranking services' half of
// the seam: what crosses to them is the text, one string per candidate in the order the
// stage gave them, and what comes back is a dense list paired with those positions.
func TestSending_ProjectsTheWordsAndPairsTheAnswerBack(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSending_ProjectsTheWordsAndPairsTheAnswerBack")()
	c := rerankFixture(t, "a.md", "b.md", "c.md")
	svc := &fakeService{scores: []float64{1, 2, 3}}
	j := Sending(svc)
	require.NotNil(t, j)

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, 0, res.Degraded)
	require.Equal(t, []string{"passage of a.md", "passage of b.md", "passage of c.md"}, svc.gotPass,
		"the words at the position each candidate names, in the receiver's order")
	require.Equal(t, "q", svc.gotQuery)
	require.Equal(t, []string{"a.md", "c.md", "b.md"}, out.Keys(), "and the dense answer is paired back by position: c.md, the service's first, is raised to second and no further")
}

// TestSending_RefusesAServiceThatScoresTheWrongNumber. The count check is the SERVICE's,
// because the service promised one score per document, and it stays where the promise is.
// It is the assertion TestRerank_AJudgeThatRefusesKeepsTheCallersOrder used to make about
// every judge, before a judge could legitimately score some of them.
func TestSending_RefusesAServiceThatScoresTheWrongNumber(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSending_RefusesAServiceThatScoresTheWrongNumber")()
	c := rerankFixture(t, "a.md", "b.md", "c.md")
	j := Sending(&fakeService{scores: []float64{1, 2}})

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, c.Keys(), out.Keys(), "the caller's order stands")
	require.Equal(t, 1, res.Calls)
	require.Equal(t, 1, res.Degraded)
	require.ErrorContains(t, res.Err, "scored 2 passages of 3")
}

// TestSending_NoServiceIsNoJudge. A nil service is the shipped configuration — no judge —
// and must stay distinguishable from one that is present and refusing.
func TestSending_NoServiceIsNoJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSending_NoServiceIsNoJudge")()
	require.Nil(t, Sending(nil))
}

// fakeService is a stand-in for a ranking service: the seam llm.Ranker satisfies.
type fakeService struct {
	scores   []float64
	err      error
	gotQuery string
	gotPass  []string
}

func (f *fakeService) Rerank(_ context.Context, query string, passages []string) ([]float64, error) {
	f.gotQuery, f.gotPass = query, passages
	if f.err != nil {
		return nil, f.err
	}
	return f.scores, nil
}

// TestTheHypotheticalPromptNamesNothingOfACorpus. The prompt is written in terms of the
// question and nothing else: no corpus, no document kind, no example, no vocabulary. A
// prompt tuned against a corpus is a measurement written into the product.
func TestTheHypotheticalPromptNamesNothingOfACorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheHypotheticalPromptNamesNothingOfACorpus")()
	for _, word := range []string{"shoka", "markdown", "directive", "report", "milestone", "namespace", "test_data"} {
		require.False(t, strings.Contains(strings.ToLower(hypotheticalPrompt), word),
			"the prompt names %q, which is a fact about a corpus and not about a question", word)
	}
}
