package ranking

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

// Add appends a candidate to the lexical ranking.
//
// vector may be anything at all, nil included, and nothing here looks at it. That is
// not laxity — it is the type's definition. A caller with a vector in hand may pass
// it and the conversion will prefer it; Shoka's BM25 half has none and passes nil.
//
// The only error is ErrDuplicateKey, and it is returned rather than swallowed for
// the same reason the vector set returns its own: a caller that believes a candidate
// is in a ranking and is wrong has the one failure that produces no evidence.
func (c *LexicalSearchCandidates) Add(key string, relevance float64, vector []float64) error {
	return c.base.admit(candidate{key: key, relevance: relevance, vector: vector})
}

// fromAdmittedLexical re-emits candidates as a lexical set. Its one caller today is
// FromLexicalSearchCandidates, for the rejected side, and it needs no counterpart to
// fromAdmitted's caution: this type applies no constraint, so there is no guarantee
// a re-emission could launder.
func fromAdmittedLexical(items []candidate) LexicalSearchCandidates {
	var out LexicalSearchCandidates
	out.base = baseFromAdmitted(items)
	return out
}

// Len is how many candidates the ranking holds.
func (c LexicalSearchCandidates) Len() int { return c.base.Len() }

// Keys is the ranking's keys in its own order, which is BM25's order.
func (c LexicalSearchCandidates) Keys() []string { return c.base.Keys() }

// Relevance reports a key's score and whether the key is in the ranking. See
// Candidates.Relevance for what the number means and does not mean.
func (c LexicalSearchCandidates) Relevance(key string) (float64, bool) { return c.base.Relevance(key) }
