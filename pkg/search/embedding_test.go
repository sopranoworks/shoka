package search

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// mustCosine compares what two chunks embedded to, for tests that are about the
// arithmetic rather than about the wrapping.
func mustCosine(t *testing.T, ka string, a []float64, kb string, b []float64) float64 {
	t.Helper()
	sim, err := document.Cosine(nv(ka, a), nv(kb, b))
	require.NoError(t, err)
	return sim
}

// qv is a query — the fixture's question, embedded to the given vector — and nv a
// measured chunk: resolved part 0 of the named file, carrying the vector. Both panic
// rather than return an error: a fixture that cannot build its own inputs is a broken
// fixture, and every test that means to exercise a REFUSAL calls the constructors
// directly.
func qv(v []float64) document.Query {
	q, err := document.NewQuery("the question", mustVec(v))
	if err != nil {
		panic(err)
	}
	return q
}

func nv(key string, v []float64) document.Chunk { return chunkWithVec(key, 0, v) }

// TestCosineJudgesSoNoCallerChecks is the wrapper-level half of §3: a missing vector
// on either side is an error from Cosine itself — decided inside, so no call site
// checks nil — and a mismatched width is the other error. A genuine zero is still a
// number, distinguishable from both only because they are not numbers.
func TestCosineJudgesSoNoCallerChecks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCosineJudgesSoNoCallerChecks")()
	a := nv("a.md", []float64{1, 0})

	_, cerr := document.Cosine(a, chunkOf("b.md", 0))
	require.ErrorIs(t, cerr, ErrNilVector, "a chunk carrying no vector is judged, not dereferenced")
	_, cerr = document.Cosine(chunkOf("b.md", 0), a)
	require.ErrorIs(t, cerr, ErrNilVector, "on either side")
	_, cerr = document.Cosine(document.Chunk{}, a)
	require.ErrorIs(t, cerr, ErrNilVector, "the zero chunk carries no vector and is the same refusal")

	_, cerr = document.Cosine(a, nv("b.md", []float64{1, 0, 0}))
	require.ErrorIs(t, cerr, ErrDimensionMismatch)

	sim, cerr := document.Cosine(a, nv("c.md", []float64{0, 1}))
	require.NoError(t, cerr)
	require.InDelta(t, 0.0, sim, 1e-12)
}

// TestCosineAgreesWithTheThreePassForm pins that settling the norms at creation
// changed the arithmetic's cost and not its result.
func TestCosineAgreesWithTheThreePassForm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCosineAgreesWithTheThreePassForm")()
	threePass := func(a, b []float64) float64 {
		var dot, na, nb float64
		for i := range a {
			dot += a[i] * b[i]
			na += a[i] * a[i]
			nb += b[i] * b[i]
		}
		return dot / (math.Sqrt(na) * math.Sqrt(nb))
	}
	for _, tc := range [][2][]float64{
		{{1, 0, 0}, {1, 0, 0}},
		{{1, 2, 3}, {4, 5, 6}},
		{{-1, 2, -3}, {3, -2, 1}},
		{{0.001, 0.002}, {1000, 2000}},
	} {
		require.InDelta(t, threePass(tc[0], tc[1]),
			mustCosine(t, "a", tc[0], "b", tc[1]), 1e-12)
	}
}

// TestAVectorWithNoCosineCannotBeMade is the constructor gate as this package's
// callers see it: the four conditions that used to be re-applied on every admission
// are applied where a vector comes into existence, so no chunk can ever carry a
// vector that fails them.
func TestAVectorWithNoCosineCannotBeMade(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAVectorWithNoCosineCannotBeMade")()
	for _, tc := range []struct {
		name   string
		values []float64
		want   error
	}{
		{"nil vector", nil, ErrNilVector},
		{"empty vector", []float64{}, ErrEmptyVector},
		{"a NaN", []float64{1, math.NaN()}, ErrNotFiniteVector},
		{"an Inf", []float64{math.Inf(1), 1}, ErrNotFiniteVector},
		{"all zeros", []float64{0, 0, 0}, ErrZeroVector},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ev, err := vector.New(tc.values)
			require.ErrorIs(t, err, tc.want,
				"the sentinel is the same object this package aliases, so errors.Is works through either name")
			require.Nil(t, ev, "a refusal produces no vector at all")
		})
	}
}
