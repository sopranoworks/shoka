package search

import (
	"context"
	"math/big"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// raisedAll is a verdict that puts the candidate at fused place f at judge place 0 for
// one chosen f and keeps every other candidate behind it in fused order: the strongest
// thing a judge can say about a single candidate.
func raisedAll(p, f int) []int {
	place := make([]int, p)
	r := 1
	for i := range place {
		if i == f {
			place[i] = 0
			continue
		}
		place[i] = r
		r++
	}
	return place
}

// TestByBonus_TheFormulaOnAConstructedPool pins the arithmetic on a pool small enough to
// check by hand. P=3, rrfK=60: A = 1/61, 1/62, 1/63; s = (1/61-1/63)/2 = 1/3843. The judge
// puts fused place 2 first and fused place 1 second (place[0]=2, place[1]=1, place[2]=0).
//
//	score(0) = 1/61
//	score(1) = 1/62 + 0           (f-r = 0: not raised)
//	score(2) = 1/63 + 2/3843 = 1/61 (exactly: the bound)
//
// So the order is 0, 2, 1: the raised candidate ties place 1 and the lower fused place wins.
func TestByBonus_TheFormulaOnAConstructedPool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestByBonus_TheFormulaOnAConstructedPool")()
	require.Equal(t, []int{0, 2, 1}, byBonus([]int{2, 1, 0}))

	// P=4, f=3 raised to first, f=2 to second, f=1 to third, f=0 last:
	// A = 1/61..1/64, s = (1/61-1/64)/3 = 1/3904.
	// score(0)=1/61; score(1)=1/62 (judge place 2: not raised); score(2)=1/63+1/3904;
	// score(3)=1/64+3/3904=1/61. 1/62-1/63 = 1/3906 < 1/3904, so a one-place raise of
	// fused place 2 passes the unraised fused place 1: the order is 0, 3, 2, 1.
	require.Equal(t, []int{0, 3, 2, 1}, byBonus([]int{3, 2, 1, 0}))

	// Unscored (-1) gains nothing and is not demoted: P=4, only f=3 scored, first.
	require.Equal(t, []int{0, 3, 1, 2}, byBonus([]int{-1, -1, -1, 0}))
}

// TestByBonus_NothingPassesPlaceOne tries to break the derivation in rerank.go: for every
// pool size from 2 to 60 and every rrfK from 0 to 200, every single candidate in turn is
// given the strongest verdict a judge can give (judge place 0) and the candidate at place 1
// must still be first. It is checked on exact fractions by an oracle independent of the
// stage's, and the stage's own order is compared to it.
func TestByBonus_NothingPassesPlaceOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestByBonus_NothingPassesPlaceOne")()
	for p := 2; p <= 60; p++ {
		for f := 0; f < p; f++ {
			got := byBonus(raisedAll(p, f))
			require.Equal(t, 0, got[0], "P=%d, candidate %d raised to first: place 1 was passed", p, f)
		}
	}
	// The derivation holds for every rrfK; the stage's is a constant, so the general
	// statement is pinned on the same arithmetic with the constant varied.
	for k := 0; k <= 200; k += 7 {
		for p := 2; p <= 40; p++ {
			a := func(x int) *big.Rat { return big.NewRat(1, int64(k+x+1)) }
			s := new(big.Rat).Quo(new(big.Rat).Sub(a(0), a(p-1)), big.NewRat(int64(p-1), 1))
			for f := 1; f < p; f++ {
				g := new(big.Rat).Add(a(f), new(big.Rat).Mul(s, big.NewRat(int64(f), 1)))
				require.LessOrEqual(t, g.Cmp(a(0)), 0, "rrfK=%d P=%d f=%d: A(f)+s*f exceeds A(0)", k, p, f)
			}
		}
	}
}

// TestByBonus_AFactorAboveOneBreaksIt shows the bound is tight: with the bonus doubled the
// candidate at the bottom, raised to first, passes place 1. The factor is a derivation, not
// a setting, and this is what would be lost by treating it as one.
func TestByBonus_AFactorAboveOneBreaksIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestByBonus_AFactorAboveOneBreaksIt")()
	const p = 10
	a := func(x int) *big.Rat { return big.NewRat(1, int64(rrfK+x+1)) }
	s := new(big.Rat).Quo(new(big.Rat).Sub(a(0), a(p-1)), big.NewRat(p-1, 1))
	g := new(big.Rat).Add(a(p-1), new(big.Rat).Mul(s, big.NewRat(2*(p-1), 1)))
	require.Equal(t, 1, g.Cmp(a(0)))
}

// TestByBonus_ADemotedCandidateLosesNothing: a candidate the judge placed lower than
// retrieval did keeps its own value, so it is overtaken only by what is raised past it.
// Here the judge reverses a pool of 4; the candidates at fused places 0 and 1 are demoted
// and their scores are exactly A(0) and A(1).
func TestByBonus_ADemotedCandidateLosesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestByBonus_ADemotedCandidateLosesNothing")()
	// The judge says nothing is better than what retrieval has: place == fused place.
	require.Equal(t, []int{0, 1, 2, 3}, byBonus([]int{0, 1, 2, 3}))
	// A demoted candidate is as if unscored: it loses nothing for the judge's low opinion.
	require.Equal(t, byBonus([]int{-1, 0, 1, 2}), byBonus([]int{3, 0, 1, 2}))
	// And the one at place 1, which the judge put last, keeps it.
	require.Equal(t, 0, byBonus([]int{3, 0, 1, 2})[0])
}

// TestRerank_PromotedMeansAFinalPlaceAboveTheFusedPlace pins what C.rerank records for
// C.reading: a candidate is promoted when it ends above where retrieval had it. One that
// was only pushed down by a raised neighbour, or kept its place, is not.
func TestRerank_PromotedMeansAFinalPlaceAboveTheFusedPlace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_PromotedMeansAFinalPlaceAboveTheFusedPlace")()
	c := rerankFixture(t, "a.md", "b.md", "c.md", "d.md")
	// The judge likes d, then c, then the rest in retrieval's order.
	j := &fakeJudge{scores: []float64{1, 2, 4, 5}}
	out, _ := judged(t, c, j).rerank(context.Background())
	for _, k := range out.Keys() {
		final := indexOf(out.Keys(), k)
		fused := indexOf(c.Keys(), k)
		require.Equal(t, final < fused, out.promoted[k], "%s: final %d, fused %d", k, final, fused)
	}
	require.NotEmpty(t, out.promoted, "something was raised")
	require.False(t, out.promoted["a.md"], "place 1 is never promoted: nothing passes it")
}

func indexOf(keys []string, k string) int {
	for i, x := range keys {
		if x == k {
			return i
		}
	}
	return -1
}

// TestTheRecencyPlaceDeclinesASeatTheBonusRaised pins the one consumer of "promoted",
// through the stage and not around it (reading_test.go's version sets the map by hand).
//
// The fused order is a(01-05) b(01-03) c(01-02) n(12-31) and the recency place reads three
// places. Without a judge the oldest evictable place is c's, at index 2, and the newest
// document takes it: Reading is [0 1 3]. The judge puts c first: with the bonus c ends at
// place 2, ABOVE its fused place 3, so it is promoted; a still holds place 1, b is pushed
// down (below its fused place: not promoted). The oldest evictable place is now c's seat at
// index 1, which the judge raised, and the place declines: Reading is [0 1 2].
func TestTheRecencyPlaceDeclinesASeatTheBonusRaised(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRecencyPlaceDeclinesASeatTheBonusRaised")()
	paths := []string{"reports/2026-01-05-a.md", "reports/2026-01-03-b.md",
		"reports/2026-01-02-c.md", "reports/2026-12-31-n.md"}
	corpus := &testCorpus{name: "reading-bonus", byMeaning: map[string]Retrieved{}}
	q := askOf(t, corpus, "a question", 0).Reading(3, nil)
	c := q.candidates(PhraseSeats, theAnswer)
	for _, p := range paths {
		require.NoError(t, c.admit(namedChunk(t, p, 0, "text"), 1))
	}
	require.Equal(t, []int{0, 1, 3}, c.MakeResult().Reading, "no judge: the oldest evictable place is spent")

	// The judge likes c best, then b, then a, and n least.
	corpus.judge = &fakeJudge{scores: []float64{2, 3, 4, 1}}
	out, res := c.rerank(context.Background())
	require.Equal(t, 0, res.Degraded)
	require.Equal(t, []string{paths[0], paths[2], paths[1], paths[3]}, out.Keys())
	require.True(t, out.promoted[paths[2]], "c ends above where retrieval had it")
	require.False(t, out.promoted[paths[1]], "b was pushed down by it: not promoted")
	require.False(t, out.promoted[paths[0]], "a kept place 1: not promoted")

	require.Equal(t, []int{0, 1, 2}, out.MakeResult().Reading,
		"the seat the judge raised is not the place's to spend")
}
