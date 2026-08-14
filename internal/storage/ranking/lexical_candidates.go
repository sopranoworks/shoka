package ranking

import (
	"iter"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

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

// Add appends a chunk and the score that ranks it to the lexical ranking.
//
// # It takes a PROVISIONAL Chunk, and that is the honest shape for this side
//
// A term frequency is obtained by walking the document and finding the terms, so where
// they are is determined at the moment the score is built. What is NOT determined is
// which part of the document that is: the partition lives in the vector index, and this
// half has no index — on the no-embedding path there is none to have.
//
// So what the caller names is a position and not a part: the line its most informative
// matched term first occurs on, in a document with no partition. Chunk calls that
// provisional, and it is a fully named thing rather than an absence — see document.Chunk.
// FromLexicalSearchCandidates resolves it, on the one path that has a partition to
// resolve it against, and the path that never converts never pays for one.
//
// An earlier shape had this side compute a partition of its own to name a part with.
// That was correct and cost 649 KB and ~1.1 ms of every search, including every search
// that then threw the answer away.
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
func (c *LexicalSearchCandidates) Add(chunk document.Chunk, relevance float64) error {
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
