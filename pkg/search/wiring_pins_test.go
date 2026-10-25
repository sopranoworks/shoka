package search

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The pins whose subject is the ANSWER, in the package the answer is made in.
//
// What is here is what can only be said from inside: R carries C's order, the cut keeps
// the newest document, and a bounded answer counts every row. The pins whose subject is
// the SHIPPED path go through the door and live beside it (internal/storage), because a
// pin that calls a stage cannot observe that the path calls it.

// pinAxis is one document per dimension: every pair orthogonal, so a cosine between two
// of them is zero and nothing is declined except what a fixture makes resemble something.
func pinAxis(dims, i int) []float64 {
	v := make([]float64, dims)
	v[i] = 1
	return v
}

// TestMMRFillsTheSeatsFromTheWindow and TestRRFFusesBothHalvesInTheProductionPath were
// here, and they are gone (2026-08-22 §1e). Both drove ToCvec and inspected what a stage
// returned — a form that cannot observe the thing the exercise was about, because the pin
// is itself a caller of the stage — and the MMR one declined a single near-copy at cosine
// 0.9988, which every lambda in (0,1] declines, so it was satisfied by any setting.
//
// What replaces them puts a corpus in front of the DOOR and judges the rows:
// storage.TestTheAnswerIsNotThirtyWaysOfSayingOneThing and
// storage.TestBothHalvesReachTheRowsAndNeitherOrderIsTheAnswer.

// TestTheAnswersRowsAreTheRankingsOrder is §5's R pin, in both of the cases §4 names: with
// a term signal and without one.
//
// R carries C's order and cuts at the limit. It builds no order — there is no branch in
// it that sorts by a number — so the rows the caller reads are the ranking's own prefix.
//
// BREAK AND RESTORE (2026-08-22 §5): give orderByRanking an order of its own — one line,
// `return ps[ia].key < ps[ib].key`, which is the shape of the comparator that was there —
// and both halves fail:
//
//	--- FAIL: TestTheAnswersRowsAreTheRankingsOrder/with_a_term_signal
//	    Error: Not equal: expected: []string{"f.md","e.md","d.md","c.md","b.md","a.md"}
//	                      actual  : []string{"a.md","b.md","c.md","d.md","e.md","f.md"}
//	    Messages: the rows are still the ranking's order
func TestTheAnswersRowsAreTheRankingsOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnswersRowsAreTheRankingsOrder")()
	const dims = 8
	paths := []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md"}

	build := func(withTerms bool) (*testCorpus, Q) {
		corpus := &testCorpus{name: "r-pin", vec: mustVec(pinAxis(dims, 6))}
		corpus.byMeaning = map[string]Retrieved{}
		for i, p := range paths {
			ch := chunkWithVec(p, 0, pinAxis(dims, i))
			corpus.meanings = append(corpus.meanings, ch)
			// What the ANSWER asks the meaning retrieval for. The cosine here
			// DESCENDS with the ranking on purpose: a comparator that read it would
			// invert the fixture and this test would say so.
			corpus.byMeaning[p] = Retrieved{At: ch, Score: float64(len(paths)-i) / 10}
		}
		if withTerms {
			corpus.byTerms = map[string]float64{}
			for i, p := range paths {
				corpus.terms = append(corpus.terms, atNoVector(p, float64(len(paths)-i)))
				corpus.byTerms[p] = float64(len(paths) - i)
			}
		}
		// A judge that reverses whatever it is given, so the ranking the answer must
		// carry is not the retrieval's own and cannot be reproduced by accident.
		corpus.judge = judgePin(func(_ context.Context, _ string, cs []Candidate) ([]Score, error) {
			out := make([]Score, len(cs))
			for i := range out {
				out[i] = Score{At: i, Value: float64(i)}
			}
			return out, nil
		})
		return corpus, askOf(t, corpus, "a question", 0)
	}

	for _, tc := range []struct {
		name  string
		terms bool
	}{
		{"with a term signal", true},
		{"no term signal", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, q := build(tc.terms)
			ranked, _, err := q.ToCvec(context.Background())
			require.NoError(t, err)
			want := ranked.Keys()

			res := ranked.MakeResult()
			got := make([]string, 0, len(res.Matches))
			for _, m := range res.Matches {
				got = append(got, m.Path)
			}
			require.Equal(t, want, got,
				"the rows are still the ranking's order (%s)", tc.name)
		})
	}

	// And the limit is a cut of that same order, not a second ordering.
	_, q := build(true)
	ranked, _, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	want := ranked.Keys()
	held, past := ranked.arranged(3)
	require.True(t, past, "there were more additions than the answer had room for")
	got := make([]string, 0, len(held))
	for _, cd := range held {
		got = append(got, cd.Key())
	}
	require.Equal(t, want[:2], got[:2], "a cut keeps the ranking's own prefix")
}

// TestTheAnswerKeepsTheNewestDocumentWhenItCuts is the reservation §4 moved inside: the
// last of the `limit` places is the newest document's, so a corrective filed today
// survives a cut that would otherwise take the tail it sits in.
//
// It was pkg/librarian.TruncatePreservingRecency, applied to the answer by two consumers
// AFTER the path had handed it over. This is the same guarantee where the cut is.
func TestTheAnswerKeepsTheNewestDocumentWhenItCuts(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheAnswerKeepsTheNewestDocumentWhenItCuts")()
	corpus := &testCorpus{name: "recency-pin", byTerms: map[string]float64{}}
	q := askOf(t, corpus, "beacon", 3)
	c := q.candidates(10, aPool)
	// The ranking's order, oldest-first by name on purpose: the newest document is in
	// the tail a positional cut would take.
	for _, p := range []string{
		"2026-01-01-a.md", "2026-01-02-b.md", "2026-01-03-c.md",
		"2026-01-04-d.md", "2026-07-30-corrective.md",
	} {
		require.NoError(t, c.admit(namedChunk(t, p, 0, "text"), 1))
		corpus.byTerms[p] = 1
	}

	held, past := c.arranged(3)
	require.True(t, past)
	got := make([]string, 0, len(held))
	for _, cd := range held {
		got = append(got, cd.Key())
	}
	require.Equal(t, []string{"2026-01-01-a.md", "2026-01-02-b.md", "2026-07-30-corrective.md"}, got,
		"the last place goes to the newest document, not to the next one in order")

	// It costs exactly one place, and only when the newest is outside what fits.
	held, past = c.arranged(5)
	require.False(t, past)
	require.Len(t, held, 5, "a set that fits is not touched at all")
}

// TestABoundedAnswerCountsEveryRowAndStillKeepsTheNewest is the second half of §4's cut,
// and it is the case that broke both temporal live gates when it was missing.
//
// A question asked with BoundingTheAnswer is the LIBRARIAN's: its `limit` bounds every row
// rather than the additions alone, because its result is a bounded set of passages and a row
// is not smaller for having been found by the substring walk. The librarian used to apply
// that bound itself, after receiving the answer, with a hand-applied copy of the
// keep-the-newest rule — and when the bound moved inside but the exemption stayed, a
// corpus in which EVERY document contains the query as a literal produced an answer where
// nothing was an addition, nothing was cut, and the consumer's positional cut took the
// newest document away. Both temporal gates went red on exactly that.
//
// So the two facts are pinned together: the bound counts exempt rows, and the reservation
// covers them.
func TestABoundedAnswerCountsEveryRowAndStillKeepsTheNewest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundedAnswerCountsEveryRowAndStillKeepsTheNewest")()
	paths := []string{
		"2026-01-01-a.md", "2026-01-02-b.md", "2026-01-03-c.md",
		"2026-01-04-d.md", "2026-07-30-corrective.md",
	}
	build := func(bounded bool) ([]string, bool) {
		corpus := &testCorpus{name: "bound-pin", byPhrase: map[string]Retrieved{}}
		q := askOf(t, corpus, "beacon", 3)
		if bounded {
			q = q.BoundingTheAnswer()
		}
		c := q.candidates(10, aPool)
		for _, p := range paths {
			ch := namedChunk(t, p, 0, "text")
			require.NoError(t, c.admit(ch, 1))
			// Every one of them found by the substring walk, which is what makes them
			// exempt from the tool's limit.
			corpus.byPhrase[p] = Retrieved{At: ch, Score: 1}
		}
		held, past := c.arranged(3)
		out := make([]string, 0, len(held))
		for _, cd := range held {
			out = append(out, cd.Key())
		}
		return out, past
	}

	unbounded, past := build(false)
	require.False(t, past, "the tool's limit does not bound a substring match")
	require.Equal(t, paths, unbounded,
		"and every one of them reaches the caller (docs/contracts/mcp-v1.md#clause-search-superset)")

	bounded, past := build(true)
	require.True(t, past, "a bounded answer stopped rather than ended")
	require.Equal(t, []string{"2026-01-01-a.md", "2026-01-02-b.md", "2026-07-30-corrective.md"}, bounded,
		"three rows, and the last place is the newest document's")
}

// judgePin adapts a function to Judge, so a pin can install one the way the store does.
//
// Its signature used to be the old string seam's; it is the stage's own now, so a pin can
// see what a judge is shown — the candidates, with the words and the vector each carries.
type judgePin func(ctx context.Context, phrase string, cs []Candidate) ([]Score, error)

func (f judgePin) Rank(ctx context.Context, phrase string, cs []Candidate) ([]Score, error) {
	return f(ctx, phrase, cs)
}
