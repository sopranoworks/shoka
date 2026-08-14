// Package ranking holds the candidate sets a hybrid retrieval path ranks over, and
// the ranking operations on them.
//
// # Why these are types and not functions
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
// asking.
//
// # Why there are three of them
//
// A candidate carries a vector or it does not, and which of those is true is not the
// candidate's business — it is a property of the RETRIEVAL that produced it. A cosine
// scan cannot return a file it has no vector for; BM25 determines no vector at all.
// So the constraint belongs to the SET:
//
//	Candidates                  the operations that need no vector, implemented once
//	├─ VectorSearchCandidates   every member's vector is usable
//	└─ LexicalSearchCandidates  no constraint on vectors whatsoever
//
// and the result that reaches the caller is one of two shapes:
//
//	embedding model configured   RRF(cosine half, converted lexical half), then reranked
//	no embedding model           the lexical ranking, with no vector arithmetic anywhere
//
// That second line is the distinction 8cb435c lost, and the reason a single type was
// not enough: it applied a vector-search admission rule to a path that performs no
// vector arithmetic, and a file the index did not yet hold stopped being findable.
// With the sets separated there is no rule on that path to apply — LexicalSearchCandidates
// has no vector operation to protect, so there is nothing for a well-meaning gate to
// be hoisted out of.
//
// A BM25 candidate INSIDE the fused ranking is a different thing from a lexical
// result: it is on its way into RRF, MMR and the reranker, so it needs a vector, and
// FromLexicalSearchCandidates is the one place it is required to have one.
//
// # What these types are NOT
//
// They are not an admission rule over a search. Shoka's substring and BM25 halves
// read the working tree, so a file written seconds ago must remain findable by both,
// and docs/contracts/mcp-v1.md:509-510 says substring matches are never dropped.
// What the vector constraint governs is what enters the RANKING, not what enters the
// result: a candidate it refuses is one the ranking cannot measure, and its caller is
// free to — and in SearchFilesHybrid does — keep it in the result set, unranked.
package ranking

import (
	"errors"
	"fmt"
	"iter"
)

// ErrDuplicateKey is a key already in the set. It is the one rejection BOTH sets
// make, which is why it lives on the base: keys ARE unique here — that is the
// contract, decided rather than inherited: a ranking is over distinct documents, RRF
// gives a key one rank per input, and a key present twice would be ranked twice and
// would occupy two positions no other material could reach, which is the exact
// failure MMR exists to resolve.
var ErrDuplicateKey = errors.New("ranking: candidate's key is already in the set")

// Candidate is one entry: the chunk it refers to — which document, and which part of
// it — the relevance that ranks it, and the vector it was measured with, the last of
// those present only if a vector search produced it.
//
// # Exported type, unexported fields
//
// The type is exported because CalcRelevanceBetween returns one and
// VectorSearchCandidates.Add takes one: a caller outside this package has to be able
// to name what it is holding. Every FIELD stays unexported, so what it can hold is
// only what this package produced. `ranking.Candidate{}` written elsewhere is the zero
// value, whose vector is nil, and Add refuses it — there is no exported way to fill
// one in, which is what keeps an exported type from being a way in.
//
// # Relevance is never absent
//
// Every candidate carries one, because there is no way to make one without producing
// it: CalcRelevanceBetween computes it from two vectors
// (vector_candidates.go), LexicalSearchCandidates.Add takes the score BM25 already
// ranked by (lexical_candidates.go), and FromLexicalSearchCandidates carries that
// score across. Candidates.Relevance therefore returns a float64 and not a
// (float64, bool): the bool asked a caller to reason about a state the type cannot be
// in.
//
// # What it refers to
//
// A candidate that could not say which document and which part of it it refers to
// would not be a candidate: nothing downstream could fetch its text or say what it
// had ranked. So it holds a Chunk — one type for both halves of that one question
// (chunk.go) — it is not optional, and it is the identity: Key is the chunk's path.
// Carrying it is what let the search stop maintaining a parallel result set and
// reconciling it against the ranking by string.
//
// It used to be a FileRef plus a bare int, and the int could not refuse to exist: a
// candidate could hold ordinal 0 meaning the first part and ordinal 0 meaning nobody
// set one. Chunk is constructible only when it names something real, so admit can
// refuse the one value that names nothing and there is no unset state left to tolerate.
//
// # A vector is optional, and what requires one is the SET's business
//
// A candidate may carry an Embedding and may not. IsValidForVectorSearch
// (vector_candidates.go) is the candidate's own answer to whether it could be ranked
// by one, and since an Embedding cannot exist unless it has a cosine, that answer is
// now "did anyone give me one" rather than four conditions re-applied per admission.
// What a set requires is still the set's answer: a shared width is a fact about a
// ranking, not about any one member of it, so VectorSearchCandidates.Add asks the
// candidate what it is and then adds the one requirement only a set can have.
type Candidate struct {
	// chunk is which document this candidate refers to and which part of it — the
	// D and the p of Sim(Q, Chunk(D, p)). It is also the candidate's identity: Key
	// is the chunk's path, and the ranking's uniqueness is over files.
	//
	// Every candidate names one, whichever half produced it, and admit refuses one
	// that does not. A vector is what SOME part of a document embedded to, so a
	// candidate carrying a vector and no part could not say what it had measured;
	// and a candidate carrying no vector still refers to a part, because BM25's
	// score is built from terms that are somewhere in the document.
	chunk     Chunk
	relevance float64
	// embedding is the named vector this candidate was measured on, or the zero
	// Embedding when it carries none. It is one value rather than a loose []float64
	// because a vector and what it is of are one fact: a candidate holding a vector
	// whose key was somebody else's could not say what it had measured, and no call
	// site can now express that.
	embedding Embedding
}

// FileRef identifies the file a candidate refers to.
//
// # What it holds, and why only that
//
// A path, and nothing else. Three things were considered and rejected:
//
//   - namespace and project — fixed for the whole of a search (they are arguments to
//     SearchFilesHybrid), so they distinguish no two candidates in any ranking this
//     type can hold;
//   - the content hash the vector index stores per file (vectorindex.Store.FileHash)
//     — it exists and would say WHICH VERSION of the file was embedded, which is a
//     real question, but nothing downstream asks it and reading it costs one bbolt
//     lookup per candidate. A field nothing reads, paid for per candidate, is padding;
//   - the merged result's index — that is result provenance, not a property of the
//     file, and putting it here would recreate the coupling this type was widened to
//     remove.
//
// It is a struct rather than a bare string because a candidate referring to a file is
// a different claim from a candidate having a name, and because the two questions the
// last three directives kept running together — what this refers to, and how it is
// keyed — become one field and one accessor rather than two strings that can disagree.
//
// It is composed into Chunk (chunk.go) rather than replaced by it: which document is a
// question the search asks on its own, and which part of it is not.
type FileRef struct {
	// Path is the file's path within the project, in the same form the search and
	// the store use it.
	Path string
}

// Chunk is which document this candidate refers to and which part of it. There is no
// second accessor for the file alone: the chunk answers that (Chunk.File), and a
// candidate-level shortcut would be a second spelling of one fact.
func (c Candidate) Chunk() Chunk { return c.chunk }

// Key is the candidate's identity in a ranking, which is its file's path. It is
// derived rather than stored: a key beside the chunk that names the file would be the
// same fact written twice, and two places for one fact is two places to disagree.
func (c Candidate) Key() string { return c.chunk.Key() }

// Relevance is what ranks this candidate, on its producing half's own scale.
func (c Candidate) Relevance() float64 { return c.relevance }

// Candidates is the base: a ranking of uniquely-keyed candidates, and the operations
// over one that need no vector.
//
// It is used by COMPOSITION THROUGH A NAMED FIELD and is never embedded — see
// VectorSearchCandidates (vector_candidates.go:68) and LexicalSearchCandidates
// (lexical_candidates.go:28), each of which holds it as `base`. That is deliberate
// and is the answer to the one hazard the split creates: Go promotes an embedded
// type's methods, so an embedded base carrying admit would hand
// VectorSearchCandidates a way in that skips its vector check entirely, and the
// promoted method would be spelled `v.admit(…)` — indistinguishable at the call site
// from a method the type actually declares. Nothing is embedded, so nothing is
// promoted, and TestAddIsTheOnlyWayIn's R6 fails on any struct in this package that
// embeds this type.
//
// Exporting it costs nothing and says what the shape is: no exported function returns
// one, and neither leaf's field holding one is exported, so a caller outside this
// package can name the type and can obtain only the empty value.
//
// The zero value is a usable empty ranking.
type Candidates struct {
	// seen carries the uniqueness contract. A map rather than a scan because
	// admission runs once per candidate per operation and the sets here are
	// re-emitted by every operation.
	seen map[string]struct{}
	// items is the ranking, in admission order. That order IS the order: nothing
	// here sorts, because the caller's order is a decision these types must not
	// overwrite — see MMR for what that buys at lambda = 1.
	items []Candidate
}

// admit appends an already-constructed candidate, enforcing the two rules common to
// every ranking: it names a chunk, and a key appears once.
//
// # Why the chunk rule is here
//
// Because it is not a vector rule. Both halves name a part — the semantic half the
// chunk whose vector scored the file, the lexical half the part its terms are
// concentrated in — so the requirement is shared, and a requirement shared by both
// sets belongs to the base for the same reason uniqueness does. Putting it here is
// also what makes it unavoidable: admit is the only append, so THIS LINE is what
// prevents an unnamed part from existing anywhere in any ranking. The zero Chunk is
// the only one another package can build (chunk.go), and it is exactly what this
// refuses.
//
// It takes a candidate rather than the parts of one ON PURPOSE. Constructing a
// candidate is where a set's own constraint is applied — the vector set's Add checks
// a vector before it builds one, the lexical set's Add has nothing to check — so
// admission has to be the step AFTER that decision, not a place where the decision
// could be skipped. TestAddIsTheOnlyWayIn's R2 enumerates the three functions that
// may construct a candidate at all, which is what stops this being a way in.
func (c *Candidates) admit(cd Candidate) error {
	if !cd.chunk.names() {
		return ErrUnnamedChunk
	}
	if _, dup := c.seen[cd.Key()]; dup {
		return fmt.Errorf("%w: %q", ErrDuplicateKey, cd.Key())
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	c.seen[cd.Key()] = struct{}{}
	c.items = append(c.items, cd)
	return nil
}

// Len is how many candidates the ranking holds.
func (c Candidates) Len() int { return len(c.items) }

// Keys is the ranking's keys in its own order, which is the ranking. It is a fresh
// slice: the caller may sort it, truncate it or keep it, and the set is unaffected.
func (c Candidates) Keys() []string {
	out := make([]string, 0, len(c.items))
	for _, it := range c.items {
		out = append(out, it.Key())
	}
	return out
}

// All iterates the ranking in its own order.
//
// It exists so a caller can ask the ranking what it holds instead of asking for a
// list of keys and then looking each one up somewhere else. That is what the search
// used to do — Keys() into a position map into a parallel result set — and the
// candidates now carry enough (their file, their chunk, their relevance) that the
// walk answers directly.
func (c Candidates) All() iter.Seq[Candidate] {
	return func(yield func(Candidate) bool) {
		for _, it := range c.items {
			if !yield(it) {
				return
			}
		}
	}
}

// Relevance is a key's relevance, or 0 for a key the ranking does not hold.
//
// It is on the producing half's OWN scale — a cosine for the semantic half, a BM25
// score for the lexical half, a fused rank score after RRF — and is never comparable
// across sets that came from different halves. Nothing in this package compares two
// sets' relevances; that is what RRF is for.
//
// # Why there is no second return value
//
// It used to return (float64, bool). The bool asked the caller to reason about a
// state that does not exist: a candidate's relevance is never absent — see Candidate
// — so the only thing the bool could distinguish was a key the set does not hold at
// all, which is a different question and had no caller asking it. Every caller in the
// repository discarded it or asserted it true. A method that answers "is this key
// here" belongs beside this one, named for that question, and can be added when
// something needs it.
func (c Candidates) Relevance(key string) float64 {
	for _, it := range c.items {
		if it.Key() == key {
			return it.relevance
		}
	}
	return 0
}

// head is the ranking's first n candidates — the truncation MMR needs for its n and
// Rerank needs for its candidate pool. It needs no vector, so it lives here.
//
// It returns the INTERIOR slice rather than a copy. Every caller hands the result
// straight to a re-emission, which copies; none retains it; and it is unexported, so
// the set of callers is this package. A copy here would be a second allocation per
// stage for a slice that is read once.
func (c Candidates) head(n int) []Candidate {
	if n > len(c.items) {
		n = len(c.items)
	}
	return c.items[:n]
}

// baseFromAdmitted builds a base from candidates this package ALREADY ADMITTED, for
// the two leaf re-emitters. It is where "a derived set shares nothing writable" is
// implemented, once:
//
// The items SLICE and the seen MAP are new. Only the float64 backing arrays are
// shared. That matters: a derived set must be able to take an admission of its own
// without writing into the set it came from, so its slice has capacity exactly len
// (the first append reallocates) and its map is its own.
//
// Why sharing the vectors is safe, and what would break if it stopped being: see
// VectorSearchCandidates.Add (vector_candidates.go).
func baseFromAdmitted(items []Candidate) Candidates {
	var out Candidates
	out.items = make([]Candidate, len(items))
	copy(out.items, items)
	out.seen = make(map[string]struct{}, len(items))
	for _, it := range out.items {
		out.seen[it.Key()] = struct{}{}
	}
	return out
}
