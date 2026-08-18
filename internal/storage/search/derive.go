package search

import (
	"context"
	"errors"
	"fmt"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// ErrNotEmbedded is a question whose phrase has no vector: no embedder is configured,
// or the one that is could not answer. It is not a failure of the search — the
// question is then ToClex's, which is a whole derivation and not a damaged ToCvec —
// and it is returned so the door can say which of the two it ran.
var ErrNotEmbedded = errors.New("search: the question's phrase was not embedded")

// ErrNotRetrieved is a retrieval that could not be read at all — a store error, not an
// empty result. It is distinct from ErrNotEmbedded because the two mean different
// things to a caller: one says the question has no vector, the other says the corpus
// could not answer, and a caller that reported them alike would make a broken index
// indistinguishable from an absent embedder.
var ErrNotRetrieved = errors.New("search: a retrieval could not be read")

// The MMR parameters this path ships with.
//
// NEITHER IS DERIVED FROM MEASUREMENT. No sweep was run for them, no corpus was built,
// and neither value is claimed to retrieve better than another — they are arguments to
// MMR precisely so that measuring them later needs data, not an edit here. The values
// are unchanged by this change; what moved is where they are written, from the
// caller's file into the path's.
//
// What they preserve: lambda = 1 collapses MMR's score to the retrieval's own
// evaluation, so each retrieval's selection is its own ranking and the fusion sees
// exactly what it saw before this stage existed; n = 0 selects every candidate, so
// nothing is dropped for resembling something else.
//
// What that costs: the redundancy this stage exists to resolve is not resolved. A
// retrieval whose top is three documents saying the same thing still hands the fusion
// three ranks for one piece of material. It costs nothing at runtime — at lambda = 1
// MMR evaluates no cosine and requires no vector — so the price is entirely that the
// mechanism is present and idle until somebody measures a better lambda.
const (
	mmrLambda = 1.0
	mmrN      = 0
)

// ToCexact is the question, derived from its words appearing literally.
//
//	ToCexact : Q ⇒ C  =  Phrase(Q)
//
// It is a derivation like the other two and its output is candidates like theirs, and
// it was neither before this: the walk's matches were the door's material, assembled
// into result rows beside the ranking and joined back to it by path. What made that
// necessary was a candidate that could not carry what a row needs; a candidate now
// carries the words at the position it names, so a row is made FROM one.
//
// # The instrument's scale has one value on it
//
// A substring match is not a measurement. The phrase walk asks whether a document
// contains the words and the answer is yes or no, so every candidate here is admitted
// with 1 — the whole of what containment measures. Nothing reads it: the answer reports
// what the TERM and MEANING retrievals measured, and a document that is only a
// substring match carries neither of those numbers, which is exactly what the contract
// says it carries.
//
// # It has seats, and they are wider than a half's
//
// `PhraseSeats`, not `candidateSeats`. The two numbers bound different things: the ranked
// halves' seats are the POOL a fusion needs to see both axes' evidence for a document,
// and this set's are a bound on the ANSWER — every candidate here reaches the caller as a
// match, none of them is fused with anything, and the contract exempts them from the
// caller's `limit`. So the number that bounds them is a different kind of number and it
// is larger.
//
// What it is NOT is unbounded. An earlier reading of the contract put no seats here at
// all; the clause governs what reaches the ANSWER, and a derivation that retains a
// document per matching file in the corpus is a derivation whose work follows the corpus.
// What that costs at the boundary is stated in the report, not smoothed over.
func (q Q) ToCexact() (C, error) {
	c := q.candidates(PhraseSeats)
	if q.in.corpus == nil {
		return c, ErrNoCorpus
	}
	found, err := q.in.corpus.Phrase(q)
	if err != nil {
		return c, err
	}
	var failed error
	for r := range found {
		if aerr := c.admit(r.At, r.Score); aerr != nil {
			if errors.Is(aerr, ErrNoSeat) {
				break
			}
			failed = fmt.Errorf("search: phrase candidate %q: %w", r.At.Key(), aerr)
			break
		}
	}
	if failed != nil {
		return c, failed
	}
	return c, nil
}

// ToClex is the question, derived from its terms.
//
//	ToClex : Q ⇒ C  =  BM25(Q)
//
// The term retrieval hands back what it found — a document, the position its scoring
// pointed at, and the score — and the gate makes the candidates, in the retrieval's
// own order, up to the field's seats.
//
// # What a candidate here holds, and what it does not
//
// A chunk and one evaluation. The chunk is PROVISIONAL: the document and the line its
// most informative matched term first occurs on, with no partition — because the
// partition is not a property of the document. chunking.SplitHeadings takes the
// configured embedder's derived byte bound, so the same bytes partition differently
// under different embedders, and a document that lands before any embedder is
// configured has no bound at all. So a candidate exists, with a real position and no
// part, before anything CAN name its part. That is what provisional IS, and
// TestThePartitionIsNotAPropertyOfTheDocument holds it.
//
// # Best-effort, and what that means
//
// A corpus that cannot read its term statistics retrieves nothing, and this returns an
// empty C rather than an error: a missing term retrieval degrades recall and must
// never fail a search. What it does NOT do is swallow a refusal at the gate — a
// candidate the gate would not hold is a candidate that is not held, and the reason is
// returned to the caller with it.
func (q Q) ToClex() (C, error) {
	c := q.candidates(q.in.seats)
	if q.in.corpus == nil {
		return c, ErrNoCorpus
	}
	var failed error
	for r := range q.in.corpus.Terms(q) {
		if err := c.admit(r.At, r.Score); err != nil {
			if errors.Is(err, ErrNoSeat) {
				// The seats are full. Not a fault: the derivation is complete, and
				// stopping the range is what stops the retrieval — nothing tells it
				// to stop, it simply is not asked for another.
				break
			}
			failed = fmt.Errorf("search: term candidate %q: %w", r.At.Key(), err)
			break
		}
	}
	if failed != nil {
		return c, failed
	}
	return c, nil
}

// ToCvec is the question, derived from what it means — which contains the derivation
// from its terms.
//
//	ToCvec : Q ⇒ C  =  RRF( MMR( Cosine(Q', D) ), MMR( Q.ToClex ) )
//
// Q' is this same question carrying what its phrase embedded to. The embedding happens
// HERE, inside the derivation that needs it, and not at the door: a vector is a
// derivation of the one question, not a second question, and a door that embedded
// would be a door doing something other than raising Q.
//
// # Both derivations return the same C
//
// Not the same type wrapped twice — the same type, from the same gate, in the same
// field. That is what lets the fusion be arithmetic rather than a conversion: there is
// no crossing between two candidate types, so there is nothing for a caller to perform
// between the two retrievals, and RRF(∅, ToClex) = ToClex falls out of the sum (see
// RRF) instead of out of a branch.
//
// # A question that could not embed
//
// It is ToClex's. This returns ErrNotEmbedded and an empty C, and the door runs the
// other derivation — which is a whole derivation, not a degraded version of this one.
// The distinction matters because it is the one 8cb435c lost: a path that performs no
// vector arithmetic must have no vector rule applied to it, and the way to guarantee
// that is for it not to be this function.
//
// # Re-ranking is inside
//
// The judge is the last word on the ORDER of the candidates, so it is a stage of the
// derivation and runs here. A degrade is not an error the question sees: the fused
// order is a perfectly good answer, so the outcome is returned beside the set for the
// caller to log and nothing is failed.
func (q Q) ToCvec(ctx context.Context) (C, RerankOutcome, error) {
	if q.in.corpus == nil {
		return C{}, RerankOutcome{}, ErrNoCorpus
	}
	vec, err := q.in.corpus.Embedding(ctx, q)
	if err != nil {
		return C{}, RerankOutcome{}, fmt.Errorf("%w: %w", ErrNotEmbedded, err)
	}
	if vec == nil {
		return C{}, RerankOutcome{}, ErrNotEmbedded
	}
	qv := q.embedded(vec)

	meanings, err := qv.in.corpus.Meanings(ctx, qv)
	if err != nil {
		return C{}, RerankOutcome{}, fmt.Errorf("%w: the meaning retrieval: %w", ErrNotRetrieved, err)
	}
	cvec := qv.candidates(qv.in.seats)
	var failed error
	for at := range meanings {
		// The evaluation is computed here, from the two vectors, rather than handed
		// in by the retrieval: a candidate's number is the question's measurement of
		// it, and there is no way to assert one. A part with no vector is not a
		// meaning the scan could have returned, and if one arrives it is reported
		// rather than scored.
		sim, cerr := document.Cosine(qv, at)
		if cerr != nil {
			failed = fmt.Errorf("search: meaning candidate %q: %w", at.Key(), cerr)
			break
		}
		if aerr := cvec.admit(at, sim); aerr != nil {
			if errors.Is(aerr, ErrNoSeat) {
				break
			}
			failed = fmt.Errorf("search: meaning candidate %q: %w", at.Key(), aerr)
			break
		}
	}
	if failed != nil {
		return C{}, RerankOutcome{}, failed
	}

	clex, err := qv.ToClex()
	if err != nil {
		return C{}, RerankOutcome{}, err
	}

	vecPicks, err := cvec.MMR(mmrLambda, mmrN)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	lexPicks, err := clex.MMR(mmrLambda, mmrN)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	fused, err := vecPicks.RRF(lexPicks)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	ranked, outcome := fused.rerank(ctx, qv.in.corpus.Judge())
	return ranked, outcome, nil
}
