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
// No MMR, no cosine, no RRF, no rerank, no width. Not "unimplemented for now": a
// vector-arithmetic method here would be a method that needs something the type does
// not promise, and adding one would put the type back in the position that produced
// 8cb435c — a vector rule applied on a path that performs no vector arithmetic, with
// a newly written file disappearing from the results as the price. An operation that
// genuinely needs a vector goes through FromLexicalSearchCandidates, which is the
// only place the constraint is applied and which returns what could not meet it
// rather than dropping it. TestAddIsTheOnlyWayIn's R8 enumerates this type's methods
// so that stays true by test rather than by intention.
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

// Add appends a file and the score that ranks it to the lexical ranking.
//
// # There is no vector parameter, and that is the change this type needed
//
// It used to take one, on the reasoning that "no constraint on vectors" meant a
// lexical candidate MAY carry one. Carrying a vector now means carrying the chunk it
// was computed from, and this side has no chunk to name: BM25 ranks whole documents
// and determines no span, and on the no-embedding path there is no chunk index to
// consult at all. A vector without its chunk is exactly the half-set field this design
// refuses, so the parameter is gone rather than left to be passed nil by every caller.
//
// What that costs is nothing: no caller ever passed one. What it buys is that
// "unconstrained about vectors" is now "has no vector", which is a property a reader
// can check rather than a promise about behaviour.
//
// The only error is ErrDuplicateKey, and it is returned rather than swallowed for
// the same reason the vector set returns its own: a caller that believes a candidate
// is in a ranking and is wrong has the one failure that produces no evidence.
func (c *LexicalSearchCandidates) Add(file FileRef, relevance float64) error {
	return c.base.admit(Candidate{file: file, relevance: relevance})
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
