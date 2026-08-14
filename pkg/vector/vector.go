// Package vector holds the one type a similarity evaluation is performed with.
//
// # Why this package exists, and why it is a leaf
//
// The 2026-08-13 reading "where the pairing is spelled" found four types expressing
// "a vector and its norm": one that validated, one that was a record layout, one that
// carried a model name nothing read, and one that promised nothing. They were kept
// apart by a module boundary — pkg/ cannot import internal/ — which is not a
// capability. This package sits where both modules can reach it: the published pkg/
// module holds it, and the root module reaches it through the workspace. It imports
// only the standard library, so nothing above it is dragged anywhere it goes.
//
// # The name
//
// EvaluationVector, because it is what an evaluation is performed with — not
// "Embedding", which names the means that produced it rather than the thing itself.
// The same value serves a query, a stored chunk, and a question anchor; only its
// producer differs.
package vector

import (
	"errors"
	"fmt"
	"math"
)

// The refusals, one sentinel each so a caller distinguishes them with errors.Is.
// Every one describes a vector on which a cosine is undefined, which is the whole
// basis for refusing it here — at construction — rather than guarding at every
// comparison.
//
// The wording is the ranking package's, because these ARE that package's sentinels
// moved one layer down; internal/storage/ranking aliases them so its callers and
// tests hold.
var (
	// ErrNilVector is no vector at all: nothing was produced or looked up.
	ErrNilVector = errors.New("ranking: candidate has no vector")
	// ErrEmptyVector is a non-nil vector of length zero — a lookup that happened
	// and produced no components, which is a broken producer rather than a missing
	// value.
	ErrEmptyVector = errors.New("ranking: candidate's vector is empty")
	// ErrDimensionMismatch is a comparison between two widths. It is the one
	// condition that is a property of the PAIR, so it is Cosine's to raise.
	ErrDimensionMismatch = errors.New("ranking: candidate's vector has a different width")
	// ErrZeroVector is a vector whose every component is zero. It has no norm, so
	// a cosine against it is a division by zero.
	ErrZeroVector = errors.New("ranking: candidate's vector is zero")
	// ErrNotFiniteVector is a NaN or an Inf anywhere in the vector — or a norm that
	// overflowed, which is the truth about the comparison rather than the components.
	ErrNotFiniteVector = errors.New("ranking: candidate's vector holds a non-finite component")
)

// EvaluationVector is a vector and its norm: one thing, spelled once.
//
// # The norm is settled when the vector is created
//
// By whatever produced it — the embedder when it answers (New), the decoder when it
// reads a record (Decoded). Nothing recomputes it later: Cosine reads it, the store
// writes and reads it back, and there is no accessor through which it could drift
// from the vector it describes.
//
// # The zero value
//
// A nil *EvaluationVector is "no vector", and it is an ordinary state — a lexical
// hit, a file the indexer has not reached. Cosine judges it (an error, not a zero),
// so no caller checks. The non-pointer zero value is unusable by construction: both
// fields are unexported and every producer validates, so the only EvaluationVector
// with a norm is one a producer made.
type EvaluationVector struct {
	// values is the vector itself. It is SHARED, never copied: every holder reads
	// the same array. See Values on what a caller owes.
	values []float64
	// norm is |values|, settled at creation. It is > 0 and finite, because a vector
	// for which it would not be is refused.
	norm float64
}

// New creates an EvaluationVector from a freshly produced vector, computing and
// validating its norm in the same traversal. This is the embedder's constructor: the
// norm is settled when the backend answers, once per vector for its whole life.
//
// The conditions and their order are fixed — present, non-empty, finite, non-zero —
// so a vector failing more than one always reports the same reason.
//
// # Why the loop has no branch in it
//
// Squaring cannot produce a negative, so a NaN component makes the sum NaN and an
// infinite one makes it +Inf: one test of the sum answers what 2n tests of the
// components would, and the per-component scan (nonFiniteAt) runs only on the path
// that produces no vector anyway. Measured at +49% on the corpus scan when the
// branches were in the loop; they are not coming back.
//
// It takes the slice; it does not copy it.
func New(values []float64) (*EvaluationVector, error) {
	if err := present(values); err != nil {
		return nil, err
	}
	var sq float64
	for _, v := range values {
		sq += v * v
	}
	if math.IsNaN(sq) || math.IsInf(sq, 0) {
		if i, v, found := nonFiniteAt(values); found {
			return nil, fmt.Errorf("%w: component %d is %v", ErrNotFiniteVector, i, v)
		}
		return nil, fmt.Errorf("%w: the norm is too large to represent", ErrNotFiniteVector)
	}
	if sq == 0 {
		return nil, ErrZeroVector
	}
	return &EvaluationVector{values: values, norm: math.Sqrt(sq)}, nil
}

// Decoded re-materialises an EvaluationVector from a stored record: the values and
// the norm that was settled when they were first produced. This is the decoder's
// constructor, and it does NOT recompute the norm — that is the point of storing it.
//
// # What it checks, and what it trusts
//
// It checks what can be checked without a traversal: the vector is present and
// non-empty, and the norm is finite and positive. It TRUSTS that the norm describes
// the values, because the only writer of a record is the encoder, and the encoder's
// input is an EvaluationVector whose norm a producer settled — within the program,
// a mismatched pair is not constructible (both fields are unexported, and the
// storage-side anchor enumerates this function's callers). On disk, a flipped bit in
// the norm is exactly as undetectable as a flipped bit in a component was before the
// norm was stored; the trust level of the record did not change, only its length.
//
// # Why the refusals are held in another function
//
// So that THIS one stays small enough for the compiler to inline it. A caller that
// reads records in batches — the index's file read and its corpus walk — takes the
// header this returns, copies it into a backing array it allocated once for the
// whole batch, and keeps a pointer into that array. When this function is inlined
// the header never escapes the caller's frame, so the batch pays one allocation
// instead of one per record: 1,500 per search on the 500-file fixture.
//
// Adding statements here can push it past the inliner's budget and put those
// allocations back with nothing in the diff that looks like an allocation.
// TestTheDecodedHeaderDoesNotEscape is what fails when that happens.
func Decoded(values []float64, norm float64) (*EvaluationVector, error) {
	if err := decodable(values, norm); err != nil {
		return nil, err
	}
	return &EvaluationVector{values: values, norm: norm}, nil
}

// decodable is Decoded's refusals — present and non-empty values, a finite positive
// norm — in the same order, reporting the same sentinels. It is a separate function
// only so Decoded's body stays inlinable; nothing else calls it.
func decodable(values []float64, norm float64) error {
	if err := present(values); err != nil {
		return err
	}
	if math.IsNaN(norm) || math.IsInf(norm, 0) {
		return fmt.Errorf("%w: the stored norm is %v", ErrNotFiniteVector, norm)
	}
	if norm <= 0 {
		return fmt.Errorf("%w: the stored norm is %v", ErrZeroVector, norm)
	}
	return nil
}

// present is the half of the conditions answerable without reading a component,
// shared by both producers so they cannot drift.
func present(values []float64) error {
	if values == nil {
		return ErrNilVector
	}
	if len(values) == 0 {
		return ErrEmptyVector
	}
	return nil
}

// nonFiniteAt finds the first component that is not a finite number, so a refusal
// can name it. It is the slow scan, on the path where nothing is returned anyway.
func nonFiniteAt(values []float64) (int, float64, bool) {
	for i, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return i, v, true
		}
	}
	return 0, 0, false
}

// Values is the vector itself — the SAME array, never a copy. The caller owes what
// every holder owes: read it, never write it. Copying here would defeat the sharing
// every re-emission depends on and pay one dims-wide allocation per read.
func (e *EvaluationVector) Values() []float64 { return e.values }

// Norm is |values|, as settled at creation.
func (e *EvaluationVector) Norm() float64 { return e.norm }

// Width is the number of components — the one property that only matters in
// relation to another vector, which is why Cosine asks it of the pair.
func (e *EvaluationVector) Width() int { return len(e.values) }

// Cosine is the similarity between two vectors, or the one reason there is not one —
// the arithmetic, and the judgement, in one place.
//
// # The judgement lives inside
//
// A missing vector (nil on either side) and a mismatched width are both errors,
// decided here, so NO caller checks nil before calling. Not-comparable must not be a
// number: a zero cosine is a true and useful answer for orthogonal vectors, which is
// exactly why it cannot also mean "this comparison did not happen".
//
// # One traversal
//
// Both norms were settled when the vectors were created, so the loop computes the
// dot product and nothing else — one multiply-add per component, two independent
// reads, no recomputation of anything either producer already settled.
func Cosine(a, b *EvaluationVector) (float64, error) {
	if a == nil || b == nil {
		return 0, ErrNilVector
	}
	if len(a.values) != len(b.values) {
		return 0, fmt.Errorf("%w: %d components against %d",
			ErrDimensionMismatch, len(a.values), len(b.values))
	}
	var dot float64
	bv := b.values[:len(a.values)]
	for i, av := range a.values {
		dot += av * bv[i]
	}
	return dot / (a.norm * b.norm), nil
}
