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

// mmrLambda is the weight MMR gives a candidate's OWN relevance against its redundancy
// with what has already been selected. It is the only number this stage takes that does
// not follow from something else — `n` follows from the seats (see Q.window) — so it is
// measured rather than picked.
//
//	MMR(Dᵢ) = λ · Sim(Dᵢ, Q) − (1 − λ) · max Sim(Dᵢ, Dⱼ)
//
// # 0.7, and what measured it
//
// The 2026-08-22 measurement (that report's §3, instrument in lambda_diag_test.go): two
// fixed queries over 80 real documents each from test_data's own corpus, embedded by the
// deployment's own embedder, MMR at 1.0 / 0.9 / 0.8 / 0.7 / 0.5 / 0.3 / 0.0 with the
// shipped seats. What was read off it is not a score — there is no answer-quality
// instrument here that survives the backend's nondeterminism, and averaging runs would be
// counting — but WHICH candidate each value declines and what takes its place:
//
//   - 1.0 declines nothing. It is truncation, and the window buys nothing.
//   - 0.9 through 0.7 decline only near-copies. Every candidate dropped at these values
//     sat at cosine 0.90-0.94 with a document that STAYED selected: a design document and
//     its v3, an investigation and the implementation report that follows it, session 1
//     and session 2 of the same week's work.
//   - 0.5 and below start declining documents at 0.86-0.88 — documents that share a
//     subject rather than repeat a document — and at 0.0 the selection drops documents
//     that ANSWER the query (three of the web-UI documents, on a query about the web UI)
//     to keep one per topic.
//
// 0.7 is the most diversification for which every declined candidate is still a near-copy
// of one that remains. What it spends is about 0.02 of cosine at the tail of the window:
// the documents that take the freed places sat at 0.4600-0.4621 against the 0.4812-0.4837
// of the copies they replaced.
//
// # It is provisional, and what would settle it
//
// The measurement above says what the selection IS at each value; it does not say which
// selection produces better ANSWERS, because nothing here can. Settling that needs an
// end-to-end instrument whose verdict survives generation variance — many questions with
// known answers, run per value, graded — which is the shape of the librarian gate and
// costs a generation per question per value. Until such a run exists this value is argued
// from the selections above and not from a score.
//
// It is a CONSTANT and an ARGUMENT both: written here, where the path is, and passed to
// MMR, so measuring another value needs data and not an edit to the stage.
//
// What it is not is a threshold. Nothing is admitted or refused by it: at every value in
// [0,1] MMR selects `n` candidates and its first pick is the retrieval's own top, so
// lambda decides WHICH of the window fills the seats, never how many.
const mmrLambda = 0.7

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
// `PhraseSeats`, not the question's seats. The two numbers bound different things: the
// ranked halves' seats are the POOL a fusion needs to see both axes' evidence for a
// document, and this set's are a bound on the ANSWER — every candidate here reaches the
// caller as a match, none of them is fused with anything, and the contract exempts them
// from the caller's `limit`. So the number that bounds them is a different kind of number
// and it is larger.
//
// What it is NOT is unbounded. An earlier reading of the contract put no seats here at
// all; the clause governs what reaches the ANSWER, and a derivation that retains a
// document per matching file in the corpus is a derivation whose work follows the corpus.
// What that costs at the boundary is stated in the report, not smoothed over.
func (q Q) ToCexact() (C, error) {
	c := q.candidates(PhraseSeats, theAnswer)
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
// The term retrieval hands back the documents its terms name and what BM25 measured
// for each; the gate keeps the `seats` best of them, and the derivation then asks the
// corpus where in each of those the question is answered (located).
//
// # The SCORE decides the seats, and the date only breaks a tie
//
// The set is a keepBest one, so what is held is the highest-ranked of everything the
// retrieval offered rather than the first the retrieval happened to offer. That is the
// difference between an ordering a reader can act on and one they cannot: under
// arrival order a document carrying every query term but sitting behind `seats` newer
// documents carrying one of them was never held, so ADDING A TERM could not raise its
// rank — and adding a term is the move a reader makes when an answer is too broad.
//
// The retrieval's order still decides what the score cannot. Two documents BM25 scores
// alike are separated by their date, newest first (ranksAbove), which is a decider a
// reader can name where "whichever path sorts first" is not.
//
// # It is pulled to exhaustion, and what that costs
//
// A keepBest set cannot stop early: a document that loses to the current worst says
// nothing about the next one. So the term stream is consumed whole, and the postings
// DECODED per search follow the query terms' document frequencies rather than the
// seats. What does not follow them is what is held (the seats), what is read (one
// document per seat, in located) or what is scored past a point-lookup. The report
// states the numbers rather than hiding them behind the seats, and Q.Within is what
// bounds the walk when a reader narrows.
//
// # What a candidate here holds, and what it does not
//
// A chunk and one evaluation. The chunk may be PROVISIONAL — the document with no
// partition — because the partition is not a property of the document.
// chunking.SplitHeadings takes the configured embedder's derived byte bound, so the
// same bytes partition differently under different embedders, and a document that
// lands before any embedder is configured has no bound at all. So a candidate exists,
// with no part, before anything CAN name its part. That is what provisional IS, and
// TestThePartitionIsNotAPropertyOfTheDocument holds it.
//
// # Best-effort, and what that means
//
// A corpus that cannot read its term statistics retrieves nothing, and this returns an
// empty C rather than an error: a missing term retrieval degrades recall and must
// never fail a search. What it does NOT do is swallow a refusal at the gate — a
// candidate the gate would not hold is a candidate that is not held, and the reason is
// returned to the caller with it.
func (q Q) ToClex() (C, error) { return q.toClex(q.in.seats) }

// toClex is ToClex over a stated number of seats.
//
// The number is a parameter because the two callers want different windows for the same
// reason MMR exists: inside ToCvec this half is SELECTED FROM, so it is opened at the
// window (Q.window) and MMR fills the seats out of it; called on its own — the degrade,
// where the question could not embed — nothing selects from it, so a wider window would
// buy nothing and cost one document read per extra seat (see located).
func (q Q) toClex(seats int) (C, error) {
	c := q.best(seats, aPool)
	if q.in.corpus == nil {
		return c, ErrNoCorpus
	}
	// One reading of the term instrument: the stream this pulls, and which of the
	// question's terms the corpus holds at all. The coverage is not asked for and not
	// re-derived — it comes back with the retrieval that read it, and the set carries
	// it from here to the answer.
	stream, cov := q.in.corpus.Terms(q)
	c.cov = cov
	var failed error
	for r := range stream {
		if err := c.admit(r.At, r.Score); err != nil {
			if errors.Is(err, ErrNoSeat) {
				// Not a fault, and NOT a reason to stop. The set keeps the best it has
				// been offered (keepBest), so a document that loses to the current
				// worst says nothing about the next one: the derivation is complete
				// when the retrieval is exhausted, and that is the only thing that
				// ends it.
				continue
			}
			failed = fmt.Errorf("search: term candidate %q: %w", r.At.Key(), err)
			break
		}
	}
	if failed != nil {
		return c, failed
	}
	return c.located()
}

// located is this set with every candidate pointing at the part of its document that
// answers the question, carrying that part's words.
//
// # Why it is a stage and not something the retrieval did
//
// Because the term retrieval offers every document its terms name and the set holds the
// best `seats` of them. Resolving a passage costs a read of the document and of its
// stored parts, so doing it where the documents are OFFERED makes a search read a file
// per document of a common term — the corpus walk this whole path exists to avoid.
// Doing it where they are SELECTED costs one read per seat, whatever the corpus.
//
// # It is not a candidate filling itself in later
//
// Nothing half-built leaves this function. The located chunks go back through the gate
// — a fresh set of the same size, admitted in the order this one holds — so every
// candidate any consumer sees was made at the gate from a chunk that carries the words
// at the position it names, exactly like a meaning or a phrase candidate. There is no
// method on a candidate that fills one in, and no consumer that could call one.
//
// A document the corpus cannot locate anything in is kept, at no position: that is what
// Corpus.Locate answers for a document nothing can measure, and dropping it instead
// would let an unbuilt vector index remove a document BM25 ranked — which is 8cb435c.
func (c C) located() (C, error) {
	if c.q.in.corpus == nil {
		return c, ErrNoCorpus
	}
	out := c.q.candidates(c.seats, c.bound)
	out.cut, out.cov = c.cut, c.cov
	for _, it := range c.items {
		at, err := c.q.in.corpus.Locate(c.q, it.chunk)
		if err != nil {
			return C{}, fmt.Errorf("search: term candidate %q: %w", it.Key(), err)
		}
		if aerr := out.admit(at, it.eval); aerr != nil {
			return C{}, fmt.Errorf("search: term candidate %q: %w", it.Key(), aerr)
		}
	}
	return out, nil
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
	cvec := qv.candidates(qv.window(), aPool)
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

	clex, err := qv.toClex(qv.window())
	if err != nil {
		return C{}, RerankOutcome{}, err
	}

	// Each half is now selected down to the seats out of the window it was opened at.
	// n is not a number chosen here: it is what the half was widened FOR, so the two
	// lines that widen and the two that fill say the same thing twice and cannot drift.
	seats := qv.in.seats
	vecPicks, err := cvec.MMR(mmrLambda, seats)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	lexPicks, err := clex.MMR(mmrLambda, seats)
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
