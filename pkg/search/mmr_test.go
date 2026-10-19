package search

import (
	"math"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestMMR_FirstPickIsTheTopRankedAtEveryLambda. The first pick has an empty
// selected set, so its penalty term has nothing to measure. That is not a special
// case bolted on for lambda = 0 — it falls out of the definition — and it is what
// makes the top of a half's ranking survive every lambda.
func TestMMR_FirstPickIsTheTopRankedAtEveryLambda(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_FirstPickIsTheTopRankedAtEveryLambda")()
	c := seatedSet(anyQ(t))
	// "top.md" leads and is a near-duplicate of the next two, so at a low lambda
	// everything about it except its rank argues against picking it.
	mustSeat(t, &c, "top.md", 1.0, unit(1, 0, 0))
	mustSeat(t, &c, "dup1.md", 0.9, unit(1, 0.01, 0))
	mustSeat(t, &c, "dup2.md", 0.8, unit(1, 0, 0.01))
	mustSeat(t, &c, "other.md", 0.2, unit(0, 0, 1))

	for _, lambda := range []float64{0, 0.25, 0.5, 0.75, 1} {
		sel, err := c.MMR(lambda, 0)
		require.NoError(t, err)
		require.Equal(t, "top.md", sel.Keys()[0], "lambda=%v", lambda)
	}
}

// TestMMR_PenaltyIsMaxNotMean. The two differ, and the difference is the whole
// reason max is the right one: one near-duplicate already selected is enough.
//
// After a.md and b.md are selected, "clone.md" is IDENTICAL to a.md and orthogonal
// to b.md (max 1.0, mean 0.5), while "spread.md" sits at 0.6 from both (max 0.6,
// mean 0.6). Under max, clone is the more redundant and spread is picked first.
// Under a mean, clone's 0.5 would beat spread's 0.6 and the order would reverse —
// so this test fails if the penalty is ever softened to an average.
func TestMMR_PenaltyIsMaxNotMean(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_PenaltyIsMaxNotMean")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "a.md", 1.0, unit(1, 0, 0))
	mustSeat(t, &c, "b.md", 0.9, unit(0, 1, 0))
	mustSeat(t, &c, "clone.md", 0.5, unit(1, 0, 0))
	mustSeat(t, &c, "spread.md", 0.5, unit(0.6, 0.6, math.Sqrt(0.28)))

	sel, err := c.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "b.md", "spread.md", "clone.md"}, sel.Keys(),
		"max: clone is fully redundant with a.md. A mean would have picked clone third")
}

// TestMMR_ALoserIsRescoredAndCanWinALaterRound. A candidate's score is not fixed in
// advance — it is recomputed against the set selected SO FAR — so losing a round is
// not elimination.
//
// Round 2 is won by w.md, and in it p.md outscores q.md. Selecting w.md then makes
// p.md redundant (cos 0.9) while leaving q.md alone (cos 0), and round 3 reverses
// them. If losers were dropped, or scored once, q.md could never overtake p.md.
func TestMMR_ALoserIsRescoredAndCanWinALaterRound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_ALoserIsRescoredAndCanWinALaterRound")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "a.md", 1.00, unit(1, 0, 0, 0))
	mustSeat(t, &c, "w.md", 0.80, unit(0, 1, 0, 0))
	mustSeat(t, &c, "p.md", 0.60, unit(0, 0.9, math.Sqrt(0.19), 0)) // 0.9 from w.md, 0 from a.md
	mustSeat(t, &c, "q.md", 0.55, unit(0.2, 0, 0, math.Sqrt(0.96))) // 0.2 from a.md, 0 from w.md

	// Round 2 on its own: with only a.md selected, p.md scores 0.30 and q.md 0.175,
	// so p.md is ahead of q.md at the moment it loses to w.md.
	two, err := c.MMR(0.5, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "w.md"}, two.Keys())

	full, err := c.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "w.md", "q.md", "p.md"}, full.Keys(),
		"q.md lost round 2 to p.md and won round 3, because selecting w.md changed p.md's penalty")
}

// TestMMR_SelectionStopsAtN. The remaining candidates are not selected and are
// absent from the returned set — the caller decides what to do with a document its
// half did not rank, and this type does not decide it for them.
func TestMMR_SelectionStopsAtN(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_SelectionStopsAtN")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "a.md", 1.0, unit(1, 0, 0))
	mustSeat(t, &c, "b.md", 0.9, unit(0, 1, 0))
	mustSeat(t, &c, "c.md", 0.8, unit(0, 0, 1))

	sel, err := c.MMR(0.5, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"a.md", "b.md"}, sel.Keys())

	for _, n := range []int{0, 3, 99} {
		all, aerr := c.MMR(0.5, n)
		require.NoError(t, aerr)
		require.Equal(t, 3, all.Len(), "n=%d selects everything and only permutes", n)
	}
}

// TestMMR_ValidatesLambdaAndN. Both are rejected rather than clamped: answering a
// different question than the one asked is how a later sweep reports a curve it
// never measured.
func TestMMR_ValidatesLambdaAndN(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_ValidatesLambdaAndN")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "a.md", 1.0, unit(1, 0))
	mustSeat(t, &c, "b.md", 0.5, unit(0, 1))

	for _, lambda := range []float64{-0.0001, 1.0001, -1, 2, math.NaN()} {
		_, err := c.MMR(lambda, 0)
		require.ErrorIs(t, err, ErrLambdaOutOfRange, "lambda=%v", lambda)
	}
	for _, lambda := range []float64{0, 0.5, 1} {
		_, err := c.MMR(lambda, 0)
		require.NoError(t, err, "lambda=%v", lambda)
	}
	_, err := c.MMR(0.5, -1)
	require.ErrorIs(t, err, ErrNegativeN)
}

// TestMMR_LambdaOneReproducesTheReceiversOrder. At lambda = 1 the penalty is
// multiplied by zero, so the score is a monotone function of relevance and the
// selection is the receiver's own ranking — including how the half broke its own
// ties, which is why nothing here sorts.
//
// The receiver is deliberately stuffed with near-duplicates: at any lambda below 1
// they would be reordered, so this asserts the identity rather than an accident of
// the fixture.
func TestMMR_LambdaOneReproducesTheReceiversOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_LambdaOneReproducesTheReceiversOrder")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "first.md", 0.90, unit(1, 0, 0))
	mustSeat(t, &c, "second.md", 0.89, unit(1, 0.01, 0))
	mustSeat(t, &c, "third.md", 0.88, unit(1, 0, 0.01))
	mustSeat(t, &c, "fourth.md", 0.80, unit(0, 0, 1))

	sel, err := c.MMR(1.0, 0)
	require.NoError(t, err)
	require.Equal(t, c.Keys(), sel.Keys())

	// Truncation at n keeps the same prefix, so the identity holds for a capped
	// selection too.
	head, err := c.MMR(1.0, 2)
	require.NoError(t, err)
	require.Equal(t, []string{"first.md", "second.md"}, head.Keys())

	// And the identity is not vacuous: below 1 the duplicates move. fourth.md's
	// relevance is close enough to the pack that a tenth of a redundancy penalty is
	// enough to lift it over two near-copies of first.md.
	moved, err := c.MMR(0.9, 0)
	require.NoError(t, err)
	require.Equal(t, []string{"first.md", "fourth.md", "second.md", "third.md"}, moved.Keys(),
		"if lambda=0.9 also reproduced the receiver's order the fixture would prove nothing")
}

// TestMMR_ResultCarriesTheGuarantee is the point of returning the type: a selection
// can be fed back into MMR, or into RRF or Rerank, without anything revalidating it.
func TestMMR_ResultCarriesTheGuarantee(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_ResultCarriesTheGuarantee")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "a.md", 1.0, unit(1, 0))
	mustSeat(t, &c, "b.md", 0.5, unit(0, 1))

	once, err := c.MMR(0.5, 0)
	require.NoError(t, err)
	twice, err := once.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, once.Keys(), twice.Keys())
}

// BenchmarkMMR_Lambda1 and BenchmarkMMR_LambdaBelow1 measure the claim that the
// penalty term is not evaluated when it cannot affect the result. The two differ
// only in lambda; the difference between them is the cosines the previous
// implementation paid for a term it then multiplied by zero.
func BenchmarkMMR_Lambda1(b *testing.B)      { benchmarkMMR(b, 1.0) }
func BenchmarkMMR_LambdaBelow1(b *testing.B) { benchmarkMMR(b, 0.999) }

func benchmarkMMR(b *testing.B, lambda float64) {
	const (
		candidates = 30
		dims       = 768
	)
	q, err := Ask(&testCorpus{name: "bench"}, "a question", "content", ModeHybrid, candidates, "", "")
	if err != nil {
		b.Fatal(err)
	}
	c := seatedSet(q)
	for i := 0; i < candidates; i++ {
		v := make([]float64, dims)
		for d := range v {
			v[d] = math.Sin(float64(i*dims+d)) + 1.5
		}
		key := string(rune('a'+i%26)) + string(rune('a'+i/26))
		if err := c.admit(chunkWithVec(key, 0, v), float64(candidates-i)); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := c.MMR(lambda, 0); err != nil {
			b.Fatal(err)
		}
	}
}

// TestMMR_SelectsNAtEveryLambdaAndLambdaDecidesOnlyWhich is what makes mmrLambda a
// WEIGHT and not a threshold in disguise (2026-09-04, open.md H). Over one set with a
// live redundancy tradeoff, the selection is exactly n at every lambda in [0, 1] — the
// seats' cut is the same size whatever the value — while the selection's CONTENT moves
// between the relevance end and the shipped value, which is the one thing the weight
// decides. A cosine floor smuggled into the objective would change the count at some
// lambda; a lambda that changed nothing would make the fixture's own difference vanish.
func TestMMR_SelectsNAtEveryLambdaAndLambdaDecidesOnlyWhich(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_SelectsNAtEveryLambdaAndLambdaDecidesOnlyWhich")()
	c := seatedSet(anyQ(t))
	mustSeat(t, &c, "a.md", 0.90, unit(1, 0, 0, 0, 0))       // the top
	mustSeat(t, &c, "b.md", 0.88, unit(0.92, 0.39, 0, 0, 0)) // near-copy of a
	mustSeat(t, &c, "c.md", 0.86, unit(0.30, 0, 0, 0.95, 0)) // diverse
	mustSeat(t, &c, "d.md", 0.84, unit(0.90, 0, 0.44, 0, 0)) // near-copy of a
	mustSeat(t, &c, "e.md", 0.55, unit(0.20, 0, 0, 0, 0.98)) // diverse, less relevant
	mustSeat(t, &c, "f.md", 0.40, unit(0.95, 0.18, 0.18, 0.15, 0))

	const n = 4
	picks := map[float64][]string{}
	for _, lambda := range []float64{0, 0.25, 0.5, mmrLambda, 0.75, 1} {
		sel, err := c.MMR(lambda, n)
		require.NoError(t, err)
		require.Equalf(t, n, sel.Len(), "lambda=%v selected %d of %d; MMR selects n at every lambda — nothing is admitted or refused by the weight", lambda, sel.Len(), c.Len())
		require.Equalf(t, "a.md", sel.Keys()[0], "lambda=%v: the first pick is the retrieval's own top", lambda)
		picks[lambda] = sel.Keys()
		t.Logf("lambda=%.2f picks %v", lambda, sel.Keys())

		// And asked for everything, it returns everything: no candidate is REFUSED at
		// any lambda. This is the assertion a floor cannot hide behind — a cut that only
		// removes what n would not have selected anyway is invisible above, and visible
		// here, because here n is the whole set and every candidate must come back.
		all, err := c.MMR(lambda, c.Len())
		require.NoError(t, err)
		require.ElementsMatchf(t, c.Keys(), all.Keys(),
			"lambda=%v: asked for all %d, MMR returned %d — a candidate was refused, which is a threshold and not a weight", lambda, c.Len(), all.Len())
	}
	// FIXTURE: the weight decides something on this set — the relevance end and the
	// shipped value select different documents — or the count assertion above would be
	// holding over a set where lambda is inert.
	require.NotEqualf(t, picks[1], picks[mmrLambda],
		"FIXTURE: lambda=1 and lambda=%v select the same %d documents, so this set poses no redundancy tradeoff", mmrLambda, n)
}
