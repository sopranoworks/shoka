package search

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// The wiring pins (2026-08-22 directive §5).
//
// Each one fails if the SHIPPED path stops exercising the stage it is about. They are
// ordinary tests, in the ordinary suite, and none of them calls a stage the production
// derivation does not call: the subject is ToCvec and MakeResult, at the parameters
// derive.go ships, and what is asserted is what came out of them.
//
// A unit test of a function whose production call site never invokes it is not one of
// these. That distinction is the whole reason this file exists: MMR was correct and
// unreached for four days, and the reranking seam had no caller at all outside two tests
// — both facts invisible to a suite full of tests that called the functions directly.

// pinAxis is one document per dimension: every pair orthogonal, so a cosine between two
// of them is zero and MMR has nothing to decline except what a fixture makes resemble
// something.
func pinAxis(dims, i int) []float64 {
	v := make([]float64, dims)
	v[i] = 1
	return v
}

// pinQuery descends across the axes, so the cosine ranking of the axis documents is
// simply their index: document 0 first.
func pinQuery(dims int) []float64 {
	v := make([]float64, dims)
	for i := range v {
		v[i] = float64(dims - i)
	}
	return v
}

// pinNear is a near-copy of axis 0: the same direction with a trace of the last one, so
// its cosine with document 0 is above 0.999 and its cosine with the question is a hair
// below document 0's. The relevance order would take it second. It is what MMR is for.
func pinNear(dims int) []float64 {
	v := make([]float64, dims)
	v[0], v[dims-1] = 1, 0.05
	return v
}

// TestMMRFillsTheSeatsFromTheWindow is §5's MMR pin, over the production derivation at
// the production parameters.
//
//	2 x seats in       — the half is opened at Q.window and the retrieval is pulled to it
//	seats out          — MMR selects that many, which is what the widening was for
//	a redundant candidate declined — the near-copy the relevance order would have taken
//
// BREAK AND RESTORE (2026-08-22 §5): with n back at 0 — MMR selecting everything, which
// is what shipped until this change — this fails on all three at once:
//
//	--- FAIL: TestMMRFillsTheSeatsFromTheWindow
//	    Error: Not equal: expected: 30 actual: 60
//	    Messages: MMR selects the seats out of the window; a set that comes back the
//	              width of the window is a pass-through
func TestMMRFillsTheSeatsFromTheWindow(t *testing.T) {
	const dims = 64
	corpus := &testCorpus{name: "mmr-pin", vec: mustVec(pinQuery(dims))}
	// The retrieval's own ranking: document 0, then its near-copy, then the rest by
	// cosine. Offered in that order, which is what a cosine retrieval hands over.
	corpus.meanings = append(corpus.meanings,
		chunkWithVec("d00.md", 0, pinAxis(dims, 0)),
		chunkWithVec("near.md", 0, pinNear(dims)))
	for i := 1; i < dims; i++ {
		corpus.meanings = append(corpus.meanings, chunkWithVec(fmt.Sprintf("d%02d.md", i), 0, pinAxis(dims, i)))
	}

	q := askOf(t, corpus, "a question", 0)
	seats := q.Seats()
	ranked, _, err := q.ToCvec(context.Background())
	require.NoError(t, err)

	require.Equal(t, 2*seats+1, corpus.meaningsPulled,
		"the half is opened at the window — twice the seats — and the retrieval is pulled to it")
	require.Equal(t, seats, ranked.Len(),
		"MMR selects the seats out of the window; a set that comes back the width of the "+
			"window is a pass-through")

	keys := ranked.Keys()
	require.Equal(t, "d00.md", keys[0], "the top of the retrieval's own ranking is taken at every lambda")
	require.NotContains(t, keys, "near.md",
		"the near-copy of d00.md (cosine 0.9988 with it) is what the seats are widened to be "+
			"able to decline; taking it would be truncation wearing MMR's name")
	require.Contains(t, keys, fmt.Sprintf("d%02d.md", seats-1),
		"and a document further down the relevance order took the place it would have had")

	// The declining is a measurement and not a rule: the cosine that did it is real.
	near, d00 := mustVec(pinNear(dims)), mustVec(pinAxis(dims, 0))
	cos, cerr := vector.Cosine(near, d00)
	require.NoError(t, cerr)
	require.Greater(t, cos, 0.998, "the fixture's near-copy really is one (measured 0.9988)")
}

// TestRRFFusesBothHalvesInTheProductionPath is §5's RRF pin: the two halves disagree, and
// what comes out of ToCvec is neither of them.
//
// BREAK AND RESTORE (2026-08-22 §5): returning one half's order from C.RRF — `return c,
// nil` — fails it:
//
//	--- FAIL: TestRRFFusesBothHalvesInTheProductionPath
//	    Error: Should not be: []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md"}
//	    Messages: the fused order must not be the meaning half's own
func TestRRFFusesBothHalvesInTheProductionPath(t *testing.T) {
	const dims = 8
	meaning := []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md"}
	term := []string{"d.md", "a.md", "f.md", "b.md", "c.md", "e.md"}
	axis := map[string]int{"a.md": 0, "b.md": 1, "c.md": 2, "d.md": 3, "e.md": 4, "f.md": 5}

	corpus := &testCorpus{name: "rrf-pin", vec: mustVec(pinAxis(dims, 6))}
	for _, p := range meaning {
		corpus.meanings = append(corpus.meanings, chunkWithVec(p, 0, pinAxis(dims, axis[p])))
	}
	// The term retrieval's own ranking, BM25 descending. Its candidates carry no
	// vector, which is the ordinary case for a document the index does not hold.
	for i, p := range term {
		corpus.terms = append(corpus.terms, atNoVector(p, float64(len(term)-i)))
	}

	q := askOf(t, corpus, "a question", 0)
	ranked, _, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	got := ranked.Keys()

	require.ElementsMatch(t, meaning, got, "the fused set is the union of the two halves")
	require.NotEqual(t, meaning, got, "the fused order must not be the meaning half's own")
	require.NotEqual(t, term, got, "nor the term half's")

	// And it is the arithmetic, not a third rule: every key's fused score is the sum of
	// its two reciprocal ranks, and the order is that sum descending.
	score := func(p string) float64 {
		s := 0.0
		for i, k := range meaning {
			if k == p {
				s += rrfWeight(i)
			}
		}
		for i, k := range term {
			if k == p {
				s += rrfWeight(i)
			}
		}
		return s
	}
	for i := 1; i < len(got); i++ {
		require.GreaterOrEqual(t, score(got[i-1])+1e-12, score(got[i]),
			"the fused order is the reciprocal-rank sum, descending: %s then %s", got[i-1], got[i])
	}
	require.Equal(t, "a.md", got[0])
	require.Equal(t, "d.md", got[1],
		"fourth by meaning and first by terms, which neither half says on its own")
}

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
		corpus.judge = judgePin(func(_ context.Context, _ string, passages []string) ([]float64, error) {
			out := make([]float64, len(passages))
			for i := range out {
				out[i] = float64(i)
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
// rather than the additions alone, because its reader is a context window and a document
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
type judgePin func(ctx context.Context, query string, passages []string) ([]float64, error)

func (f judgePin) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	return f(ctx, query, passages)
}
