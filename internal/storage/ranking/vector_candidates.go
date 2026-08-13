package ranking

import (
	"errors"
	"fmt"
	"math"
)

// The vector rejections, each its own sentinel so a caller can distinguish them with
// errors.Is rather than by reading a string. Every one of them describes a candidate
// on which some later operation would have no defined answer, which is the whole
// basis for rejecting it here rather than guarding for it there.
//
// They belong to THIS set and to the conversion into it. LexicalSearchCandidates
// raises none of them, because it performs no vector arithmetic and has nothing that
// would go undefined.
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
	// FIRST admitted candidate fixes the width; a cosine between two widths is not a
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
)

// VectorSearchCandidates is a ranking whose every member is GUARANTEED to carry a
// finite, non-zero vector of one shared width, under a key unique in the set.
//
// # What makes admission the only way in
//
// Four things, all mechanical:
//
//  1. Every field here is unexported, so a struct literal from another package can
//     only produce the zero value — the empty set, which is a legitimate starting
//     point and grants nothing.
//  2. candidate's fields are unexported too, so there is no value another package
//     could construct to put in the ranking even if it could reach it.
//  3. The base is a NAMED FIELD and not an embedded one, so no method of it is
//     promoted here and admission cannot be inherited — see Candidates
//     (candidates.go:103) for the whole of that argument.
//  4. Inside this package, a candidate that ends up in one of these is CONSTRUCTED
//     in exactly two functions: Add and FromLexicalSearchCandidates, both of which
//     apply the constraint below. MMR, RRF and Rerank re-emit candidates one of
//     those already made, through fromAdmitted, which cannot invent one because its
//     argument type is unexported and its elements can only have come out of a set.
//
// All four are enforced by TestAddIsTheOnlyWayIn (candidates_entry_test.go), which
// parses this package.
//
// The zero value is a usable empty set. Add is a pointer method because it appends;
// every other operation takes a value receiver and returns a new set, so a value
// that has stopped being added to is safe to copy and pass around.
type VectorSearchCandidates struct {
	// base holds the ranking itself and the operations that need no vector. Named,
	// never embedded; see the type doc, point 3.
	base Candidates
	// dims is the width the first admitted candidate fixed. Zero means the set is
	// empty and no width has been chosen yet.
	dims int
}

// Add validates a candidate and appends it to the set, or returns the reason it
// cannot be ranked.
//
// The error is not advisory. A caller that ignores it has a candidate it believes
// is in a ranking and is not, which is worse than either outcome on its own — so
// every caller in this repository handles it, and SearchFilesHybrid handles it by
// keeping the document in the RESULT while leaving it out of the ranking, which is
// the only honest thing to do with a document nothing can measure.
//
// # The vector is NOT copied, and that is one rule rather than two
//
// Add takes the caller's slice as it is. It used to copy, on the reasoning that a
// guarantee a caller can revoke by writing to a slice it still holds is not one —
// but that reasoning proves too much, because it is exactly the reasoning
// baseFromAdmitted does not apply inside the package, and the property it rests on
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
	if err := usableVector(key, vector, c.dims); err != nil {
		return err
	}
	if err := c.base.admit(candidate{key: key, relevance: relevance, vector: vector}); err != nil {
		return err
	}
	c.dims = len(vector)
	return nil
}

// usableVector is the constraint itself, in one place because it is applied in two:
// here for a candidate a caller offers, and in FromLexicalSearchCandidates for one
// that arrives with a vector found for it afterwards. Two copies of a rule is how
// the four-commit history in the package doc started.
//
// dims is the set's current width, or 0 for a set that has not fixed one yet.
func usableVector(key string, vector []float64, dims int) error {
	if vector == nil {
		return fmt.Errorf("%w: %q", ErrNilVector, key)
	}
	if len(vector) == 0 {
		return fmt.Errorf("%w: %q", ErrEmptyVector, key)
	}
	if dims != 0 && len(vector) != dims {
		return fmt.Errorf("%w: %q has %d components, the set has %d", ErrDimensionMismatch, key, len(vector), dims)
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
	return nil
}

// FromLexicalSearchCandidates is the ONE place the vector constraint is applied to
// lexical candidates. It returns what converted and what did not.
//
// # Why the dependency points this way
//
// The vector side knows about the lexical side and not the reverse: there is no
// ToVectorSearchCandidates on LexicalSearchCandidates, deliberately. A conversion
// that lived on the lexical type would put a vector rule on the type whose whole
// definition is that it has none, and the no-embedding path would once again be one
// careless call away from being gated by a rule it has no use for. Here, a caller
// that never fuses never names this function and no vector rule touches its
// candidates at all.
//
// # Where the vector comes from
//
// From the CALLER, through a lookup, not from a search this function performs.
// A ranking package cannot open a chunk index — it is the wrong side of the
// dependency, and reaching one would drag storage's index into every user of this
// type. More concretely, in Shoka's flow the vector is already in hand: the search
// looked it up while placing that hit's offset and snippet, so a lookup closure over
// what it already has costs nothing and a second index scan would cost a scan.
//
// A candidate that already carries a vector keeps it, and the lookup is consulted
// only for one that does not. A retrieval that determined a vector has better claim
// to it than a lookup handed in afterwards; BM25 determines none, so in Shoka's flow
// every candidate takes the lookup's. A nil lookup is legal and means there is
// nothing to fill in with — every vectorless candidate is then rejected, which is
// exactly what a caller with no index should get.
//
// # The two returns
//
// The rejected side is a LexicalSearchCandidates because those candidates have no
// usable vector and the vector type cannot represent them. A caller that does not
// care writes `accepted, _ :=`; one that wants to count or log them has them without
// a second mechanism, and — this is the point — they are still CANDIDATES, in their
// own order, which is what makes it possible to keep them in a result while leaving
// them out of a ranking.
//
// Order is preserved on both sides: each output holds its members in the order the
// input ranked them.
func FromLexicalSearchCandidates(l LexicalSearchCandidates, vector func(key string) []float64) (VectorSearchCandidates, LexicalSearchCandidates) {
	accepted := make([]candidate, 0, l.base.Len())
	rejected := make([]candidate, 0)
	dims := 0
	for _, it := range l.base.items {
		v := it.vector
		if v == nil && vector != nil {
			v = vector(it.key)
		}
		if err := usableVector(it.key, v, dims); err != nil {
			rejected = append(rejected, it)
			continue
		}
		dims = len(v)
		accepted = append(accepted, candidate{key: it.key, relevance: it.relevance, vector: v})
	}
	return fromAdmitted(accepted), fromAdmittedLexical(rejected)
}

// fromAdmitted builds a vector set from candidates this package ALREADY ADMITTED —
// through Add or through the conversion above, both of which applied the constraint.
//
// # Why validating again is not needed here
//
// Add validates because the caller's vector is unvalidated. That reason does not
// survive inside the package: every element here came out of a set or out of the
// conversion, so it was finite, non-zero, of the set's width and uniquely keyed.
// Re-checking would be establishing the same guarantee a second and a third time —
// which is what MMR and RRF were doing, at roughly 738 KB per search when they were
// re-copying too.
//
// # Why no other package can reach it, and what stops THIS one misusing it
//
// It is unexported, and so is its parameter type: []candidate cannot be named,
// constructed or obtained outside this package. Inside the package there is one
// thing it must not be handed — a lexical set's items, which are candidates the
// vector constraint was never applied to and which would arrive here as a set
// claiming they were. Nothing in the language stops that, because both sets hold
// []candidate; TestAddIsTheOnlyWayIn's R7 does, by enumerating the four functions
// that may call this at all.
func fromAdmitted(items []candidate) VectorSearchCandidates {
	var out VectorSearchCandidates
	out.base = baseFromAdmitted(items)
	if len(items) > 0 {
		out.dims = len(items[0].vector)
	}
	return out
}

// Len is how many candidates the set holds.
func (c VectorSearchCandidates) Len() int { return c.base.Len() }

// Keys is the set's keys in its own order, which is the ranking.
func (c VectorSearchCandidates) Keys() []string { return c.base.Keys() }

// Relevance reports a key's relevance and whether the key is in the set. See
// Candidates.Relevance for what the number means and does not mean.
func (c VectorSearchCandidates) Relevance(key string) (float64, bool) { return c.base.Relevance(key) }

// Dims is the width every vector in the set has, or 0 for an empty set. It is the
// one accessor that has no counterpart on the lexical type, because a width is only
// meaningful where every member has one.
func (c VectorSearchCandidates) Dims() int { return c.dims }

// cosine is the similarity between two of this set's vectors.
//
// It has NO guards, and that is the point of the whole file. Admission has already
// established that both operands are the same width, are finite, and have a
// non-zero norm, so there is no length check to make, no division by zero to avoid,
// and no branch that could return a number for a computation that did not happen.
// storage.cosineSimilarity keeps its own guards because it has other callers whose
// inputs nothing has validated; nothing inside this type consults it.
func cosine(a, b []float64) float64 {
	var dot, na, nb float64
	for i := range a {
		dot += a[i] * b[i]
		na += a[i] * a[i]
		nb += b[i] * b[i]
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
