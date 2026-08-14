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
//
// That reasoning is right about the QUERY and was wrong about the stored chunk, and the
// difference is worth stating rather than quietly patching. The query's norm is computed
// once per search and reused against every chunk, which is the saving described above.
// The stored chunk's norm is used exactly once — by the one comparison that named it —
// so computing it at construction bought nothing and cost a second traversal of a 6 KB
// vector, measured at +29% on the per-chunk scan. MeasureAgainst is where that case is
// answered: the chunk's norm rides along on the dot product's pass again, as it did
// before this type existed, and the query's stays where it is.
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
	if err := namedAndPresent(key, vector); err != nil {
		return Embedding{}, err
	}
	var sq float64
	for _, v := range vector {
		sq += v * v
	}
	norm, err := normFrom(key, vector, sq)
	if err != nil {
		return Embedding{}, err
	}
	return Embedding{key: key, vector: vector, norm: norm}, nil
}

// namedAndPresent is the half of the conditions that can be answered without looking at
// a single component: a vector that names nothing, or that is not there.
//
// It is separate because MeasureAgainst asks the same three questions and the answers
// must be the same sentinels in the same order — a condition stated in two places is a
// condition that will eventually be stated two ways.
func namedAndPresent(key string, vector []float64) error {
	if key == "" {
		return ErrUnnamedEmbedding
	}
	if vector == nil {
		return fmt.Errorf("%w: %q", ErrNilVector, key)
	}
	if len(vector) == 0 {
		return fmt.Errorf("%w: %q", ErrEmptyVector, key)
	}
	return nil
}

// normFrom turns a vector's sum of squares into its norm, or into the reason it has
// none. It is the other half of the conditions — the two that ARE answered by reading
// every component, and which are therefore answered from the ONE number a traversal
// already produced rather than from a traversal of their own.
//
// The vector is passed only so a rejection can name the component at fault; it is read
// on the error path and nowhere else.
func normFrom(key string, vector []float64, sq float64) (float64, error) {
	if math.IsNaN(sq) || math.IsInf(sq, 0) {
		if i, v, found := nonFiniteAt(vector); found {
			return 0, fmt.Errorf("%w: %q at component %d is %v", ErrNotFiniteVector, key, i, v)
		}
		// Every component is finite and their squares still overflowed.
		return 0, fmt.Errorf("%w: %q has a norm too large to represent", ErrNotFiniteVector, key)
	}
	if sq == 0 {
		return 0, fmt.Errorf("%w: %q", ErrZeroVector, key)
	}
	return math.Sqrt(sq), nil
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

// traversal is what ONE pass over a pair of vectors accumulates.
//
// # What it is, and what it must not become
//
// It is a RESULT — the return value of a loop, holding the numbers that loop produced —
// and nothing else. It is unexported, it has no methods, it names no file and no part,
// and it does not belong to the Candidate hierarchy: a candidate is a measurement of a
// part of a document, and this is the arithmetic a measurement is derived from. It lives
// here, beside the loop that fills it and the one function that reads it, so that
// "everything one traversal computed" is a single value with a single producer.
//
// # Why it exists
//
// Because a pass that computes two quantities and returns one of them forces its caller
// to compute the other in a pass of its own. That is what happened: the cosine's loop had
// always produced both norms as a by-product of reading both vectors, and when the norm
// moved to construction it stopped being a by-product and became its own traversal of the
// same 6 KB.
//
// Operations per component went DOWN — three multiply-adds to two — and the scan got
// slower. The cost is therefore per TRAVERSAL and not per operation: a second loop pays
// to read the vector again and runs its own serial accumulation, and neither of those
// appears in an operation count. Measured in isolation at the shipped width (768
// components, medians of 5): the fused three-accumulator loop 373 ns per vector, the two
// separate loops 641 ns, this two-accumulator loop 330 ns. Fewer traversals beats fewer
// operations, and two independent accumulator chains beat three or one.
type traversal struct {
	// dot is a·b, the numerator of the cosine.
	dot float64
	// sq is b·b, the sum of squares of the SECOND vector. It is what the norm is the
	// square root of, and what the finite and non-zero conditions are read from.
	sq float64
}

// pass reads a pair of vectors once and accumulates everything that reading them
// produces. The two must be the same length; MeasureAgainst is the only caller and it
// establishes that before calling.
//
// # Why the first vector's own sum is not accumulated here
//
// Because it is not per-comparison work. `a` is the QUERY, and a query's norm is a
// property of the query alone: it was computed when the query was named, once per
// search, and accumulating it again here would recompute it once per stored chunk —
// which is precisely the 3n-per-component loop this replaces. Two quantities are what
// this traversal has to produce; the third is already in hand, and returning to
// computing it would be restoring the cost rather than removing it.
//
// The reslice is a bounds-check hint, not a fix: the lengths are equal on entry, and
// telling the compiler so keeps the inner loop free of a per-component check.
func pass(a, b []float64) traversal {
	var t traversal
	b = b[:len(a)]
	for i, av := range a {
		bv := b[i]
		t.dot += av * bv
		t.sq += bv * bv
	}
	return t
}

// MeasureAgainst is the cosine between a query and a vector that has NOT been named
// yet — computed, together with every condition under which that vector has a cosine at
// all, in one traversal of the pair.
//
// # Why this exists beside Cosine
//
// Cosine compares two embeddings, both of which already carry their norm, so it reads
// each vector once and that is the whole of its work. That is the right shape for MMR,
// which compares candidates already in a set.
//
// The corpus scan is not that shape. It holds a query embedding and a RAW slice
// decoded out of the index, and it wants a number; it does not keep the vector. Naming
// the slice first and comparing second reads it twice — once for its norm, once for the
// dot product — for a value the caller discards on the next line. This does both in the
// pass that has to happen anyway.
//
// # It returns a number, not an embedding, and that is deliberate
//
// Both callers on the scan path used the similarity and threw the Embedding away, so
// returning one would be manufacturing a value nobody wants — and it would mean a second
// place in this package where an Embedding is filled, which is the thing R12 exists to
// prevent. A caller that needs to KEEP the vector uses NewEmbedding, as
// FromLexicalSearchCandidates does; a caller that needs to compare one uses this.
//
// # The conditions are the same conditions
//
// Named, present, non-empty, finite, non-zero — the same five NewEmbedding applies, from
// the same two helpers, reported with the same sentinels. Width is checked before the
// loop rather than after, because a loop over a mismatched pair is not a worse answer, it
// is not an operation; the sentinel a caller sees for a mismatched pair is unchanged.
//
// The arithmetic is unchanged too, term for term and in the same order, so the cosine is
// bit-identical to naming-then-comparing. TestOneTraversalIsBitIdenticalToTwo asserts
// that with no tolerance.
func MeasureAgainst(query Embedding, key string, vector []float64) (float64, error) {
	if !query.named() {
		return 0, ErrUnnamedEmbedding
	}
	if err := namedAndPresent(key, vector); err != nil {
		return 0, err
	}
	if len(vector) != len(query.vector) {
		return 0, fmt.Errorf("%w: %q has %d components, %q has %d",
			ErrDimensionMismatch, query.Key(), len(query.vector), key, len(vector))
	}
	t := pass(query.vector, vector)
	norm, err := normFrom(key, vector, t.sq)
	if err != nil {
		return 0, err
	}
	return t.dot / (query.norm * norm), nil
}
