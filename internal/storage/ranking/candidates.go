// Package ranking holds VectorSearchCandidates and the ranking operations over it.
//
// # Why this is a type and not three functions
//
// Every operation in a hybrid ranking path needs the same thing from its input: a
// candidate that carries a usable vector. MMR's redundancy term is a cosine between
// two of them; a fused set is fed straight back into MMR or into a reranker. When
// that requirement lives in the operations, each one carries its own check, every
// new path grows a new check, and no reader can say from the code where the
// requirement is actually established — which is exactly what happened to Shoka's
// ranking path over 957472f, 7f4454c, eac8472 and 8cb435c: four commits, four
// different places for one guarantee, and a gate hoisted over the whole search in
// the last of them because there was nowhere else left to put it.
//
// A gate per path does not scale and does not hold. A type whose only entry point
// validates does: once a value is inside, every operation on it can compute without
// asking. So Add is the only way a candidate gets in, Add returns an error, and
// MMR, RRF and Rerank all take and return this type — a guarantee established once
// holds through every later operation, and no operation re-checks.
//
// # What this type is NOT
//
// It is not an admission rule over a search. Shoka's substring and BM25 halves read
// the working tree, so a file written seconds ago must remain findable by both, and
// docs/contracts/mcp-v1.md:509-510 says substring matches are never dropped. What
// Add governs is what enters the RANKING, not what enters the result: a candidate
// Add refuses is one this type cannot rank, and its caller is free to — and in
// SearchFilesHybrid does — keep it in the result set, unranked.
package ranking

import (
	"errors"
	"fmt"
	"math"
)

// The rejections, each its own sentinel so a caller can distinguish them with
// errors.Is rather than by reading a string. Every one of them describes a
// candidate on which some later operation would have no defined answer, which is
// the whole basis for rejecting it here rather than guarding for it there.
var (
	// ErrNilVector is a candidate with no vector at all. It is separate from
	// ErrEmptyVector because the two mean different things to a caller even though
	// Go's len() cannot tell them apart: nil is "nothing was looked up for this
	// key" (the lexical half's hit whose file the index does not hold), while a
	// non-nil zero-length slice is "a lookup happened and produced no components",
	// which is a broken index rather than a missing one.
	ErrNilVector = errors.New("ranking: candidate has no vector")
	// ErrEmptyVector is a non-nil vector of length zero. See ErrNilVector.
	ErrEmptyVector = errors.New("ranking: candidate's vector is empty")
	// ErrDimensionMismatch is a vector of a different width from the set's. The
	// FIRST successful Add fixes the width; a cosine between two widths is not a
	// smaller number, it is not an operation.
	ErrDimensionMismatch = errors.New("ranking: candidate's vector has a different width")
	// ErrZeroVector is a vector whose every component is zero. It has no norm, so
	// cosine is undefined for it: it cannot be scored, ranked or thresholded, and a
	// division that returns NaN would poison every comparison it reached.
	ErrZeroVector = errors.New("ranking: candidate's vector is zero")
	// ErrNotFiniteVector is a NaN or an Inf in any component. NaN compares false
	// against everything including itself, so one of them anywhere in a set makes
	// the selection order depend on iteration order rather than on the data.
	ErrNotFiniteVector = errors.New("ranking: candidate's vector holds a non-finite component")
	// ErrDuplicateKey is a key already in the set. Keys ARE unique here — that is
	// the contract, decided rather than inherited: a ranking is over distinct
	// documents, RRF gives a key one rank per input, and a key present twice would
	// be ranked twice and would occupy two positions no other material could reach,
	// which is the exact failure MMR exists to resolve.
	ErrDuplicateKey = errors.New("ranking: candidate's key is already in the set")
)

// candidate is one entry. Every field is unexported and there is no constructor
// but Add, so a value of this type outside the package cannot exist at all — which
// is half of what makes Add the only way in. The other half is that
// VectorSearchCandidates.items is unexported, so no slice of them can be handed in.
type candidate struct {
	key       string
	relevance float64
	vector    []float64
}

// VectorSearchCandidates is a set of retrieval candidates, each GUARANTEED to carry
// a finite, non-zero vector of one shared width, under a key unique in the set.
//
// # What makes Add the only way in
//
// Three things, all mechanical:
//
//  1. Every field here is unexported, so a struct literal from another package can
//     only produce the zero value — the empty set, which is a legitimate starting
//     point and grants nothing.
//  2. candidate's fields are unexported too, so there is no value another package
//     could construct to put in items even if it could reach items.
//  3. Inside this package, a candidate is CONSTRUCTED in exactly one function: Add.
//     MMR, RRF and Rerank re-emit candidates Add already made, through fromAdmitted,
//     which cannot invent one because its argument type is unexported and its
//     elements can only have come out of a set. That is enforced by
//     TestAddIsTheOnlyWayIn (candidates_entry_test.go), which parses this package.
//
// The zero value is a usable empty set. Add is a pointer method because it appends;
// every other operation takes a value receiver and returns a new set, so a value
// that has stopped being Added to is safe to copy and pass around.
type VectorSearchCandidates struct {
	// dims is the width the first successful Add fixed. Zero means the set is
	// empty and no width has been chosen yet.
	dims int
	// seen carries the uniqueness contract. A map rather than a scan because Add is
	// called once per candidate per operation and the sets here are re-emitted by
	// every operation.
	seen map[string]struct{}
	// items is the ranking, in Add order. Add order IS the order: nothing here
	// sorts, because the caller's order is a decision this type must not overwrite
	// — see MMR for what that buys at lambda = 1.
	items []candidate
}

// Add validates a candidate and appends it to the set, or returns the reason it
// cannot be ranked.
//
// The error is not advisory. A caller that ignores it has a candidate it believes
// is in a ranking and is not, which is worse than either outcome on its own — so
// every caller in this repository handles it, and the two in SearchFilesHybrid
// handle it by keeping the document in the RESULT while leaving it out of the
// ranking, which is the only honest thing to do with a document nothing can measure.
//
// # The vector is NOT copied, and that is one rule rather than two
//
// Add takes the caller's slice as it is. It used to copy, on the reasoning that a
// guarantee a caller can revoke by writing to a slice it still holds is not one —
// but that reasoning proves too much, because it is exactly the reasoning
// fromAdmitted stopped applying inside the package, and the property it rests on
// is not a property of the package at all.
//
// A candidate's vector is an EMBEDDING READ OUT OF AN INDEX. Nothing in this system
// has cause to write one: MMR, RRF and the reranker read and compare; normalising or
// projecting produces a new vector rather than overwriting an old one; and the only
// code in the repository that ever assigns to one is vectorindex.decodeChunk, which
// is where a vector comes into existence in the first place. The value is immutable
// by its nature, not by a local convention, so the same method applies on both sides
// of this function's signature.
//
// # What the caller owes, and what enforces it
//
//   - The contract: Add TAKES the vector. A caller must not retain the slice and
//     write to it afterwards. It may keep reading it — every set that holds the
//     candidate reads the same array, which is the point.
//   - What enforces it inside this package: TestAddIsTheOnlyWayIn's R4, which fails
//     on any assignment to a candidate's vector or to an element of one.
//   - What enforces it outside: TestVectorsAreNeverWritten in internal/storage,
//     which scans the whole of internal/storage/ — the only tree that can import
//     this package, because this package is under internal/ — and permits an
//     assignment to a vector only in decodeChunk.
//   - What neither enforces: a write made THROUGH a slice rather than to it, such as
//     copy(v, …). Nothing in the repository does that, and the limit is stated
//     rather than papered over.
//
// Checks run in a fixed order — presence, width, finiteness, non-zero, uniqueness —
// so a candidate that fails more than one always reports the same reason. They read
// the caller's slice and do not retain a second copy of it.
func (c *VectorSearchCandidates) Add(key string, relevance float64, vector []float64) error {
	if vector == nil {
		return fmt.Errorf("%w: %q", ErrNilVector, key)
	}
	if len(vector) == 0 {
		return fmt.Errorf("%w: %q", ErrEmptyVector, key)
	}
	if c.dims != 0 && len(vector) != c.dims {
		return fmt.Errorf("%w: %q has %d components, the set has %d", ErrDimensionMismatch, key, len(vector), c.dims)
	}
	zero := true
	for i, v := range vector {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("%w: %q at component %d is %v", ErrNotFiniteVector, key, i, v)
		}
		if v != 0 {
			zero = false
		}
	}
	if zero {
		return fmt.Errorf("%w: %q", ErrZeroVector, key)
	}
	if _, dup := c.seen[key]; dup {
		return fmt.Errorf("%w: %q", ErrDuplicateKey, key)
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	c.seen[key] = struct{}{}
	c.dims = len(vector)
	c.items = append(c.items, candidate{
		key:       key,
		relevance: relevance,
		vector:    vector,
	})
	return nil
}

// fromAdmitted builds a set from candidates this package ALREADY ADMITTED. It is
// the internal counterpart of Add, and the difference between them is now only that
// it does not validate: neither copies the vector.
//
// # Why validating again is not needed here
//
// Add validates because the caller's vector is unvalidated. That reason does not
// survive inside the package: every element of items came out of a set, so it was
// finite, non-zero, of the set's width and uniquely keyed when it went in.
// Re-checking would be establishing the same guarantee a second and a third time —
// which is what MMR and RRF were doing, at roughly 738 KB per search when they were
// re-copying too.
//
// # What it still does
//
// The items SLICE and the seen MAP are new. Only the float64 backing arrays are
// shared. That matters: a derived set must be able to take an Add of its own without
// writing into the set it came from, so its slice has capacity exactly len (the
// first append reallocates) and its map is its own.
//
// # Why sharing the vectors is safe
//
// Because a vector is never written after it is decoded, anywhere — see Add for the
// whole of the argument and for what enforces it on each side of this package's
// boundary. Inside, that is TestAddIsTheOnlyWayIn's R4, which fails on any
// assignment to the field or to an element of it, ANYWHERE in the package, not
// merely outside this function; TestDerivedSetIsNotDisturbedByItsSource pins the
// behaviour from the other side.
//
// What would break if something later did write one: the write would reach through
// every set derived from that one, and since the search chains MMR into RRF into
// Rerank, through every stage downstream of it. A ranking already computed would
// change underneath its holder, with no error and nothing in the result to show it
// happened — the worst shape a bug can take here, because the output still looks
// like a measurement. An operation that genuinely needed to mutate a vector would
// have to copy first, and R4 would stop it until it did.
//
// # Why no other package can reach it
//
// It is unexported, and so is its parameter type: []candidate cannot be named,
// constructed or obtained outside this package (candidate at candidates.go:75 has no
// exported field and no constructor but Add). So there is no argument another
// package could build for it even if it could name it.
func fromAdmitted(items []candidate) VectorSearchCandidates {
	var out VectorSearchCandidates
	out.items = make([]candidate, len(items))
	copy(out.items, items)
	out.seen = make(map[string]struct{}, len(items))
	for _, it := range out.items {
		out.seen[it.key] = struct{}{}
	}
	if len(out.items) > 0 {
		out.dims = len(out.items[0].vector)
	}
	return out
}

// Len is how many candidates the set holds.
func (c VectorSearchCandidates) Len() int { return len(c.items) }

// Dims is the width every vector in the set has, or 0 for an empty set.
func (c VectorSearchCandidates) Dims() int { return c.dims }

// Keys is the set's keys in its own order, which is the ranking.
func (c VectorSearchCandidates) Keys() []string {
	out := make([]string, 0, len(c.items))
	for _, it := range c.items {
		out = append(out, it.key)
	}
	return out
}

// Relevance reports a key's relevance and whether the key is in the set. Relevance
// is on the producing half's OWN scale — a cosine for the semantic half, a BM25
// score for the lexical half, a fused rank score after RRF — and is never
// comparable across sets that came from different halves. Nothing in this package
// compares two sets' relevances; that is what RRF is for.
func (c VectorSearchCandidates) Relevance(key string) (float64, bool) {
	for _, it := range c.items {
		if it.key == key {
			return it.relevance, true
		}
	}
	return 0, false
}

// cosine is the similarity between two of this set's vectors.
//
// It has NO guards, and that is the point of the whole file. Add has already
// established that both operands are the same width, are finite, and have a
// non-zero norm, so there is no length check to make, no division by zero to
// avoid, and no branch that could return a number for a computation that did not
// happen. storage.cosineSimilarity keeps its own guards because it has other
// callers whose inputs nothing has validated; nothing inside this type consults it.
func cosine(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
