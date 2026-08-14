package ranking

import (
	"errors"
	"fmt"
	"math"
)

// Embedding is a NAMED VECTOR THAT HAS A COSINE: something a similarity can be computed
// against, and which knows what it is of.
//
// # Why this exists, and what it is one layer below
//
// Candidate requires a Chunk, because a candidate is part of a file. A QUERY is not part
// of any file, and the code dealt with that by fabricating one: a package-level Chunk
// keyed "query", built with the unresolved Part{} that the very same function refused for
// the candidate. The fabrication was not the fault. The fault was that Candidate was the
// lowest thing there was, so anything with a key and a vector but no part had to pretend
// to be a candidate.
//
// This is that layer. A query IS one of these. A Candidate HAS one, plus a chunk and a
// relevance — the same move the collection side already made, where Candidates holds what
// needs no vector and the two typed sets add to it.
//
// # What it promises
//
//   - It names something. The key is non-empty, so a rejection can say what failed
//     rather than reading `""` — which is the whole reason the fabricated chunk existed.
//   - Its vector has a cosine. Present, non-empty, every component finite, and a norm
//     above zero. These are the four conditions Candidate.vectorFault used to apply on
//     every admission; they are applied once, here, at the only place an Embedding can
//     come into existence.
//   - Its key and its vector cannot be separated. They travel as one value, so no call
//     site can pair one thing's name with another thing's vector.
//
// NewEmbedding is the only way to obtain a non-zero one — every field is unexported and
// TestAddIsTheOnlyWayIn's R12 fails on an Embedding composite literal anywhere in this
// package outside it. The zero value names nothing and has no vector, which is what
// "this candidate carries no vector" is, and it is the only Embedding another package can
// build.
//
// # It carries its own norm, and that is not premature
//
// A cosine needs |a|, |b| and a·b. The norms are properties of each vector ALONE, so
// computing them per comparison recomputes the query's norm once per stored chunk — on
// the corpus scan that is once per chunk in the project, per search. Computing it at
// construction makes it once per search, and turns the per-comparison pass from three
// multiply-adds per component into one.
//
// The norm is also what makes the zero-vector check free: it is the same sum.
type Embedding struct {
	// key is what this vector is of — a file's path for a candidate, "query" for a
	// query. It exists so a refusal can name its subject.
	key string
	// vector is the embedding itself. It is SHARED, never copied: every set that holds
	// a candidate reads the same array. See VectorSearchCandidates.Add on what the
	// caller owes.
	vector []float64
	// norm is |vector|, computed once at construction. It is > 0 and finite, because a
	// vector for which it is not is refused.
	norm float64
}

var (
	// ErrUnnamedEmbedding is a vector with no key. It is what the ZERO VALUE is, and
	// the reason it is refused is the reason queryChunk used to exist: an error about a
	// vector that cannot say which vector is a worse error than no error at all.
	ErrUnnamedEmbedding = errors.New("ranking: embedding names nothing")
	// ErrMismatchedEmbedding is a chunk paired with a vector of a different file. It
	// became expressible as an ERROR only when the vector started carrying a key; before
	// that the pairing could be wrong and nothing in the call could tell.
	ErrMismatchedEmbedding = errors.New("ranking: the chunk and the vector name different files")
)

// NewEmbedding names a vector, checking every condition under which a cosine exists.
//
// The order is fixed — named, present, non-empty, finite, non-zero — so a vector failing
// more than one always reports the same reason. It is the order Candidate.vectorFault
// used, moved here whole.
//
// It takes the vector; it does not copy it. See VectorSearchCandidates.Add for what the
// caller owes and what enforces it.
//
// # Why the loop has no branch in it
//
// This runs once per STORED CHUNK on the corpus scan — every chunk of every file, on
// every search — so what it does per component is multiplied by the whole index. The
// first version tested each component for NaN and Inf, which cost 49% on that scan
// (measured): two branches per component defeat the vectorisation the bare
// multiply-accumulate gets.
//
// It does not need them. Squaring cannot produce a negative, so every term of the sum is
// non-negative or NaN, and both of the conditions the branch was looking for survive into
// the total: a NaN component makes the sum NaN, and an infinite one makes it +Inf. One
// test of the sum therefore answers what 2n tests of the components answered.
//
// A vector of finite-but-enormous components whose squares overflow to +Inf is also
// refused. That is not a false rejection: a norm that overflows has no usable cosine, and
// calling that "not finite" is the truth about the comparison rather than about the
// components.
//
// The per-component scan still exists, in nonFiniteAt, and runs only when the sum has
// already said something is wrong — so the error still names the component, and the cost
// of naming it is paid on the path that produces no embedding.
func NewEmbedding(key string, vector []float64) (Embedding, error) {
	if key == "" {
		return Embedding{}, ErrUnnamedEmbedding
	}
	if vector == nil {
		return Embedding{}, fmt.Errorf("%w: %q", ErrNilVector, key)
	}
	if len(vector) == 0 {
		return Embedding{}, fmt.Errorf("%w: %q", ErrEmptyVector, key)
	}
	var sum float64
	for _, v := range vector {
		sum += v * v
	}
	if math.IsNaN(sum) || math.IsInf(sum, 0) {
		if i, v, found := nonFiniteAt(vector); found {
			return Embedding{}, fmt.Errorf("%w: %q at component %d is %v", ErrNotFiniteVector, key, i, v)
		}
		// Every component is finite and their squares still overflowed.
		return Embedding{}, fmt.Errorf("%w: %q has a norm too large to represent", ErrNotFiniteVector, key)
	}
	if sum == 0 {
		return Embedding{}, fmt.Errorf("%w: %q", ErrZeroVector, key)
	}
	return Embedding{key: key, vector: vector, norm: math.Sqrt(sum)}, nil
}

// nonFiniteAt finds the first component that is not a finite number, so a rejection can
// name it. It is the slow, branch-per-component scan, on the path where nothing is
// returned anyway.
func nonFiniteAt(vector []float64) (int, float64, bool) {
	for i, v := range vector {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return i, v, true
		}
	}
	return 0, 0, false
}

// Key is what this vector is of.
func (e Embedding) Key() string { return e.key }

// Width is the number of components. It is the one thing about an embedding that only
// matters in relation to another one, which is why Cosine asks and this does not.
func (e Embedding) Width() int { return len(e.vector) }

// named reports whether this is an embedding at all. It is the zero value's one
// distinguishing property, and it is what a candidate's "carries no vector" means.
//
// Unexported, like Chunk.names, and for the same reason: an exported predicate is a rule
// anybody can apply anywhere, which is how the four conditions ended up in six places
// before they were moved into a constructor.
func (e Embedding) named() bool { return e.key != "" }

// Cosine is the similarity between two embeddings, or the one reason there is not one.
//
// # Why it can still fail, and why that is not the fault §3 named
//
// Every condition that is a property of ONE vector — missing, empty, non-finite, no norm
// — was settled when the embeddings were built. What is left is the only condition that
// is a property of the PAIR: two vectors of different widths have no cosine, and no
// single-value constructor can know a width it is not being compared to.
//
// So this returns an error rather than a number, and that distinction is the point. The
// function it replaces, storage.cosineSimilarity, returned 0 for a pair it could not
// compare — a fabricated measurement that reached the caller as a real similarity of
// zero. A zero cosine is a true and useful answer (orthogonal vectors), which is exactly
// why it must not also mean "these were not comparable".
//
// # One pass
//
// The norms were computed at construction, so this computes only the dot product. That is
// one multiply-add per component instead of three, and the query's norm is computed once
// per search rather than once per stored chunk.
func Cosine(a, b Embedding) (float64, error) {
	if !a.named() || !b.named() {
		return 0, ErrUnnamedEmbedding
	}
	if len(a.vector) != len(b.vector) {
		return 0, fmt.Errorf("%w: %q has %d components, %q has %d",
			ErrDimensionMismatch, a.Key(), len(a.vector), b.Key(), len(b.vector))
	}
	var dot float64
	for i := range a.vector {
		dot += a.vector[i] * b.vector[i]
	}
	return dot / (a.norm * b.norm), nil
}
