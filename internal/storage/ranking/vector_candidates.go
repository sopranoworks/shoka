package ranking

import (
	"errors"
	"fmt"
	"iter"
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
//  2. Candidate's fields are unexported too, so the only Candidate another package
//     can build is the zero value, whose vector is nil and which Add refuses.
//  3. The base is a NAMED FIELD and not an embedded one, so no method of it is
//     promoted here and admission cannot be inherited — see Candidates
//     (candidates.go:103) for the whole of that argument.
//  4. Inside this package, a candidate that ends up in one of these is CONSTRUCTED
//     in exactly two functions: CalcRelevanceBetween, which computes its relevance
//     from the two vectors, and FromLexicalSearchCandidates, which carries BM25's
//     across. MMR, RRF and Rerank re-emit candidates one of those already made,
//     through fromAdmitted, which cannot invent one because it is unexported and its
//     elements can only have come out of a set.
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

// Add appends a candidate to the set, or returns the reason it cannot be ranked.
//
// It takes a Candidate rather than the parts of one, which is what makes
// CalcRelevanceBetween the way a vector candidate comes to exist: outside this package
// there is no other way to obtain one whose vector is not nil, so there is no way to
// put a candidate in this set whose relevance nobody computed.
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
// # What Add checks, and what it does not
//
// It asks the CANDIDATE whether it can be ranked by a vector at all
// (IsValidForVectorSearch), and then adds the one requirement that is not a property
// of any single candidate: the set's shared width. A width is a fact about a ranking —
// two vectors of different lengths have no cosine between them — so it cannot be asked
// of a candidate on its own, and this is the whole of what "the set states what it
// requires; the candidate knows what makes it valid" means in code.
//
// The error carries WHICH condition failed, even though the predicate is a bool. The
// two are not the same question: nothing in the repository branches on the six, but
// SearchFilesHybrid logs the reason, and a rejection that said only "invalid" would
// make a broken index (ErrEmptyVector) indistinguishable from a missing one
// (ErrNilVector) in the one place anybody would look.
func (c *VectorSearchCandidates) Add(cd Candidate) error {
	if !cd.IsValidForVectorSearch() {
		return cd.vectorFault()
	}
	if c.dims != 0 && len(cd.vector) != c.dims {
		return fmt.Errorf("%w: %q has %d components, the set has %d",
			ErrDimensionMismatch, cd.Key(), len(cd.vector), c.dims)
	}
	if err := c.base.admit(cd); err != nil {
		return err
	}
	c.dims = len(cd.vector)
	return nil
}

// IsValidForVectorSearch reports whether this candidate could be ranked by its vector:
// it has one, it is not empty, every component is finite, and it is not all zeros (so
// it has a norm and therefore a cosine).
//
// It is a fact about the candidate, so it lives on the candidate. What it deliberately
// does NOT ask is width — no candidate can know a width it is not being compared to,
// and both callers supply the other side of that question themselves: Add compares it
// with the set's, CalcRelevanceBetween with the query's.
//
// It returns a bool rather than an error because the caller that needs a reason
// already has something better than one: FromLexicalSearchCandidates hands back the
// rejected candidates themselves, which carry their key, their score and their vector,
// where an error would carry a sentence.
func (c Candidate) IsValidForVectorSearch() bool { return c.vectorFault() == nil }

// vectorFault is the one implementation of the four conditions above, returning WHICH
// one failed. IsValidForVectorSearch is this, reduced to a bool; Add and
// CalcRelevanceBetween return it when they have to say why.
//
// It is a method and not a function over a raw slice, which is not a cosmetic
// difference: a package-level predicate over a []float64 is a rule anybody can apply
// anywhere and therefore a rule that will be applied in more than one place, which is
// exactly the four-commit history the package doc describes.
//
// Order is fixed — presence, emptiness, finiteness, non-zero — so a candidate failing
// more than one always reports the same reason.
func (c Candidate) vectorFault() error {
	if c.vector == nil {
		return fmt.Errorf("%w: %q", ErrNilVector, c.Key())
	}
	if len(c.vector) == 0 {
		return fmt.Errorf("%w: %q", ErrEmptyVector, c.Key())
	}
	zero := true
	for i, v := range c.vector {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Errorf("%w: %q at component %d is %v", ErrNotFiniteVector, c.Key(), i, v)
		}
		if v != 0 {
			zero = false
		}
	}
	if zero {
		return fmt.Errorf("%w: %q", ErrZeroVector, c.Key())
	}
	return nil
}

// CalcRelevanceBetween is how a vector candidate comes into existence: by having its
// similarity to the query computed, not by being assembled and scored afterwards.
//
// The conditions under which a candidate is valid for vector search are exactly the
// conditions under which this computation is possible — a vector that is missing,
// empty, non-finite or without a norm has no cosine — so there is no separate
// validation step here, only the same question asked of both operands, plus the one
// question that is about the PAIR: whether they are the same width.
//
// # The query is checked per call
//
// It would be cheaper to check the query vector once per search and trust it
// afterwards. This does not, and the reason is the package doc's: a function that
// trusted one of its arguments would be a rule established somewhere else, and
// "somewhere else" is where the four commits before this type put it. The cost is one
// extra pass over the query vector per candidate, on a path that already reads both
// vectors twice; it is measured in the report rather than assumed.
//
// The query is checked AS a candidate, keyed "query", because the conditions are the
// candidate's own and stating them twice is the thing being avoided. It is never
// admitted to anything.
//
// # It takes a RESOLVED Chunk, and therefore cannot be handed half a measurement
//
// A similarity is between the query and ONE PART of a document, so the caller says
// which part — and a caller that has no partition has not measured a part and has
// nothing to be scored. A provisional chunk is refused here (ErrUnresolvedChunk), as is
// an unnamed one, both before a candidate exists.
//
// That is what makes "every candidate in a VectorSearchCandidates names a resolved
// part" true rather than customary: this and FromLexicalSearchCandidates are the only
// two functions that build one, both require resolution, and every later stage
// re-emits what they made.
//
// The returned candidate carries the vector it was measured with, uncopied, on the
// same terms as everything else here: see Add.
func CalcRelevanceBetween(queryVec, candidateVec []float64, chunk Chunk) (Candidate, error) {
	if !chunk.names() {
		return Candidate{}, ErrUnnamedChunk
	}
	if !chunk.Resolved() {
		return Candidate{}, fmt.Errorf("%w: %q", ErrUnresolvedChunk, chunk.Key())
	}
	q := Candidate{chunk: queryChunk, vector: queryVec}
	if err := q.vectorFault(); err != nil {
		return Candidate{}, err
	}
	cd := Candidate{chunk: chunk, vector: candidateVec}
	if err := cd.vectorFault(); err != nil {
		return Candidate{}, err
	}
	if len(queryVec) != len(candidateVec) {
		return Candidate{}, fmt.Errorf("%w: %q has %d components, the query has %d",
			ErrDimensionMismatch, chunk.Key(), len(candidateVec), len(queryVec))
	}
	return Candidate{
		chunk:     chunk,
		relevance: cosine(queryVec, candidateVec),
		vector:    candidateVec,
	}, nil
}

// queryChunk is what the query vector is checked UNDER: it is not a document and is
// never admitted to anything, but vectorFault reports the key it failed on and a
// rejection reading `""` would be worse than one reading "query".
//
// The error is discarded because it cannot occur: NewChunk refuses an empty path and a
// negative offset, and both arguments here are constants that are neither. Its part is
// the unknown one, which is honest — a query has no partition — and harmless, because
// this value is never scored, only read for its key.
var queryChunk, _ = NewChunk(FileRef{Path: "query"}, Part{}, 0)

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
// # It RESOLVES the candidate's position, and that is the same lookup
//
// A lexical candidate arrives with a PROVISIONAL chunk: the document, and a line its
// terms were seen on. It has no partition, because the half that produced it has none —
// BM25 scans text, and the partition lives in the index.
//
// The lookup is handed that provisional chunk and returns the RESOLVED one together
// with its vector, from one read: a stored record knows its own span, so the record
// whose span contains the line yields the part, the offset within it, and the vector, all
// three. That is why the parameter is a Chunk and not a FileRef — the caller is being
// asked to resolve a position, not to look up a file — and why there is no second
// lookup for the vector.
//
// # Resolution IS the qualification
//
// A candidate whose position resolves to no stored part is not converted. That single
// condition replaces "does the index hold a vector for this file", and it is stricter in
// a way worth naming: a file the index holds STALE parts for can now fail to resolve
// where it used to convert on any vector at all. It is not dropped from the search —
// the rejected side comes back as a lexical ranking, its caller keeps it in the result,
// and it is ranked by nothing, which is what has always happened to a candidate the
// ranking cannot measure.
//
// What that does to the six rejections is in the report; the short of it is that
// ErrNilVector stops being reachable through this function — no record, no resolution,
// no vector to be nil — while the rest stay, because a record that exists can still hold
// a broken vector and this is not the place to start trusting the store.
//
// A lookup that names a DIFFERENT FILE is refused, as is one that hands back a chunk
// that is still provisional. Nothing in the repository does either — every caller
// resolves against the records of the path it was handed — but a conversion that
// accepted the first would produce a candidate whose relevance measured one document
// under another's name (what R9 forbids by assignment), and one that accepted the second
// would put an unresolved position into a set whose whole promise is that it was
// measured.
//
// A nil lookup is legal and means there is nothing to resolve against — every candidate
// is then rejected, which is exactly what a caller with no index should get.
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
//
// # The one vector candidate whose relevance is not a similarity
//
// Everywhere else, a vector candidate is the result of CalcRelevanceBetween and its
// relevance IS its cosine to the query. Here it is not: the converted candidate keeps
// the BM25 score it arrived with. That is deliberate and is the whole reason the
// fusion downstream exists.
//
// BM25 ranked these documents, and that ranking is the second axis. Recomputing each
// one's relevance as a cosine would hand RRF two cosine rankings and quietly delete
// the axis the fusion is for — a fused set that looked like two opinions and was one.
// RRF fuses by RANK, so what has to survive the conversion is the order, and the score
// that explains that order has to survive with it or the set stops being able to say
// what ranked it.
func FromLexicalSearchCandidates(l LexicalSearchCandidates, measured func(Chunk) ([]float64, Chunk)) (VectorSearchCandidates, LexicalSearchCandidates) {
	accepted := make([]Candidate, 0, l.base.Len())
	rejected := make([]Candidate, 0)
	dims := 0
	for _, it := range l.base.items {
		// The candidate that WOULD be admitted: this file's own BM25 score, kept, with
		// the resolved position and the vector of the part it resolved to. Asking it
		// whether it is valid is the same question Add asks, of the same method — see
		// IsValidForVectorSearch.
		var v []float64
		var chunk Chunk
		if measured != nil {
			v, chunk = measured(it.chunk)
		}
		cd := Candidate{chunk: chunk, relevance: it.relevance, vector: v}
		if !chunk.Resolved() || chunk.Key() != it.Key() ||
			!cd.IsValidForVectorSearch() || (dims != 0 && len(v) != dims) {
			// The REJECTED candidate is the input, not this one: it goes back to a
			// set that constrains nothing, so it keeps the vector it arrived with
			// (usually none) rather than the one that failed to qualify it.
			rejected = append(rejected, it)
			continue
		}
		dims = len(v)
		accepted = append(accepted, cd)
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
// It is unexported, and so is its parameter type: []Candidate cannot be named,
// constructed or obtained outside this package. Inside the package there is one
// thing it must not be handed — a lexical set's items, which are candidates the
// vector constraint was never applied to and which would arrive here as a set
// claiming they were. Nothing in the language stops that, because both sets hold
// []Candidate; TestAddIsTheOnlyWayIn's R7 does, by enumerating the four functions
// that may call this at all.
func fromAdmitted(items []Candidate) VectorSearchCandidates {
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

// All iterates the ranking in its own order. See Candidates.All.
func (c VectorSearchCandidates) All() iter.Seq[Candidate] { return c.base.All() }

// Relevance reports a key's relevance and whether the key is in the set. See
// Candidates.Relevance for what the number means and does not mean.
func (c VectorSearchCandidates) Relevance(key string) float64 { return c.base.Relevance(key) }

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
