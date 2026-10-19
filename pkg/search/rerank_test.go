package search

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// fakeJudge stands in for a ranking judge. It records what it was asked — the phrase, the
// candidates themselves, and the words it would have sent a service — so the tests can
// assert the request shape as well as the response handling.
//
// It used to implement the old seam, `Rerank(ctx, query string, passages []string)
// ([]float64, error)`, and hand back one number per passage. That seam could not show a
// judge what it was ranking and could not express a verdict about SOME of the candidates,
// so it is Judge now. `scores` is still one number per candidate in the order they were
// given — which is what every assertion written against the old seam was about — and
// `verdict` is what the old shape had no way to say.
type fakeJudge struct {
	scores   []float64
	verdict  []Score
	err      error
	calls    int
	gotQuery string
	gotPass  []string
	gotCands []Candidate
}

func (f *fakeJudge) Rank(_ context.Context, phrase string, cs []Candidate) ([]Score, error) {
	f.calls++
	f.gotQuery, f.gotCands = phrase, cs
	f.gotPass = nil
	for _, it := range cs {
		f.gotPass = append(f.gotPass, it.Chunk().Text())
	}
	if f.err != nil {
		return nil, f.err
	}
	if f.verdict != nil {
		return f.verdict, nil
	}
	out := make([]Score, len(f.scores))
	for i, v := range f.scores {
		out[i] = Score{At: i, Value: v}
	}
	return out, nil
}

// judged installs a judge on a fixture's corpus. The stage reaches its judge through CTX
// — the field, whose corpus answers Judge() — rather than taking one as an argument, so a
// test that wants a judge puts it where the shipped path finds it.
func judged(t *testing.T, c C, j Judge) C {
	t.Helper()
	tc, ok := c.q.in.corpus.(*testCorpus)
	require.True(t, ok, "the fixture's corpus is the one this helper installs on")
	tc.judge = j
	return c
}

// rerankFixture opens a field wide enough for the keys it is given and seats them,
// best first. Each candidate carries its own passage, which is where the judge's text
// comes from now: it used to be a function the caller supplied, then a method on the
// corpus, and it is the candidate's own words.
func rerankFixture(t *testing.T, keys ...string) C {
	t.Helper()
	return rerankFixtureAt(t, len(keys), keys...)
}

// rerankFixtureAt is rerankFixture for a question offering a stated number of rows. The
// judge's pool is that number (C.rerank), so a test whose subject is the pool says it.
func rerankFixtureAt(t *testing.T, limit int, keys ...string) C {
	t.Helper()
	q := askOf(t, &testCorpus{name: "rerank"}, "q", limit)
	c := q.candidates(noBound, aPool)
	for i, k := range keys {
		v := make([]float64, len(keys))
		v[i] = 1
		ch, err := document.NewStoredChunk(document.NewFileRef(k), 0, document.Span{},
			[]document.Window{{Vec: mustVec(v)}}, "passage of "+k, false)
		require.NoError(t, err)
		require.NoError(t, c.admit(ch, float64(len(keys)-i)))
	}
	return c
}

// TestRerank_PromotesTheJudgesPicksAndKeepsTheRest. A reranker modifies a candidate
// list, it does not select one: the whole set comes back, picks first.
func TestRerank_PromotesTheJudgesPicksAndKeepsTheRest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_PromotesTheJudgesPicksAndKeepsTheRest")()
	c := rerankFixture(t, "a.md", "b.md", "c.md", "d.md", "e.md", "f.md", "g.md")
	// The judge likes the tail. A raised candidate gains by the places it was raised, and
	// nothing passes the one at place 1 (TestByBonus_NothingPassesPlaceOne).
	j := &fakeJudge{scores: []float64{1, 2, 3, 4, 5, 6, 7}}

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, 1, res.Calls)
	require.Equal(t, 0, res.Degraded)
	require.NoError(t, res.Err)
	require.Equal(t, c.Len(), out.Len(), "nothing is dropped")
	require.Equal(t,
		[]string{"a.md", "g.md", "f.md", "b.md", "e.md", "c.md", "d.md"},
		out.Keys(),
		"exact-rational oracle: retrieval's order plus s per place raised; place 1 stays, "+
			"and g.md, raised six places, ties it and loses the tie to the lower fused place")

	require.Equal(t, "q", j.gotQuery)
	require.Equal(t, []string{
		"passage of a.md", "passage of b.md", "passage of c.md",
		"passage of d.md", "passage of e.md", "passage of f.md", "passage of g.md",
	}, j.gotPass, "passages are built in the receiver's order, one per candidate")
}

// TestRerank_EqualScoresReproduceTheInputRanking. A backend that scores everything
// alike must not shuffle the ranking it was given — the sort is stable for exactly
// that reason.
func TestRerank_EqualScoresReproduceTheInputRanking(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_EqualScoresReproduceTheInputRanking")()
	c := rerankFixture(t, "a.md", "b.md", "c.md", "d.md")
	j := &fakeJudge{scores: []float64{0.5, 0.5, 0.5, 0.5}}

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, 0, res.Degraded)
	require.Equal(t, c.Keys(), out.Keys())
}

// TestRerank_AJudgeThatRefusesKeepsTheCallersOrder is the gate's behaviour, and it
// is the same on every refusal: a reranker that cannot rerank must never fail a
// search, never empty a result set and never propagate an error to the query. The
// degrade is counted instead, so a configured judge that silently stopped answering
// does not look identical to one that was never configured.
func TestRerank_AJudgeThatRefusesKeepsTheCallersOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_AJudgeThatRefusesKeepsTheCallersOrder")()
	boom := errors.New("endpoint unreachable")

	t.Run("the judge errors", func(t *testing.T) {
		c := rerankFixture(t, "a.md", "b.md", "c.md")
		j := &fakeJudge{err: boom}
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Calls)
		require.Equal(t, 1, res.Degraded)
		require.ErrorIs(t, res.Err, boom, "the reason survives for the trace")
	})

	// It used to assert that a verdict of two scores for three passages is a degrade,
	// under a seam where a verdict was one dense []float64 and a short one could only be
	// a mistake. A judge may now say something about SOME of the candidates — the
	// hypothetical judge scores what the vector index measured and nothing else — so a
	// short verdict is no longer wrong by itself. What is still wrong, and what this
	// re-pins, is a verdict that is not ABOUT the set it was asked about. The service
	// providers' count check did not go away: it moved to where the promise is, and
	// TestSending_RefusesAServiceThatScoresTheWrongNumber holds it.
	t.Run("the judge names a candidate it was not given", func(t *testing.T) {
		c := rerankFixture(t, "a.md", "b.md", "c.md")
		j := &fakeJudge{verdict: []Score{{At: 0, Value: 1}, {At: 7, Value: 2}}}
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Calls)
		require.Equal(t, 1, res.Degraded)
		require.ErrorContains(t, res.Err, "scored candidate 7 of 3")
	})

	t.Run("the judge names one twice", func(t *testing.T) {
		c := rerankFixture(t, "a.md", "b.md", "c.md")
		j := &fakeJudge{verdict: []Score{{At: 1, Value: 1}, {At: 1, Value: 2}}}
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Degraded)
		require.ErrorContains(t, res.Err, "scored candidate 1 twice")
	})

	t.Run("the judge scores none of them", func(t *testing.T) {
		c := rerankFixture(t, "a.md", "b.md", "c.md")
		j := &fakeJudge{verdict: []Score{}}
		out, res := judged(t, c, j).rerank(context.Background())
		require.Equal(t, c.Keys(), out.Keys())
		require.Equal(t, 1, res.Degraded)
		require.ErrorContains(t, res.Err, "scored none of 3 candidates",
			"a judge that ranked nothing did not rank, and the verdict is not cached")
	})
}

// TestRerank_JudgeNotReproducibleIsADegradeAndNotAnOrdering is the specific case
// the verification re-read exists to produce. A ranking read while the judge was
// scoring somebody else's pairs in the same decode must not become an ordering —
// "keep the ranking you had" is the only response that does not silently turn a
// contaminated reading into a result — and the distinct error survives to the trace.
func TestRerank_JudgeNotReproducibleIsADegradeAndNotAnOrdering(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_JudgeNotReproducibleIsADegradeAndNotAnOrdering")()
	// The sentinel the HTTP judge returns; matched by identity through errors.Is,
	// which is what makes it worth being a distinct error at all.
	errNotReproducible := errors.New("librarian: cross-encoder did not reproduce its own score")

	c := rerankFixture(t, "a.md", "b.md", "c.md")
	j := &fakeJudge{err: errNotReproducible}

	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, c.Keys(), out.Keys(), "the retrieval order stands")
	require.Equal(t, 1, res.Degraded)
	require.ErrorIs(t, res.Err, errNotReproducible)
}

// TestRerank_NothingToRank. A nil judge is the shipped configuration — absent, not
// broken — and a set of fewer than two cannot be reordered. Neither is an attempt,
// so neither is counted: a trace showing zero calls means the judge was never asked.
func TestRerank_NothingToRank(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_NothingToRank")()
	c := rerankFixture(t, "a.md", "b.md", "c.md")

	out, res := c.rerank(context.Background())
	require.Equal(t, c.Keys(), out.Keys())
	require.Equal(t, RerankOutcome{}, res)

	one := rerankFixture(t, "a.md")
	j := &fakeJudge{scores: []float64{1}}
	out, res = judged(t, one, j).rerank(context.Background())
	require.Equal(t, one.Keys(), out.Keys())
	require.Equal(t, RerankOutcome{}, res)
	require.Equal(t, 0, j.calls)

	// A set with no field has no corpus to ask for a passage, so it is not an
	// attempt either — the same shape as a nil judge, and the state a zero C is in.
	var none C
	out, res = none.rerank(context.Background())
	require.Equal(t, 0, out.Len())
	require.Equal(t, RerankOutcome{}, res)
	require.Equal(t, 0, j.calls)
}

// TestTheJudgeIsShownWhatTheAnswerCanHoldAndNoMore. The judge is asked about the
// candidates the answer can offer and no more; everything beyond keeps its place. The
// bound is on what is JUDGED, never on what is returned.
//
// It was TestRerank_OffersAtMostRerankCandidates, and the number it named — a constant 30
// standing beside the caller's limit — is what the expression removes. A reranker
// reorders and never adds, so a candidate past what the answer offers cannot reach a
// reader whatever the judge says: showing it to a model is the thing "cut before the
// model sees it" is about.
func TestTheJudgeIsShownWhatTheAnswerCanHoldAndNoMore(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheJudgeIsShownWhatTheAnswerCanHoldAndNoMore")()
	const limit = 10
	keys := make([]string, 0, limit+5)
	for i := 0; i < limit+5; i++ {
		keys = append(keys, string(rune('a'+i%26))+string(rune('0'+i/26))+".md")
	}
	c := rerankFixtureAt(t, limit, keys...)

	scores := make([]float64, limit)
	j := &fakeJudge{scores: scores}
	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, 0, res.Degraded, "the pool and the score list must agree in length")
	require.Len(t, j.gotPass, limit,
		"the answer offers ten rows, so ten is what the judge is shown — the other five cannot reach a reader")
	require.Equal(t, c.Len(), out.Len(), "and the set that comes back is the whole of it")
}

// TestRerank_ResultCarriesTheGuarantee. Same point as the MMR case: a reranked set
// is still the type, so nothing downstream revalidates it.
func TestRerank_ResultCarriesTheGuarantee(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_ResultCarriesTheGuarantee")()
	c := rerankFixture(t, "a.md", "b.md", "c.md")
	j := &fakeJudge{scores: []float64{1, 2, 3}}

	out, _ := judged(t, c, j).rerank(context.Background())
	require.Equal(t, []string{"a.md", "c.md", "b.md"}, out.Keys())

	sel, err := out.MMR(1.0, 0)
	require.NoError(t, err)
	require.Equal(t, out.Keys(), sel.Keys())
}

// TestTheJudgeIsHandedTheLocatedWords (2026-09-06, directives/2026-09-06-the-excerpt-lands.md
// §3): the reranker's passage is the excerpt Locate attached — the grown span every
// reader is handed — and not the words a candidate carried into the derivation. The
// derivation locates the seated candidates and re-admits them before it asks the judge
// (C.located, then C.rerank), so the passage the judge scores is the text the row will
// be served with, which what-reaches-the-reader §4.5 decided.
func TestTheJudgeIsHandedTheLocatedWords(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheJudgeIsHandedTheLocatedWords")()
	corpus := &testCorpus{name: "located-passages", located: map[string]document.Chunk{}, vec: mustVec([]float64{1, 1, 1})}
	judge := &fakeJudge{}
	corpus.judge = judge
	keys := []string{"a.md", "b.md", "c.md"}
	for i, k := range keys {
		v := make([]float64, len(keys))
		v[i] = 1
		ch, err := document.NewStoredChunk(document.NewFileRef(k), 0, document.Span{},
			[]document.Window{{Vec: mustVec(v)}}, "the head of "+k, false)
		require.NoError(t, err)
		corpus.meanings = append(corpus.meanings, ch)
		// What Locate hands back: the same chunk, worded with the grown excerpt.
		corpus.located[k] = ch.Worded("the grown excerpt of " + k)
	}
	judge.scores = []float64{0.1, 0.2, 0.3}
	q := askOf(t, corpus, "a question", len(keys))
	_, outcome, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, outcome.Calls, "the judge was not asked")
	require.Equal(t, len(keys), len(judge.gotPass))
	for _, p := range judge.gotPass {
		require.True(t, strings.HasPrefix(p, "the grown excerpt of "),
			"the judge was handed %q, which is not the located excerpt", p)
	}
}
