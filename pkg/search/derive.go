package search

import (
	"context"
	"errors"
	"fmt"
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
//
// # Re-examined 2026-09-04 (open.md H), when the cosine threshold left the product
//
// The question put to it was whether anything about it is a threshold in disguise, and
// whether the measurement above was measuring a cut the seats were already making. From
// the arithmetic: no, and no.
//
// CORRECTED 2026-09-04 (open.md BB), the same day, about the QUESTION rather than the
// answer: it should not have been asked here at all. The band that left the product
// bounds a candidate's similarity TO THE QUESTION; this weight bounds nothing and
// measures a candidate's similarity TO WHAT IS ALREADY SELECTED. Two cosines between two
// different pairs of things, so no answer about one was ever available from the other.
// The paragraphs below are kept because what they establish stands on its own terms —
// what λ decides, that it needs a value, and where the value honestly comes from — and
// because a record that quietly drops the question reads as though it was a good one. C.MMR takes a set of 2n and returns n at every λ in [0, 1]
// (TestMMR_SelectsNAtEveryLambdaAndLambdaDecidesOnlyWhich); nothing is admitted or
// refused by the value, so the seats' cut is the same size whatever it is, and the judge
// sees the same NUMBER of candidates. What λ decides is the composition of that n — which
// near-copies are exchanged for which subject-sharers — and that is what the measurement
// above read off: not how many were cut, but which were exchanged. The measurement was
// therefore not measuring the seats' cut; it was measuring the one thing the seats do
// not decide.
//
// Does the weight still need a value? Yes: the objective is undefined without one, and
// both ends are measured failures (TestTheAnswerIsNotThirtyWaysOfSayingOneThing fails at
// 1.0 and at 0.0). Where can the value honestly come from? The same place the band's
// values come from and for the same reason — a precise optimum is workload-dependent
// (the 2026-08-23 survey: every generated shape weakly preferred [0.3, 0.5], test_data
// preferred the relevance end, and 0.7 sits on the plateau every measured workload
// tolerates), so knowing the right value would be knowing the workload. 0.7 is kept as a
// COARSE POSITION on that plateau — decline near-copies, keep subject-sharers — and not
// as a calibration to an embedder: the redundancy it declines is a cosine between two
// candidates, which is comparable across embedders by the same argument that retired the
// floor. It is not registered to the embedder role, because it is not a property of one.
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
func (q Q) ToClex() (C, error) {
	// The half's width, from the one number a caller gives: twice what the answer
	// offers, which is the same opening the fusion gives its halves. The doubling is
	// what MMR is selected OUT OF on the other route, and on this one it is the
	// material the answer's own arrangement reaches into — the recency place, which
	// promotes the newest match from behind the rows.
	n := additions(q.in.limit)
	all, err := q.toClex(2*n, aPool)
	if err != nil {
		return all, err
	}
	// The words, for the rows the answer offers. The set holds twice that — the
	// answer's own arrangement reaches past `limit` for a substring match and for the
	// recency place — but only what a reader is going to be shown is READ here; a row
	// made from anything further back reads its words when the row is made.
	return all.located(n)
}

// toClex is ToClex over a stated number of seats.
//
// The number is a parameter because the two callers name the same width from different
// places, and neither may name it for the other: called on its own — the degrade, where
// the question could not embed — this set is the ANSWER's ranked material; inside ToCvec
// it is `Clex` of the expression, which MMR selects out of.
//
// Both pass twice what the answer offers. What the doubling is FOR differs by route and
// the arithmetic does not: on the fused route MMR selects half of what it is shown, and
// on the degrade route the second half is what the answer's arrangement can still reach.
//
// The bound travels with the number for the same reason the number is a parameter: what
// reaching the end of this set MEANS to a reader is not the same in the two.
func (q Q) toClex(seats int, bound seating) (C, error) {
	c := q.best(seats, bound)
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
	return c, nil
}

// measured is this set with every candidate pointing at the part of its document that
// answers the question — the part, and the vector it was measured by, and NOT its words.
//
// # It is the half of `located` that costs nothing
//
// A term candidate arrives naming a document and no position (Corpus.Terms scores whole
// documents), and two different things used to be attached to it in one step: the part
// its own stored vectors say answers the question, which the corpus reads out of its
// index, and the WORDS at that part, which cost a read of the file. The first is what MMR
// needs — a candidate with no vector is compared at full relevance and is never declined
// for resembling anything, so a vector-blind half is a half MMR only permutes. The second
// is what a ROW and the JUDGE need, and both of those come after the cut.
//
// So the two are separated by what they cost, and each runs where the expression puts it:
// the part before the selection, the words after it (C.located). Both answers come out of
// one read of the path's records, which the corpus memoises, so asking twice decodes once.
//
// A document the corpus can measure nothing for is kept, unchanged, at no position: that
// is what an unbuilt vector index means for a document BM25 ranked, and dropping it here
// would be 8cb435c again.
func (c C) measured() (C, error) {
	if c.q.in.corpus == nil {
		return c, ErrNoCorpus
	}
	// An ARRIVAL set, like C.located's: the candidates are re-admitted in the order
	// this one already holds them, which is the term retrieval's ranking, and nothing
	// here may make a second ordering decision about them.
	out := c.q.candidates(c.seats, c.bound)
	out.cut, out.cov = c.cut, c.cov
	for _, it := range c.items {
		at := it.chunk
		if best, found := c.q.in.corpus.BestPart(c.q, at.Key()); found {
			at = best.At
		}
		if aerr := out.admit(at, it.eval); aerr != nil {
			return C{}, fmt.Errorf("search: term candidate %q: %w", it.Key(), aerr)
		}
	}
	return out, nil
}

// located is this set with its FIRST n candidates carrying the WORDS at the part each
// names, and the rest carrying the part and the vector they were selected by.
//
// # Why it takes a number, and why the number is the answer's
//
// Because reading the words costs a read of the document, and n is how many the answer can
// hold. A candidate past n cannot reach a reader by the ordinary route, so opening its file
// is opening a file for nothing — and the judge, which is shown these words, would be asked
// about it too (C.rerank takes the same n).
//
// It runs after the SELECTION rather than after a cut, over both halves at once, and what
// it costs is a read per row the answer offers rather than a read per candidate a retrieval
// reached. It used to sit inside the term derivation, ahead of MMR and ahead of the fusion,
// where the halves were three times the answer wide and opened at twice that again — and
// beside it the meaning stream read every document it yielded.
//
// # The rest are not left broken
//
// A candidate past n keeps everything except its words, which is what the answer's own
// arrangement may still need: the recency place can promote one of them into a row, and
// that row reads its words where the row is made (C.rows). One read, at the moment
// something is going to be shown.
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
func (c C) located(n int) (C, error) {
	if c.q.in.corpus == nil {
		return c, ErrNoCorpus
	}
	out := c.q.candidates(c.seats, c.bound)
	out.cut, out.cov = c.cut, c.cov
	for i, it := range c.items {
		at := it.chunk
		if i < n {
			located, err := c.q.in.corpus.Locate(c.q, it.chunk)
			if err != nil {
				return C{}, fmt.Errorf("search: candidate %q: %w", it.Key(), err)
			}
			at = located
		}
		if aerr := out.admit(at, it.eval); aerr != nil {
			return C{}, fmt.Errorf("search: candidate %q: %w", it.Key(), aerr)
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
// order is a perfectly good answer, so the outcome is returned beside the set and
// nothing is failed.
//
// What the outcome MEANS is decided in one place, and it is not here: see
// storage.FSGitStorage.noteJudgeOutcome, which is the whole of what any caller does
// with it and which argues why none of it reaches the answer. A second caller of this
// function goes there rather than deciding again.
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

	// What the answer offers, and what a half is opened at: twice that. n is computed
	// once, here, and the two lines that OPEN a half and the two that FILL one read it
	// from the same place, so the doubling cannot drift away from what it is for.
	//
	// A half opened at no width is a half whose work follows the CORPUS: a query on a
	// common word makes every document carrying it a candidate, and every one of them
	// is then measured against every selected one by MMR. The bound is what makes the
	// half's work follow the question's number instead, and it is the shape seats had
	// before c384542 removed it.
	n := additions(qv.in.limit)

	meanings, err := qv.in.corpus.Meanings(ctx, qv)
	if err != nil {
		return C{}, RerankOutcome{}, fmt.Errorf("%w: the meaning retrieval: %w", ErrNotRetrieved, err)
	}
	cvec := qv.candidates(2*n, aPool)
	// The caller's band (Q.AtBand) is not applied here. It bounds the meaning
	// RETRIEVAL's own scan — Corpus.Meanings reads Q.Band exactly as it reads Q.Within,
	// and stops offering before anything is recorded as retrieved — so what arrives
	// here is already what the caller asked for, and a document the band declined is
	// one the retrieval never returned rather than one this loop threw away
	// (2026-09-04, open.md H; the store's scan itself holds no floor any more).
	var failed error
	for at := range meanings {
		// The evaluation is computed here — asked of the chunk, against the question's
		// vector — rather than handed in by the retrieval: a candidate's number is the
		// question's measurement of it, and there is no way to assert one. The chunk
		// answers with the best of its windows and comes back with the window that won
		// as its representative (document.Chunk.Meets); THAT chunk is what is admitted,
		// so the vector MMR will compare it by is the one the question chose. A part with
		// no vector is not a meaning the scan could have returned, and if one arrives it
		// is reported rather than scored.
		met, sim, cerr := at.Meets(qv.Vector())
		if cerr != nil {
			failed = fmt.Errorf("search: meaning candidate %q: %w", at.Key(), cerr)
			break
		}
		if aerr := cvec.admit(met, sim); aerr != nil {
			if errors.Is(aerr, ErrNoSeat) {
				// The half is full, and the retrieval hands its candidates back best
				// first — so nothing further can enter, and the stream is abandoned
				// rather than pulled and refused. This is what a bound MEANS on an
				// arrival-ordered set: a stream that stops, not a population narrowed.
				break
			}
			failed = fmt.Errorf("search: meaning candidate %q: %w", at.Key(), aerr)
			break
		}
	}
	if failed != nil {
		return C{}, RerankOutcome{}, failed
	}

	clex, err := qv.toClex(2*n, aPool)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	// The part each term candidate names, and the vector it was measured by — not its
	// words. MMR is about to measure redundancy between candidates, and a candidate
	// carrying no vector is one it can decline nothing for.
	clex, err = clex.measured()
	if err != nil {
		return C{}, RerankOutcome{}, err
	}

	// MMR SELECTS n out of the 2n each half was opened at — Truncate(MMR(·), limit),
	// and MMR is greedy so truncating its output at n IS selecting n from its input.
	// What each half hands on is that selection followed by what MMR did not select, in
	// the retrieval's own order (C.diversified): the selection is what the judge is
	// shown and what the words are read for, and the remainder is what the ANSWER's own
	// arrangement may still reach. See C.diversified for why it must be able to.
	vecPicks, err := cvec.diversified(mmrLambda, n)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	lexPicks, err := clex.diversified(mmrLambda, n)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	fused, err := vecPicks.RRF(lexPicks)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	// The words, for the n the answer can hold. This is where the READ finally happens:
	// the candidates were retrieved, measured and selected on their vectors, which the
	// index holds, and only now does anything open a file. It used to be one read per
	// candidate a retrieval REACHED, paid twice — once by the meaning stream as it
	// yielded and once by the term half as it located — and at the shipped default that
	// was two hundred and forty reads for an answer of twenty rows.
	//
	// Truncate(RRF(...), limit) — the expression's outermost cut — is NOT a stage here,
	// and that is a statement about the contract rather than about the expression.
	// `limit` does not bound every member of this set: a substring match is exempt from
	// it (docs/contracts/mcp-v1.md#clause-search-limit) and the recency place may
	// promote the newest match from anywhere in the ranking, so the cut is applied where
	// both of those are known and where it always was (C.arranged). What cutting early
	// is FOR — that nothing reach a model, or a file, which the answer cannot hold — is
	// applied here and at the judge's own pool (C.rerank).
	worded, err := fused.located(n)
	if err != nil {
		return C{}, RerankOutcome{}, err
	}
	ranked, outcome := worded.rerank(ctx, qv.in.corpus.Judge())
	return ranked, outcome, nil
}
