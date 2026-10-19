package search

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The three stages' arithmetic, checked against each definition — not that a stage
// did something (the wiring pins hold that), but that what it did is what the
// definition computes. Each check recomputes the stage's output independently, from
// the definition written out in this file, over the same inputs the stage was given;
// the number a definition fixes (RRF's damping constant, the promotion width) is
// written here as a literal on purpose, so a change to the stage's own constant is a
// disagreement these tests report rather than follow.
//
// The corpus-scale lands that pose each stage's question sit in
// internal/librariansrc/libbench (stages_lands_test.go); these are the small
// hand-checkable cases, offline, over candidates whose numbers the fixture states.

// mmrObjective is the definition, restated independently of mmr.go:
//
//	MMR(Dᵢ) = λ · Sim(Dᵢ, Q) − (1 − λ) · max Sim(Dᵢ, Dⱼ)   for Dⱼ ∈ selected
//
// with an unmeasurable pair contributing nothing to the max, and a candidate no
// pair could be measured for penalized by zero.
func mmrObjective(lambda float64, cd Candidate, selected []Candidate) float64 {
	pen, measured := 0.0, false
	for _, s := range selected {
		sim, err := document.Cosine(cd.Chunk(), s.Chunk())
		if err != nil {
			continue
		}
		if !measured || sim > pen {
			pen, measured = sim, true
		}
	}
	return lambda*cd.Evaluation() - (1-lambda)*pen
}

// TestMMR_SelectsTheObjectivesArgmaxAtEveryStep drives the shipped selection —
// C.MMR at the shipped mmrLambda — over a candidate set whose mutual similarities
// sit where the tradeoff is live, and recomputes the greedy argmax step by step
// from the definition above. The selection must be the argmax sequence, at every
// step: including a step where the argmax is NOT the most relevant remaining
// candidate (a near-duplicate declined for what it resembles) and a step where it
// is (nothing redundant left near the top, so relevance decides).
func TestMMR_SelectsTheObjectivesArgmaxAtEveryStep(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMR_SelectsTheObjectivesArgmaxAtEveryStep")()
	q := anyQ(t)
	c := seatedSet(q)

	// Six candidates, seated best-first (the receiver's order is the retrieval's
	// ranking). Cluster X is a redundancy band around a — cosines near 0.9, where
	// lambda actually decides: high enough that a 0.7/0.3 split can decline, low
	// enough that it does not decline everything. c and e are diverse and less
	// relevant; the spread lets each overtake a nearer duplicate.
	mustSeat(t, &c, "a.md", 0.90, unit(1, 0, 0, 0, 0))       // cluster X, the top
	mustSeat(t, &c, "b.md", 0.88, unit(0.92, 0.39, 0, 0, 0)) // X: cos(a,b) ≈ 0.92
	mustSeat(t, &c, "c.md", 0.86, unit(0.30, 0, 0, 0.95, 0)) // diverse
	mustSeat(t, &c, "d.md", 0.84, unit(0.90, 0, 0.44, 0, 0)) // X: cos(a,d) ≈ 0.90
	mustSeat(t, &c, "e.md", 0.55, unit(0.20, 0, 0, 0, 0.98)) // diverse
	mustSeat(t, &c, "f.md", 0.40, unit(0.95, 0.18, 0.18, 0.15, 0))

	const n = 4
	got, err := c.MMR(mmrLambda, n)
	require.NoError(t, err)

	// The independent walk: greedy, each round scoring every unselected candidate
	// against the selected-so-far, taking the argmax with strict > so a tie keeps
	// the earlier candidate in the receiver's order — the definition, restated.
	// The first pick's penalty term has nothing to measure, so the objective is
	// λ·eval for every candidate and the argmax is the top of the ranking.
	remaining := append([]Candidate{}, c.head(c.Len())...)
	var selected []Candidate
	var steps []string
	argmaxNotTopEval, argmaxIsTopEval := -1, -1
	for len(selected) < n {
		best, bestScore := -1, 0.0
		topEval := -1
		var line string
		for i, cd := range remaining {
			score := mmrObjective(mmrLambda, cd, selected)
			line += fmt.Sprintf("  %s: %.4f", cd.Key(), score)
			if best < 0 || score > bestScore {
				best, bestScore = i, score
			}
			if topEval < 0 || cd.Evaluation() > remaining[topEval].Evaluation() {
				topEval = i
			}
		}
		steps = append(steps, fmt.Sprintf("step %d argmax=%s (top-eval remaining %s):%s",
			len(selected)+1, remaining[best].Key(), remaining[topEval].Key(), line))
		if len(selected) > 0 { // step 1's argmax is trivially the top of the ranking
			if best != topEval && argmaxNotTopEval < 0 {
				argmaxNotTopEval = len(selected) + 1
			}
			if best == topEval && argmaxIsTopEval < 0 {
				argmaxIsTopEval = len(selected) + 1
			}
		}
		selected = append(selected, remaining[best])
		remaining = append(remaining[:best], remaining[best+1:]...)
	}
	for _, s := range steps {
		t.Log(s)
	}

	want := make([]string, 0, n)
	for _, cd := range selected {
		want = append(want, cd.Key())
	}
	require.Equal(t, want, got.Keys(),
		"the selection is the objective's argmax at every step — recomputed from the definition over the same candidates")

	// The two step shapes the check exists for, both present in this fixture:
	require.Positive(t, argmaxNotTopEval,
		"a step where the argmax is NOT the most relevant remaining candidate — a near-duplicate declined")
	require.Positive(t, argmaxIsTopEval,
		"and a step where it IS — relevance deciding where nothing redundant is near the top")
	// And a candidate is declined for redundancy, not dropped from the walk: b.md
	// loses step 2 to the diverse c.md and wins step 3 on the re-score — a loser is
	// re-scored each round — while d.md, fourth by relevance at cosine ~0.90 to the
	// selected a.md, never wins a seat and the fifth-by-relevance diverse e.md does.
	require.Equal(t, "c.md", got.Keys()[1],
		"step 2's argmax is the diverse c.md, not the more relevant near-duplicate b.md")
	require.NotContains(t, got.Keys(), "d.md",
		"d.md is fourth by relevance and resembles the selected a.md at ~0.90; at the shipped lambda it is passed over")
	require.Contains(t, got.Keys(), "e.md",
		"e.md is fifth by relevance and resembles nothing selected; it takes the seat d.md's relevance could not hold")
}

// captureJudge records what it is shown and refuses, so the fused order comes back
// unchanged (a degrade keeps the caller's order) and the capture is a window onto
// the real derivation's fused, located head.
//
// It used to implement the old string seam and be handed a []string; it is handed the
// candidates now, and the words it records are read off them — which is what the seam
// carried before and what the four ranking services still send.
type captureJudge struct {
	gotQuery string
	gotPass  []string
	gotCands []Candidate
	calls    int
}

func (j *captureJudge) Rank(_ context.Context, phrase string, cs []Candidate) ([]Score, error) {
	j.calls++
	j.gotQuery, j.gotCands = phrase, cs
	j.gotPass = nil
	for _, it := range cs {
		j.gotPass = append(j.gotPass, it.Chunk().Text())
	}
	return nil, errors.New("capture only")
}

// TestRRF_EveryFusedScoreIsTheReciprocalRankSumOfTheHalves drives the real ToCvec —
// the way the door obtains the halves — and checks the fusion against the sum:
//
//	score(d) = Σ over the halves that rank d of  1 / (60 + rank(d) + 1)
//
// with 60 written HERE as the definition's damping constant, so a change to the
// stage's own constant turns this red rather than being followed. The two halves
// are recomputed by calling the same methods ToCvec calls, on the same question, in
// the same order; every fused evaluation must equal its sum exactly (the same
// additions in the same order), the fused ORDER must be that sum's order (score
// descending, then key ascending), and a document held by one half only scores its
// single term.
func TestRRF_EveryFusedScoreIsTheReciprocalRankSumOfTheHalves(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRRF_EveryFusedScoreIsTheReciprocalRankSumOfTheHalves")()
	const dims = 8
	qvec := unit(axis(dims, 0)...)

	// The meaning half's material: chunks with vectors, yielded best-first by
	// cosine against the question, mutually near-orthogonal past their shared
	// first component so the selection stage is not this test's subject.
	m1 := chunkWithVec("m1.md", 0, unit(0.90, 0.44, 0, 0, 0, 0, 0, 0))
	m2 := chunkWithVec("m2.md", 0, unit(0.80, 0, 0.60, 0, 0, 0, 0, 0))
	m3 := chunkWithVec("m3.md", 0, unit(0.70, 0, 0, 0.71, 0, 0, 0, 0))
	m4 := chunkWithVec("m4.md", 0, unit(0.60, 0, 0, 0, 0.80, 0, 0, 0))

	// The term half disagrees: t1 leads it and no meaning retrieval returned t1 at
	// all — the one-half document — and m3/m2 rank in the opposite order.
	corpus := &testCorpus{
		name:     "rrf-arith",
		vec:      mustVec(qvec),
		meanings: []document.Chunk{m1, m2, m3, m4},
		terms: []Retrieved{
			atNoVector("t1.md", 9.0),
			atNoVector("m3.md", 8.0),
			atNoVector("m2.md", 7.0),
			atNoVector("m4.md", 6.0),
		},
		bestPart: map[string]Retrieved{
			"t1.md": at("t1.md", 0.10, unit(0.10, 0, 0, 0, 0, 0.99, 0, 0)),
			"m3.md": at("m3.md", 0.70, unit(0.70, 0, 0, 0.71, 0, 0, 0, 0)),
			"m2.md": at("m2.md", 0.80, unit(0.80, 0, 0.60, 0, 0, 0, 0, 0)),
			"m4.md": at("m4.md", 0.60, unit(0.60, 0, 0, 0, 0.80, 0, 0, 0)),
		},
	}
	judge := &captureJudge{}
	corpus.judge = judge

	const limit = 3
	q := askOf(t, corpus, "the question", limit)
	ranked, outcome, err := q.ToCvec(context.Background())
	require.NoError(t, err)
	require.Equal(t, 1, judge.calls, "the judge is the capture point: what it saw is the fused, located head")
	require.Equal(t, 1, outcome.Degraded, "the capture judge refuses, so the fused order is what comes back")

	// The halves, recomputed the way ToCvec builds them: the same methods, the same
	// question, the same order. n is additions(limit) and each half is opened at 2n.
	n := additions(limit)
	qv := q.embedded(corpus.vec)
	cvec := qv.candidates(2*n, aPool)
	for _, ch := range corpus.meanings {
		sim, cerr := document.Cosine(qv, ch)
		require.NoError(t, cerr)
		require.NoError(t, cvec.admit(ch, sim))
	}
	clex, err := qv.toClex(2*n, aPool)
	require.NoError(t, err)
	clex, err = clex.measured()
	require.NoError(t, err)
	vecHalf, err := cvec.diversified(mmrLambda, n)
	require.NoError(t, err)
	lexHalf, err := clex.diversified(mmrLambda, n)
	require.NoError(t, err)
	t.Logf("meaning half: %v", vecHalf.Keys())
	t.Logf("term half   : %v", lexHalf.Keys())

	// The sum, from the definition — the same accumulation order as the fusion's
	// (receiver's half first), so equality below is exact and not approximate.
	sums := map[string]float64{}
	for i, k := range vecHalf.Keys() {
		sums[k] += 1.0 / float64(60+i+1)
	}
	for i, k := range lexHalf.Keys() {
		sums[k] += 1.0 / float64(60+i+1)
	}

	// The fused order is the sum's order: score descending, then key ascending.
	want := append(vecHalf.Keys(), lexHalf.Keys()...)
	seen := map[string]bool{}
	uniq := want[:0]
	for _, k := range want {
		if !seen[k] {
			seen[k], uniq = true, append(uniq, k)
		}
	}
	for i := 1; i < len(uniq); i++ {
		for j := i; j > 0; j-- {
			a, b := uniq[j-1], uniq[j]
			if sums[b] > sums[a] || (sums[b] == sums[a] && b < a) {
				uniq[j-1], uniq[j] = b, a
			} else {
				break
			}
		}
	}
	require.Equal(t, uniq, ranked.Keys(),
		"the fused ORDER is the reciprocal-rank sum's order over the two halves as the door built them")

	// Every fused score IS its sum — not near it. The one-half document's score is
	// its single term, by the same expression with nothing on one side.
	for _, k := range ranked.Keys() {
		require.Equal(t, sums[k], ranked.evaluation(k),
			"fused score of %q equals its reciprocal-rank sum", k)
	}
	rankT1 := -1
	for i, k := range lexHalf.Keys() {
		if k == "t1.md" {
			rankT1 = i
		}
	}
	require.GreaterOrEqual(t, rankT1, 0, "the fixture's one-half document is in the term half")
	require.False(t, vecHalf.holds("t1.md"), "and in no other")
	require.Equal(t, 1.0/float64(60+rankT1+1), ranked.evaluation("t1.md"),
		"a document held by one half scores exactly its single term")

	// And the capture saw the fused head — the n the answer can hold, in the fused
	// order — which ties the recomputation to what the derivation actually did.
	require.Len(t, judge.gotPass, n)
}

// TestRerank_TheOrderOutIsTheScoresOrderOverThePoolItWasGiven checks the stage's
// whole rule, stated here as the code defines it and asserted at every position:
//
//   - the judge is shown the pool — the first additions(limit) candidates of the
//     receiver — and nothing past it; a candidate beyond the pool is NEVER scored;
//   - the pool is reordered by retrieval's order plus a bonus of one mean step (s) for each
//     place the judge raised a candidate, ties to the lower fused place; a candidate the
//     judge placed lower gains and loses nothing;
//   - every candidate past the pool keeps the receiver's order, after the pool.
//
// The rule is recomputed here in exact rationals, by a different route from the stage's.
func TestRerank_TheOrderOutIsTheScoresOrderOverThePoolItWasGiven(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_TheOrderOutIsTheScoresOrderOverThePoolItWasGiven")()
	const limit = 7
	keys := []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md", "g.md", "h.md", "i.md"}
	c := rerankFixtureAt(t, limit, keys...)

	// Seven scores for the seven the answer can hold; h.md and i.md are beyond the
	// pool. The scores put the pool's tail on top and tie two in the middle.
	j := &fakeJudge{scores: []float64{1, 4, 2, 6, 4, 7, 3}}
	out, res := judged(t, c, j).rerank(context.Background())
	require.Equal(t, 1, res.Calls)
	require.Equal(t, 0, res.Degraded)
	require.Len(t, j.gotPass, limit, "the pool is what the answer can hold; h.md and i.md were never scored")

	// The rule, recomputed independently with exact fractions: A(p)=1/(rrfK+p+1),
	// s=(A(0)-A(P-1))/(P-1), score=A(f)+s*max(0,f-r).
	want := bonusOracle(j.scores, keys[:limit])
	want = append(want, keys[limit:]...)
	require.Equal(t, want, out.Keys(), "every position, and h.md, i.md — never scored — after the pool in the receiver's order")

	// Spelled out once, so the shape this fixture pins is visible in the failure: the
	// judge's first, f.md, is raised five places but cannot pass a.md.
	require.Equal(t, []string{"a.md", "f.md", "b.md", "d.md", "c.md", "e.md", "g.md", "h.md", "i.md"}, out.Keys())
}

// bonusOracle is the stage's rule in exact fractions, for a pool whose judge scored every
// candidate: rank by score descending, stable; score each as A(f)+s*max(0,f-r); order by
// score descending, ties to the lower fused place.
func bonusOracle(values []float64, keys []string) []string {
	p := len(keys)
	a := func(x int) *big.Rat { return big.NewRat(1, int64(60+x+1)) } // 60 on purpose: the literal, not the stage's constant
	s := new(big.Rat).Quo(new(big.Rat).Sub(a(0), a(p-1)), big.NewRat(int64(p-1), 1))
	place := make([]int, p)
	for i := range place {
		r := 0
		for k := range values {
			if values[k] > values[i] || (values[k] == values[i] && k < i) {
				r++
			}
		}
		place[i] = r
	}
	score := make([]*big.Rat, p)
	for f := 0; f < p; f++ {
		score[f] = a(f)
		if d := f - place[f]; d > 0 {
			score[f].Add(score[f], new(big.Rat).Mul(s, big.NewRat(int64(d), 1)))
		}
	}
	idx := make([]int, p)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(x, y int) bool { return score[idx[x]].Cmp(score[idx[y]]) > 0 })
	out := make([]string, p)
	for i, f := range idx {
		out[i] = keys[f]
	}
	return out
}
