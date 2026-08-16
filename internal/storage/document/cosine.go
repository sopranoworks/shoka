package document

import "github.com/sopranoworks/shoka/pkg/vector"

// HasVector is the one question a similarity evaluation asks of its operands:
// what did this embed to. Vector returns the embedding, or nil for a value that
// carries none — and nil is an ordinary state, judged inside vector.Cosine, so an
// implementer does not guard it and a caller does not check it.
//
// Chunk satisfies it as it stands (Vector, chunk.go). The interface exists so that
// what a query is need not be what a part of a document is for the two to be
// comparable: either side of a cosine is anything that can answer this.
type HasVector interface {
	Vector() *vector.EvaluationVector
}

// Cosine is the similarity between what two operands embedded to, or the one reason
// there is not one.
//
// It lives here on the placement rule: both parameters and the operation are this
// package's vocabulary, and its consumers — the ranking stage and the store's scan
// loops — both sit above it. This package is the floor they share, and it already
// imports pkg/vector, so the operation costs it no new dependency.
//
// # The wrapper stays a wrapper
//
// It takes the two vectors out and passes them on. The judgement — a missing vector
// on either side, a mismatched width — lives INSIDE vector.Cosine, one layer further
// down, in one place, so this function contains no condition: a condition here would
// be a second place to be wrong, and the reason no caller of either form checks nil.
//
// A chunk with no vector is an ordinary state (a lexical hit, a file the indexer
// has not reached), and comparing one is an ordinary refusal: an error, never a
// number. A zero cosine is a true answer for orthogonal vectors, which is exactly
// why "not comparable" must not share its value.
func Cosine(a, b HasVector) (float64, error) {
	return vector.Cosine(a.Vector(), b.Vector())
}
