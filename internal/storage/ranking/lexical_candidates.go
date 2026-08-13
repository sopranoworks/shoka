package ranking

import "iter"

// LexicalSearchCandidates is a ranking with NO constraint on vectors.
//
// It is what a term-scoring retrieval produces. BM25 ranks whole documents by how
// well their terms match and determines no vector at all, so a set of its output
// cannot promise one — and, crucially, does not need to: nothing that can be done
// with this type reads a vector.
//
// # What is deliberately absent
//
// No MMR, no cosine, no RRF, no rerank, no width. An operation that
// genuinely needs a vector goes through FromLexicalSearchCandidates, which is the
// only place the constraint is applied and which returns what could not meet it
// rather than dropping it.
//
// # What it does promise
//
// The one rule every ranking shares: a key appears once. That is the base's, and it
// is all of it.
//
// The zero value is a usable empty ranking.
type LexicalSearchCandidates struct {
	// base holds the ranking itself. Named, never embedded — see Candidates
	// (candidates.go:103); on this type it matters in the other direction too, since
	// embedding a base that gained a vector-aware method later would give this type
	// one without anybody writing it here.
	base Candidates
}

// Add appends a chunk and the score that ranks it to the lexical ranking.
//
// # It takes a Chunk, and this side really can name one
//
// A BM25 term frequency is obtained by walking the document and finding the terms, so
// where they are is determined at the moment the score is built. What the caller names
// here is the part of the document holding the greatest idf-weighted mass of the
// query's matched terms — see storage's lexicalHalf, which computes it.
//
// There is still NO vector parameter. That is the type's definition rather than a gap:
// BM25 determines no vector, nothing that can be done with this type reads one, and a
// candidate here carrying one would be claiming a measurement nothing performed. A
// vector reaches these candidates in exactly one place, FromLexicalSearchCandidates,
// which brings the chunk that vector was computed from with it.
//
// The errors are ErrDuplicateKey and ErrUnnamedChunk, and they are returned rather
// than swallowed for the same reason the vector set returns its own: a caller that
// believes a candidate is in a ranking and is wrong has the one failure that produces
// no evidence.
func (c *LexicalSearchCandidates) Add(chunk Chunk, relevance float64) error {
	return c.base.admit(Candidate{chunk: chunk, relevance: relevance})
}

// fromAdmittedLexical re-emits candidates as a lexical set. Its one caller today is
// FromLexicalSearchCandidates, for the rejected side, and it needs no counterpart to
// fromAdmitted's caution: this type applies no constraint, so there is no guarantee
// a re-emission could launder.
func fromAdmittedLexical(items []Candidate) LexicalSearchCandidates {
	var out LexicalSearchCandidates
	out.base = baseFromAdmitted(items)
	return out
}

// Len is how many candidates the ranking holds.
func (c LexicalSearchCandidates) Len() int { return c.base.Len() }

// Keys is the ranking's keys in its own order, which is BM25's order.
func (c LexicalSearchCandidates) Keys() []string { return c.base.Keys() }

// Relevance is a key's score, or 0 for a key the ranking does not hold. See
// Candidates.Relevance.
func (c LexicalSearchCandidates) Relevance(key string) float64 { return c.base.Relevance(key) }

// All iterates the ranking in its own order — BM25's. See Candidates.All.
func (c LexicalSearchCandidates) All() iter.Seq[Candidate] { return c.base.All() }
