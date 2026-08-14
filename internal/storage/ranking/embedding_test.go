package ranking

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// mustCosine names both vectors and compares them, for tests that are about the
// arithmetic rather than about the naming.
func mustCosine(t *testing.T, ka string, a []float64, kb string, b []float64) float64 {
	t.Helper()
	ea, err := NewEmbedding(ka, a)
	require.NoError(t, err)
	eb, err := NewEmbedding(kb, b)
	require.NoError(t, err)
	sim, err := Cosine(ea, eb)
	require.NoError(t, err)
	return sim
}

// TestNewEmbeddingIsTheOnlyWayToNameAVector covers the constructor across every
// condition it exists to apply — the four that used to be re-applied on every admission,
// plus the key.
//
// The order is asserted as well as the outcomes: a vector failing more than one condition
// must always report the same reason, or a rejection is not reproducible from its own
// message.
func TestNewEmbeddingIsTheOnlyWayToNameAVector(t *testing.T) {
	e, err := NewEmbedding("notes/api.md", []float64{3, 4})
	require.NoError(t, err)
	require.Equal(t, "notes/api.md", e.Key())
	require.Equal(t, 2, e.Width())
	require.InDelta(t, 5.0, e.norm, 1e-12, "the norm is computed once, at construction")

	for _, tc := range []struct {
		name   string
		key    string
		vector []float64
		want   error
	}{
		{"no key", "", []float64{1, 0}, ErrUnnamedEmbedding},
		{"nil vector", "a.md", nil, ErrNilVector},
		{"empty vector", "a.md", []float64{}, ErrEmptyVector},
		{"a NaN", "a.md", []float64{1, math.NaN()}, ErrNotFiniteVector},
		{"an Inf", "a.md", []float64{math.Inf(1), 1}, ErrNotFiniteVector},
		{"all zeros", "a.md", []float64{0, 0, 0}, ErrZeroVector},
		{"unnamed beats everything", "", nil, ErrUnnamedEmbedding},
		{"nil beats non-finite", "a.md", nil, ErrNilVector},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NewEmbedding(tc.key, tc.vector)
			require.ErrorIs(t, err, tc.want)
			require.False(t, got.named(), "a refused embedding is the zero value, which names nothing")
		})
	}
}

// TestTheVectorIsSharedNotCopied is the promise every re-emission depends on, asserted at
// the constructor rather than inferred from the sets that hold it.
func TestTheVectorIsSharedNotCopied(t *testing.T) {
	v := []float64{1, 2, 3}
	e, err := NewEmbedding("a.md", v)
	require.NoError(t, err)
	require.Same(t, &v[0], &e.vector[0], "NewEmbedding takes the vector; it does not copy it")
}

// TestCosineHasExactlyOneWayToFail is what the extracted layer bought.
//
// Every condition that is a property of ONE vector is settled at construction, so the
// only comparison that can fail is one between different widths — and it fails with an
// ERROR, never with a number. That is the whole of the old fault: storage.cosineSimilarity
// returned 0 for a pair it could not compare, and 0 is a real cosine.
func TestCosineHasExactlyOneWayToFail(t *testing.T) {
	a, err := NewEmbedding("a.md", []float64{1, 0})
	require.NoError(t, err)
	b, err := NewEmbedding("b.md", []float64{1, 0, 0})
	require.NoError(t, err)

	_, cerr := Cosine(a, b)
	require.ErrorIs(t, cerr, ErrDimensionMismatch)
	require.Contains(t, cerr.Error(), "a.md")
	require.Contains(t, cerr.Error(), "b.md", "the error names BOTH sides, which a raw slice could not")

	_, cerr = Cosine(a, Embedding{})
	require.ErrorIs(t, cerr, ErrUnnamedEmbedding)

	// A genuine zero cosine is still an answer, and is distinguishable from the failure
	// above only because the failure is not a number.
	orth, err := NewEmbedding("c.md", []float64{0, 1})
	require.NoError(t, err)
	sim, cerr := Cosine(a, orth)
	require.NoError(t, cerr)
	require.InDelta(t, 0.0, sim, 1e-12)
}

// TestCosineAgreesWithTheThreePassForm pins that precomputing the norms changed the
// arithmetic's cost and not its result.
func TestCosineAgreesWithTheThreePassForm(t *testing.T) {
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

// qv names a query vector for a test, and nv names a candidate's. Both panic rather than
// return an error: a fixture that cannot build its own inputs is a broken fixture, and
// every test that means to exercise a REFUSAL calls NewEmbedding directly.
func qv(v []float64) Embedding { return mustEmbed("query", v) }

func nv(key string, v []float64) Embedding { return mustEmbed(key, v) }

func mustEmbed(key string, v []float64) Embedding {
	e, err := NewEmbedding(key, v)
	if err != nil {
		panic(err)
	}
	return e
}
