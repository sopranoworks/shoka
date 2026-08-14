package ranking

import (
	"errors"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The vector rejections are pkg/vector's, aliased here so every existing errors.Is
// caller — and every test that names them through this package — reads the same
// sentinel object the constructors and Cosine actually return.
//
// They moved down a layer with the type: the conditions under which a cosine exists
// are properties of the vector, so they are checked where a vector comes into
// existence (vector.New, when the embedder answers; vector.Decoded, when the store
// reads a record), and this package no longer re-states them anywhere.
var (
	// ErrNilVector is a candidate with no vector at all — the lexical half's hit
	// whose file the index does not hold, or a comparison offered a chunk that
	// carries none. It is also what Cosine reports for a nil side, which is why no
	// caller checks nil before calling.
	ErrNilVector = vector.ErrNilVector
	// ErrEmptyVector is a non-nil vector of length zero: a lookup that happened and
	// produced no components, which is a broken producer rather than a missing value.
	ErrEmptyVector = vector.ErrEmptyVector
	// ErrDimensionMismatch is a vector of a different width — from the set's, or
	// from the other side of a comparison. The one condition that is a property of
	// the PAIR, so it is Cosine's and Add's to raise.
	ErrDimensionMismatch = vector.ErrDimensionMismatch
	// ErrZeroVector is a vector whose every component is zero; it has no norm.
	ErrZeroVector = vector.ErrZeroVector
	// ErrNotFiniteVector is a NaN or an Inf in any component, or a norm that
	// overflowed.
	ErrNotFiniteVector = vector.ErrNotFiniteVector
)

// The chunk rejections moved down a layer with the type, on the same terms: the
// conditions under which a chunk names something are checked where a chunk comes
// into existence (document.NewChunk, NewStoredChunk, ResolvedAt). This package
// aliases the one it raises itself — the admission refuses the unnamed chunk — and
// declares the one that is its own: resolution is a requirement of MEASUREMENT, not
// of being a chunk, so the sentinel for it never moved.
var (
	// ErrUnnamedChunk is a chunk with no file — the zero value, which is the one
	// Chunk another package can produce without a constructor, and the one every
	// admission refuses.
	ErrUnnamedChunk = document.ErrUnnamedChunk
	// ErrUnresolvedChunk is a provisional chunk offered where a resolved one is
	// required. It is not a malformed value — a provisional chunk is a legitimate,
	// fully-named thing — it is one that has not yet been resolved against a
	// partition, and a similarity is between a query and a PART.
	ErrUnresolvedChunk = errors.New("ranking: chunk names no part of a known partition")
)

// Cosine is the similarity between what two chunks embedded to, or the one reason
// there is not one.
//
// # The wrapper stays a wrapper
//
// It takes the two vectors out and passes them on. The judgement — a missing vector
// on either side, a mismatched width — lives INSIDE vector.Cosine, in one place, so
// this function contains no condition: a condition here would be a second place to
// be wrong, and the reason no caller of either form checks nil.
//
// A chunk with no vector is an ordinary state (a lexical hit, a file the indexer
// has not reached), and comparing one is an ordinary refusal: an error, never a
// number. A zero cosine is a true answer for orthogonal vectors, which is exactly
// why "not comparable" must not share its value.
func Cosine(a, b document.Chunk) (float64, error) {
	return vector.Cosine(a.Vector(), b.Vector())
}
