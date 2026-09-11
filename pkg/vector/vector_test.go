package vector

import (
	"math"
	"math/rand"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestNewSettlesTheNormAtCreation is the type's central promise: the norm is computed
// once, when the vector is produced, and is the norm of exactly these values.
func TestNewSettlesTheNormAtCreation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewSettlesTheNormAtCreation")()
	e, err := New([]float64{3, 4})
	require.NoError(t, err)
	require.Equal(t, 2, e.Width())
	require.InDelta(t, 5.0, e.Norm(), 1e-12)
}

// TestNewRefusesEveryVectorWithNoCosine covers the conditions in their fixed order,
// so a vector failing more than one always reports the same reason.
func TestNewRefusesEveryVectorWithNoCosine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewRefusesEveryVectorWithNoCosine")()
	for _, tc := range []struct {
		name   string
		values []float64
		want   error
	}{
		{"nil", nil, ErrNilVector},
		{"empty", []float64{}, ErrEmptyVector},
		{"a NaN", []float64{1, math.NaN()}, ErrNotFiniteVector},
		{"an Inf", []float64{math.Inf(1), 1}, ErrNotFiniteVector},
		{"overflowing squares", []float64{math.MaxFloat64, math.MaxFloat64}, ErrNotFiniteVector},
		{"all zeros", []float64{0, 0, 0}, ErrZeroVector},
		{"nil beats non-finite", nil, ErrNilVector},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, err := New(tc.values)
			require.ErrorIs(t, err, tc.want)
			require.Nil(t, e, "a refusal produces no vector at all")
		})
	}
}

// TestTheVectorIsSharedNotCopied is the promise every holder depends on, asserted at
// both producers.
func TestTheVectorIsSharedNotCopied(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheVectorIsSharedNotCopied")()
	v := []float64{1, 2, 3}
	e, err := New(v)
	require.NoError(t, err)
	require.Same(t, &v[0], &e.Values()[0], "New takes the vector; it does not copy it")

	d, err := Decoded(v, e.Norm())
	require.NoError(t, err)
	require.Same(t, &v[0], &d.Values()[0], "Decoded takes the vector; it does not copy it")
}

// TestDecodedReadsTheNormAndDoesNotRecomputeIt: the decoder's constructor carries the
// stored norm through untouched — that is the point of storing it — while still
// refusing a norm that cannot describe any vector.
func TestDecodedReadsTheNormAndDoesNotRecomputeIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDecodedReadsTheNormAndDoesNotRecomputeIt")()
	// A deliberately "wrong" norm round-trips bit-for-bit: Decoded trusts the record,
	// because the only writer of a record is the encoder and the encoder's input had
	// its norm settled by a producer. The trust boundary is the disk, stated plainly.
	e, err := Decoded([]float64{1, 0}, 42.5)
	require.NoError(t, err)
	require.Equal(t, 42.5, e.Norm())

	for _, tc := range []struct {
		name string
		vals []float64
		norm float64
		want error
	}{
		{"nil values", nil, 1, ErrNilVector},
		{"empty values", []float64{}, 1, ErrEmptyVector},
		{"NaN norm", []float64{1, 0}, math.NaN(), ErrNotFiniteVector},
		{"Inf norm", []float64{1, 0}, math.Inf(1), ErrNotFiniteVector},
		{"zero norm", []float64{1, 0}, 0, ErrZeroVector},
		{"negative norm", []float64{1, 0}, -1, ErrZeroVector},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, derr := Decoded(tc.vals, tc.norm)
			require.ErrorIs(t, derr, tc.want)
			require.Nil(t, d)
		})
	}
}

// TestCosineJudgesInsideSoNoCallerChecks pins that Cosine judges its inputs itself,
// so callers need no checks of their own: a missing vector on either side and a
// mismatched width are errors decided HERE, and a genuine zero is still a number.
func TestCosineJudgesInsideSoNoCallerChecks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCosineJudgesInsideSoNoCallerChecks")()
	a, err := New([]float64{1, 0})
	require.NoError(t, err)
	b, err := New([]float64{1, 0, 0})
	require.NoError(t, err)

	_, cerr := Cosine(nil, a)
	require.ErrorIs(t, cerr, ErrNilVector, "a nil left side is judged, not dereferenced")
	_, cerr = Cosine(a, nil)
	require.ErrorIs(t, cerr, ErrNilVector, "a nil right side is judged, not dereferenced")
	_, cerr = Cosine(nil, nil)
	require.ErrorIs(t, cerr, ErrNilVector)

	_, cerr = Cosine(a, b)
	require.ErrorIs(t, cerr, ErrDimensionMismatch)

	orth, err := New([]float64{0, 1})
	require.NoError(t, err)
	sim, cerr := Cosine(a, orth)
	require.NoError(t, cerr)
	require.InDelta(t, 0.0, sim, 1e-12,
		"orthogonal vectors measure 0.0 — a real answer, distinguishable from the refusals only because those are not numbers")
}

// TestCosineIsBitIdenticalToTheSettledNormForm pins bit-equality where the
// arithmetic's grouping changed: the norm is now settled at creation (one Σv² + √ per
// vector, in ascending index order) and the comparison is dot/(|a|·|b|). The
// reference computes the same quantities in the same order from raw slices. Zero
// tolerance: the floats are compared as bits.
func TestCosineIsBitIdenticalToTheSettledNormForm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCosineIsBitIdenticalToTheSettledNormForm")()
	reference := func(a, b []float64) float64 {
		var dot, sqA, sqB float64
		for i := range a {
			dot += a[i] * b[i]
		}
		for _, v := range a {
			sqA += v * v
		}
		for _, v := range b {
			sqB += v * v
		}
		return dot / (math.Sqrt(sqA) * math.Sqrt(sqB))
	}

	for _, width := range []int{1, 2, 3, 7, 64, 384, 768, 1536} {
		rng := rand.New(rand.NewSource(int64(width)))
		for trial := 0; trial < 40; trial++ {
			a := make([]float64, width)
			b := make([]float64, width)
			scale := math.Pow(10, float64(trial%5)-2)
			for i := range a {
				a[i] = rng.NormFloat64() * scale
				b[i] = rng.NormFloat64() * scale
			}
			ea, err := New(a)
			require.NoError(t, err)
			eb, err := New(b)
			require.NoError(t, err)

			got, cerr := Cosine(ea, eb)
			require.NoError(t, cerr)
			want := reference(a, b)
			require.Equal(t, math.Float64bits(want), math.Float64bits(got),
				"width %d trial %d: %v vs %v", width, trial, want, got)

			// And through the decoder: a stored norm is the same float the producer
			// settled, so the cosine through Decoded is the same bits again.
			da, derr := Decoded(a, ea.Norm())
			require.NoError(t, derr)
			db, derr := Decoded(b, eb.Norm())
			require.NoError(t, derr)
			viaStore, cerr := Cosine(da, db)
			require.NoError(t, cerr)
			require.Equal(t, math.Float64bits(got), math.Float64bits(viaStore))
		}
	}
}

// TestTheDecodedHeaderDoesNotEscape pins what makes batching possible in the index:
// a caller that takes Decoded's header and copies it into storage it already owns
// pays NO allocation for the header itself.
//
// That holds only while Decoded's body stays small enough to inline — which is why
// its refusals live in a separate function. A statement added to Decoded can push it
// past the inliner's budget and put one 32-byte allocation back on every record read,
// 1,500 per search on the 500-file fixture, with nothing in the diff that looks like
// an allocation. This test is what fails when that happens.
//
// It asserts about the CONSTRUCTOR, not about the index: the values slice is made
// once, outside the measured function, because sharing it is the point.
func TestTheDecodedHeaderDoesNotEscape(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDecodedHeaderDoesNotEscape")()
	values := []float64{3, 4}
	var dst EvaluationVector

	got := testing.AllocsPerRun(100, func() {
		e, err := Decoded(values, 5)
		if err != nil {
			panic(err)
		}
		dst = *e
	})

	require.Zero(t, got,
		"Decoded's header escaped to the heap; every batched record pays an allocation again")
	require.Equal(t, 5.0, dst.Norm(), "the copied header carries the stored norm")
	require.Same(t, &values[0], &dst.Values()[0], "the copy shares the values; it does not duplicate them")
}
