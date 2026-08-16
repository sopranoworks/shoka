package ranking

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// unit normalises so a test can write the cosine it means rather than a vector it
// has to trust. Every vector below is unit length, so a component IS the cosine
// against the corresponding axis.
func unit(xs ...float64) []float64 {
	var n float64
	for _, x := range xs {
		n += x * x
	}
	n = math.Sqrt(n)
	out := make([]float64, len(xs))
	for i, x := range xs {
		out[i] = x / n
	}
	return out
}

// cand builds a candidate directly rather than through CalcRelevanceBetween. That is
// a liberty only a test inside this package has, and it is the right one here: these
// tests choose a relevance and a vector INDEPENDENTLY — a high score on a
// near-duplicate vector is the exact shape MMR's lambda trades against — and a
// relevance computed from the vector could not express it. Production code cannot do
// this: Candidate's fields are unexported, and R2 names the functions inside the
// package that may construct one.
func cand(key string, rel float64, v []float64) Candidate {
	return Candidate{chunk: chunkWithVec(key, 0, v), relevance: rel}
}

// candNoVector is a candidate carrying NO vector — the one state a candidate can be in
// that IsValidForVectorSearch refuses, and now the only one. It is what BM25 produces and
// what the conversion refuses, expressed directly.
//
// It exists because cand cannot express a bad vector: one that fails a condition
// yields no EvaluationVector at all, so there is no "candidate holding a bad vector"
// to build. That collapse is the point of the layer.
func candNoVector(key string, rel float64) Candidate {
	return Candidate{chunk: chunkOf(key, 0), relevance: rel}
}

// mustVec settles a test vector's norm, panicking on a fixture that cannot build its
// own inputs; a test that means to exercise a REFUSAL calls vector.New directly.
func mustVec(v []float64) *vector.EvaluationVector {
	e, err := vector.New(v)
	if err != nil {
		panic(err)
	}
	return e
}

// chunkOf is a RESOLVED chunk — part `ordinal`, at its start — carrying NO vector,
// with the errors turned into a panic, for tests that supply literal paths and
// literal ordinals. A genuine rejection here would be a bug in the fixture, and a
// panic is the right report for one.
func chunkOf(path string, ordinal int) document.Chunk {
	part, err := document.NewPart(ordinal, 0)
	if err != nil {
		panic(err)
	}
	ch, err := document.NewChunk(document.FileRef{Path: path}, part, 0)
	if err != nil {
		panic(err)
	}
	return ch
}

// chunkWithVec is chunkOf carrying what its part embedded to — the state a stored
// chunk and a converted lexical candidate are in, built by the constructor that state
// belongs to now that a vector-carrying chunk is a stored chunk by construction. The
// zero Span is "no span is known", and the value is field-for-field what the old
// four-argument NewChunk produced.
func chunkWithVec(path string, ordinal int, v []float64) document.Chunk {
	ch, err := document.NewStoredChunk(document.FileRef{Path: path}, ordinal, document.Span{}, mustVec(v))
	if err != nil {
		panic(err)
	}
	return ch
}

// provisionalOf is the other state: a BYTE position in a document with no partition
// and no vector, which is what the lexical half produces and what the conversion
// resolves.
func provisionalOf(path string, at int) document.Chunk {
	ch, err := document.NewChunk(document.FileRef{Path: path}, document.Part{}, at)
	if err != nil {
		panic(err)
	}
	return ch
}

func mustAdd(t *testing.T, c *VectorSearchCandidates, key string, rel float64, v []float64) {
	t.Helper()
	require.NoError(t, c.Add(cand(key, rel, v)))
}

// TestMMR_FirstPickIsTheTopRankedAtEveryLambda. The first pick has an empty
// selected set, so its penalty term has nothing to measure. That is not a special
// case bolted on for lambda = 0 — it falls out of the definition — and it is what
// makes the top of a half's ranking survive every lambda.
func TestMMR_FirstPickIsTheTopRankedAtEveryLambda(t *testing.T) {
	var c VectorSearchCandidates
	// "top.md" leads and is a near-duplicate of the next two, so at a low lambda
	// everything about it except its rank argues against picking it.
	mustAdd(t, &c, "top.md", 1.0, unit(1, 0, 0))
	mustAdd(t, &c, "dup1.md", 0.9, unit(1, 0.01, 0))
	mustAdd(t, &c, "dup2.md", 0.8, unit(1, 0, 0.01))
	mustAdd(t, &c, "other.md", 0.2, unit(0, 0, 1))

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
	var c VectorSearchCandidates
	mustAdd(t, &c, "a.md", 1.0, unit(1, 0, 0))
	mustAdd(t, &c, "b.md", 0.9, unit(0, 1, 0))
	mustAdd(t, &c, "clone.md", 0.5, unit(1, 0, 0))
	mustAdd(t, &c, "spread.md", 0.5, unit(0.6, 0.6, math.Sqrt(0.28)))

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
	var c VectorSearchCandidates
	mustAdd(t, &c, "a.md", 1.00, unit(1, 0, 0, 0))
	mustAdd(t, &c, "w.md", 0.80, unit(0, 1, 0, 0))
	mustAdd(t, &c, "p.md", 0.60, unit(0, 0.9, math.Sqrt(0.19), 0)) // 0.9 from w.md, 0 from a.md
	mustAdd(t, &c, "q.md", 0.55, unit(0.2, 0, 0, math.Sqrt(0.96))) // 0.2 from a.md, 0 from w.md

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
	var c VectorSearchCandidates
	mustAdd(t, &c, "a.md", 1.0, unit(1, 0, 0))
	mustAdd(t, &c, "b.md", 0.9, unit(0, 1, 0))
	mustAdd(t, &c, "c.md", 0.8, unit(0, 0, 1))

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
	var c VectorSearchCandidates
	mustAdd(t, &c, "a.md", 1.0, unit(1, 0))
	mustAdd(t, &c, "b.md", 0.5, unit(0, 1))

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
	var c VectorSearchCandidates
	mustAdd(t, &c, "first.md", 0.90, unit(1, 0, 0))
	mustAdd(t, &c, "second.md", 0.89, unit(1, 0.01, 0))
	mustAdd(t, &c, "third.md", 0.88, unit(1, 0, 0.01))
	mustAdd(t, &c, "fourth.md", 0.80, unit(0, 0, 1))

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
	var c VectorSearchCandidates
	mustAdd(t, &c, "a.md", 1.0, unit(1, 0))
	mustAdd(t, &c, "b.md", 0.5, unit(0, 1))

	once, err := c.MMR(0.5, 0)
	require.NoError(t, err)
	twice, err := once.MMR(0.5, 0)
	require.NoError(t, err)
	require.Equal(t, once.Keys(), twice.Keys())
	require.Equal(t, 2, twice.Dims())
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
	var c VectorSearchCandidates
	for i := 0; i < candidates; i++ {
		v := make([]float64, dims)
		for d := range v {
			v[d] = math.Sin(float64(i*dims+d)) + 1.5
		}
		if err := c.Add(cand(string(rune('a'+i%26))+string(rune('a'+i/26)), float64(candidates-i), v)); err != nil {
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
