// Package search holds the path a question takes: the field it opens, the question
// itself, and the candidates it selects within that field.
//
// # The order things happen in
//
//	a question is raised   →   the question opens its field   →   the question,
//	                                                              within that field,
//	                                                              selects and makes
//	                                                              the candidates
//
// The door receives a request and raises Q; that is all the door does. CTX — spelled
// `field` here, because an unexported type is one no other package can name, let alone
// construct — is not an input struct handed to the question. It is what the question
// opens, and it is what tells one question's world from another's. C belongs to that
// field: candidates of two different fields are not comparable and never meet, which
// is a rule this package enforces rather than states (see C.RRF).
//
// # The question judges
//
// Whether a document answers Q is Q's judgement, made within CTX. A document does not
// announce that it matches. BM25 and the cosine are instruments the judgement uses
// inside; they are not properties a candidate carries, and they are not two scales to
// reconcile. There is one scale — the question's — and a candidate holds one chunk and
// one evaluation.
//
// Adding a retrieval therefore changes nothing about a candidate's declaration. A
// retrieval hands the gate a position and a number (Retrieved); the gate makes the
// candidate. There is no field to add, no name to record, and no second number to
// find room for.
//
// # Why there is one candidate set and not two
//
// There were two: LexicalSearchCandidates, promising nothing about vectors, and
// VectorSearchCandidates, guaranteeing every member carried one, with
// FromLexicalSearchCandidates the single crossing between them. The split existed
// because MMR's redundancy term is a cosine, and a set whose members might have no
// vector could not be handed to it.
//
// That reason belongs to MMR and not to the set. A cosine is needed exactly where one
// is computed, which is one loop inside one method, and that method can require what
// it needs at the moment it needs it (see MMR). Everything else in the path — the
// gate, the fusion, the reranker — reads positions, keys and one number, and none of
// them has ever had a use for a vector.
//
// What the split cost was the property this change exists to restore: the two
// derivations returned two different types, so their outputs had to be CONVERTED
// before they could be fused, and the conversion was performed by the caller, from
// material the caller had accumulated on the side. One set, one gate, and both
// derivations return the same C.
//
// What it does NOT restore is the failure the split was a reaction to. e18b6d7 applied
// a VECTOR-SEARCH ADMISSION RULE over a whole search, and a file the index did not yet
// hold stopped being findable. There is no vector rule at this gate at all — not one
// that is skipped on some path, one that does not exist — so there is nothing for a
// well-meaning hand to hoist.
package search

import (
	"errors"
	"fmt"
	"iter"

	"github.com/sopranoworks/shoka/pkg/document"
)

// ErrDuplicateKey is a key already in the set. Keys ARE unique here — that is the
// contract, decided rather than inherited: a ranking is over distinct documents, RRF
// gives a key one rank per input, and a key present twice would be ranked twice and
// would occupy two positions no other material could reach, which is the exact
// failure MMR exists to resolve.
var ErrDuplicateKey = errors.New("search: candidate's key is already in the set")

// ErrNoSeat is the seat limit, reached. It is not a malfunction and it is not a
// rejection of the candidate: the field has as many seats as it has, the retrieval
// offered more than that, and the ones past the limit are not held.
//
// It is an error rather than a silent stop because the alternative is a derivation
// that cannot tell "the retrieval was exhausted" from "the seats were", and those are
// different facts about a search.
var ErrNoSeat = errors.New("search: the field's seats are taken")

// ErrDifferentField is a candidate, or a set of them, meeting one from another
// question. Candidates belong to the field their question opened; two fusions of two
// different searches have no meaning, and this is where that stops being a rule
// somebody has to keep.
var ErrDifferentField = errors.New("search: candidates belong to different fields")

// Candidate is one entry: the chunk it refers to — which document, and which part of
// it — and the one evaluation that ranks it.
//
// # Exported type, unexported fields
//
// The type is exported because a caller outside this package has to be able to name
// what it is holding when it walks a C. Every FIELD stays unexported, so what it can
// hold is only what this package produced. `search.Candidate{}` written elsewhere is
// the zero value, which names no document, and the gate refuses it — there is no
// exported way to fill one in, which is what keeps an exported type from being a way
// in.
//
// # One evaluation
//
// Not a cosine beside a BM25 score beside a fused rank. One number, on the question's
// scale at the stage that produced it, and the arithmetic that combines two rankings
// (RRF) reads POSITIONS rather than values precisely so that no stage ever has to
// reconcile two scales. A candidate that carried two numbers would be a candidate
// whose declaration grew with every retrieval added, which is the shape this package
// was reorganised to remove.
//
// # What it refers to
//
// A candidate that could not say which document and which part of it it refers to
// would not be a candidate: nothing downstream could fetch its text or say what it had
// ranked. So it holds a document.Chunk — the position, and the part when a partition
// was in hand — it is not optional, and it is the identity: Key is the chunk's path.
type Candidate struct {
	// chunk is which document this candidate refers to, which part of it, and the
	// vector that part embedded to when a retrieval that measures vectors produced
	// it. It is also the candidate's identity: Key is the chunk's path, and the
	// ranking's uniqueness is over files.
	chunk document.Chunk
	// eval is the one number that ranks this candidate, on the scale of whatever
	// produced it: BM25 for a term retrieval, a cosine for the meaning retrieval,
	// the fused reciprocal-rank score after RRF.
	eval float64
}

// Chunk is which document this candidate refers to and which part of it. There is no
// second accessor for the file alone: the chunk answers that (Chunk.File), and a
// candidate-level shortcut would be a second spelling of one fact.
func (c Candidate) Chunk() document.Chunk { return c.chunk }

// Key is the candidate's identity in a ranking, which is its file's path. It is
// derived rather than stored: a key beside the chunk that names the file would be the
// same fact written twice, and two places for one fact is two places to disagree.
func (c Candidate) Key() string { return c.chunk.Key() }

// Evaluation is the one number that ranks this candidate.
//
// It stays exported, and the reason changed. The ANSWER no longer reads it — a row's
// two numbers are what the term retrieval and the meaning retrieval measured, asked of
// them — so no production caller outside this package reads a candidate's evaluation at
// all. What reads it is the tests, in internal/storage, asserting which candidates a
// derivation seated and with what; that is a fact about a ranking and there is nothing
// else to ask.
//
// A package boundary does not stop a caller reading every candidate's evaluation and
// sorting its own slice by it. Nothing in this repository does, the order a C is in is
// the ranking, and this is stated plainly rather than defended by a test that scans for
// a name.
func (c Candidate) Evaluation() float64 { return c.eval }

// C is the candidates a question selected within its field.
//
// # The zero value is not usable
//
// It carries no field, so it has no seats, no corpus and no question. The gate refuses
// on it (ErrNoCorpus), and there is no exported way to add to one — admit is
// unexported and is the only append. A C obtained from a derivation is the only C that
// holds anything.
//
// # Nothing trims, sorts or re-ranks it from outside
//
// There is no exported method that removes a candidate, replaces the order, or hands
// out the interior slice. All yields candidates one at a time and Keys builds a fresh
// slice, so what a caller can do with either is build something of its own — not
// change this. A caller that wants fewer candidates asks for fewer: the seat count is
// the field's, fixed when the question was raised.
type C struct {
	// q is the field these candidates belong to. It is the first thing the gate
	// checks and the thing that makes two searches' candidates refuse to meet.
	q Q
	// seen carries the uniqueness contract. A map rather than a scan because
	// admission runs once per candidate per stage and the set is re-emitted by
	// every stage.
	seen map[string]struct{}
	// items is the ranking, in admission order. That order IS the order: nothing
	// here sorts, because the retrieval's order is a decision the gate must not
	// overwrite — see MMR for what that buys at lambda = 1.
	items []Candidate
	// keep is what this set does when a candidate arrives and every seat is taken.
	// See keepArrival and keepBest — it is the "something new" score-ordered
	// selection needed, and it is here, in the SET, rather than in a retrieval.
	keep keepRule
	// cut records that the set was OFFERED more than it could hold. It is not a
	// fault and it is not a count: a count of what was passed over is a walk of
	// everything the seats exist to avoid walking, so what is recorded is the one
	// bit that can be recorded for free.
	//
	// It means the same thing wherever it is written: a candidate ranked outside this
	// set and did not get a seat, so there was more and narrowing the question brings
	// it within reach. That is as true of a ranked half — a cosine ranking with seats,
	// a term ranking with seats — as it is of the substring walk, and every one of
	// them reaches the answer (C.RRF, C.Then). It is the difference between an answer
	// that is complete and an answer that stopped; C.Cut is where it is read, and the
	// door carries it out.
	cut bool
	// bound is what this set's seats BOUND: the pool a fusion needs to see, or the
	// answer's own readable size. It is what decides whether filling them is worth
	// reporting — see Cut and Then.
	bound seating
	// combined says ranked was written. The zero value of ranked is a real answer (a
	// ranking that placed nothing, followed by substring matches), so it cannot double
	// as "unset" — the same discriminant-with-one-writer shape document.FileRef.dated
	// and document.Part.known have. It sits here, beside the other one-byte members,
	// so the three of them share a word rather than each claiming one.
	combined bool
	// ranked is how many of the LEADING candidates a RANKING placed, and it is
	// meaningful only when combined is true.
	//
	// Every set this package opens IS a ranking: its order is the order the retrieval
	// or the fusion put it in, so every candidate in it was ranked. Then is the one
	// place that stops being true — what it returns is a ranking followed by the
	// documents only the other side found — and it is the one place this is written.
	ranked int
	// promoted is which candidates the JUDGE put where they are, by key.
	//
	// It is written in exactly one place — C.rerank, where the promotion happens — and
	// read in exactly one — C.reading, where a rule must not spend a place the judge
	// won. Nothing exported returns it, nothing serialises it and no consumer can ask:
	// "the judge moved me" is not a thing a row carries, which is precisely why the
	// decision that needs it had to come inside.
	//
	// A nil map is a set nothing reranked, and reads from one answer false, so every
	// path with no judge behaves exactly as it did before one existed.
	promoted map[string]bool
	// cov is which of the question's terms the corpus holds at all, as the TERM
	// retrieval reported it when this set — or the set this one was derived from —
	// pulled that retrieval.
	//
	// It is on the SET and not on the field because it is a fact about a derivation
	// having RUN. A field is open before anything is retrieved, so a coverage held
	// there would be answerable for a search whose term half never ran, and "no term
	// half" and "no term of yours is in this corpus" are the two things
	// Coverage.Known exists to keep apart (the librarian's refusal that read it was
	// removed with the composing loop). Nothing else in this package reads it: it is carried, and
	// MakeResult reports it.
	cov Coverage
	// seats is how many candidates this set may hold, and zero or less is NO BOUND.
	//
	// It is the SET's and not the field's because the sets a search opens are under
	// different bounds: the answer's substring half (PhraseSeats), the answer itself
	// (C.answerSeats, what C.Then opens), and the two ranked halves, which are opened
	// at twice what the answer offers.
	//
	// # Why a ranked half is opened at a width at all
	//
	// Because MMR must have something to decline. `Truncate(MMR(Cvec), limit)` writes
	// the truncation outside the selection, so the expression does not say how wide
	// `Cvec` is — and unbounded is a width, not the absence of one. It is the width at
	// which a half's work follows the CORPUS: a query on a common word makes every
	// document carrying it a candidate, each measured against every selected one.
	//
	// Twice what the answer offers is the width the halves carried before f34d796, and
	// what the doubling has been for since d3e2213: MMR selects half of what it is
	// shown, so at 1× it would permute and at 2× it declines. Only this package opens a
	// set (Q.candidates is unexported), so this is not a dial a caller reaches.
	seats int
}

// seating is what a set's seats bound, and there are two kinds of bound in this path.
//
// It is not a second seat count; it says what a set's count is a count OF. What it is no
// longer is an input to any decision. It used to be the one thing that made C.Cut
// readable — a pool that filled was held to mean nothing to a reader, and only a bound on
// the ANSWER produced the mark — and that reading was wrong: being offered more than the
// seats hold means the same thing wherever the seats are, so the mark now travels from
// every side (C.RRF, C.Then). Nothing reads this discriminant today. It is left in place
// rather than removed here, because removing it is a change this correction does not
// need; that it now has no reader is recorded in the report.
type seating uint8

const (
	// aPool is what a fusion SEES — the two ranked derivations. Under the expression
	// these sets carry no seat count at all in the caller-unbounded case, so nothing
	// reaches a bound; where a width is given, reaching it means a candidate ranked
	// outside the half and did not get a seat, which is exactly the fact `truncated`
	// carries.
	aPool seating = iota
	// theAnswer is the bound on what a reader may be SHOWN — PhraseSeats for the
	// substring derivation, answerSeats for the merged set. Reaching it means
	// documents that would have been in the answer are not, which is the same fact
	// under the other name.
	theAnswer
)

// keepRule is what a set does when a candidate arrives and every seat is taken. It is
// a property of the SET, chosen where the set is opened, because which one is right
// depends on what the retrieval feeding it guarantees.
type keepRule uint8

const (
	// keepArrival holds the first `seats` offered and refuses the rest. It is right
	// for a retrieval whose ORDER is already the ranking — the cosine scan, which has
	// no first element until every part is scored, and the substring walk, whose
	// instrument has one value on it so walk order is the only order there is.
	keepArrival keepRule = iota
	// keepBest holds the `seats` highest-ranked of everything offered, whenever it is
	// offered. It is right for a retrieval that guarantees an order which is NOT the
	// ranking — the term stream, which arrives most-informative-term first and, within
	// a term, newest first.
	//
	// It is what makes BM25 decide the seats again. Under keepArrival a document
	// carrying every query term but sitting behind thirty newer documents carrying one
	// of them never reached the gate at all, so adding a term could not raise its rank
	// — and narrowing a broad search by adding words, which is the move a reader makes
	// when an answer is too large, did not work.
	//
	// It is the SET that knows this and not the retrieval: nothing here is a seat count
	// the source can read, and a source is still never told how many are wanted. What
	// changes is only what happens at the gate when they run out.
	keepBest
)

// candidates opens an empty set belonging to this question's field, holding at most
// `seats` candidates, in ARRIVAL order. It is unexported and is the only way a C comes
// to exist with a field in it.
//
// A seat count of zero or less is NO BOUND — a set the gate admits everything into. It
// is what the two ranked halves open at, because the expression bounds them by the cut
// that follows them and not by a width in front of them. The two numbers a derivation
// still opens with are PhraseSeats and Q.answerSeats, and both bound an ANSWER.
func (q Q) candidates(seats int, bound seating) C { return C{q: q, seats: seats, bound: bound} }

// best opens an empty set that keeps the `seats` highest-ranked candidates offered to
// it, rather than the first `seats` offered. See keepBest.
func (q Q) best(seats int, bound seating) C {
	return C{q: q, seats: seats, bound: bound, keep: keepBest}
}

// ranksAbove reports whether a candidate evaluated at `eval`, referring to `chunk`,
// outranks the candidate `other` — the whole of the order a keepBest set holds.
//
//	the evaluation, descending          — the SCORE decides
//	then the corpus's own order, newest — the date breaks a tie, and only a tie
//	then the key, ascending             — so the result is total and reproducible
//
// # The score first, and the date only where the score cannot separate
//
// BM25 states how a document carries the query's terms, and that is an ordering; it
// ceases to order only where two documents score the same. The date is the decider a
// reader can NAME for that case — "the newest of the ones that carry it alike" — where
// the alternative is "the one whose path sorts first", which is not.
//
// # What "newest" means is the corpus's, not this package's
//
// It is asked, through the port, of the thing that holds the rule (Corpus.Compare). This
// package does not know that a document has a name, that a name may carry a date, that a
// commit lands, or which of those answers first — and it must not, because it is the same
// rule the postings' ordering key is written from, and a second statement of it here is a
// second thing to keep in step. It used to read the filename date directly, which made
// the tie-break and the postings' order two rules that had to be explained to each other;
// there is nothing to explain now.
//
// The key finishes it. A pair the corpus cannot separate still has to come out in the same
// order twice, and the key is the one thing every candidate has that no two share.
//
// It compares a candidate's parts rather than a candidate, so the gate can ask the
// question before it has built anything — building is the gate's last act, once the
// answer is yes.
func (c *C) ranksAbove(eval float64, chunk document.Chunk, other Candidate) bool {
	if eval != other.eval {
		return eval > other.eval
	}
	if c.q.in.corpus != nil {
		if cmp := c.q.in.corpus.Compare(chunk.File(), other.chunk.File()); cmp != 0 {
			return cmp < 0
		}
	}
	return chunk.Key() < other.Key()
}

// admit is THE gate, and it decides.
//
// Everything that governs whether a document is held is here and is here only: the
// field it must belong to, that it names a document at all, that its key appears once,
// that there is a seat for it, and the evaluation it is held with. There is no second
// admission, no pre-filter that runs before it and no trim that runs after it — a
// derivation that wants a narrower set asks for fewer seats, and the seats are the
// field's.
//
// # The evaluation is the gate's
//
// It is taken here and nowhere else, which is what makes "a candidate holds one
// evaluation" true by construction rather than by convention: there is no exported
// way to build a Candidate and no unexported one either, so every candidate in every
// set in this package was evaluated at this line.
//
// # Why the seat limit is here and not in the retrieval
//
// Because a retrieval that forgot it would otherwise widen what is held. No retrieval is
// told a number — none ever was — and a set under no bound (a ranked half) admits what it
// is offered, because what bounds a ranked half is the cut that follows it.
func (c *C) admit(chunk document.Chunk, eval float64) error {
	if c.q.in.corpus == nil {
		return ErrNoCorpus
	}
	if chunk.Key() == "" {
		return ErrUnnamedChunk
	}
	if _, dup := c.seen[chunk.Key()]; dup {
		return fmt.Errorf("%w: %q", ErrDuplicateKey, chunk.Key())
	}
	if c.seats > 0 && len(c.items) >= c.seats {
		// The seats are taken. What happens next is the SET's rule, and there are two
		// of them — see keepRule. Either way one thing is recorded: more was offered
		// than could be held.
		c.cut = true
		if c.keep != keepBest {
			return fmt.Errorf("%w: %d taken, %q not held", ErrNoSeat, c.seats, chunk.Key())
		}
		if !c.ranksAbove(eval, chunk, c.items[len(c.items)-1]) {
			// Not an error being formatted per document: a keepBest set is offered
			// everything its retrieval can reach and most of it loses, so the ordinary
			// outcome allocates nothing and says only what it is.
			return ErrNoSeat
		}
		dropped := c.items[len(c.items)-1]
		delete(c.seen, dropped.Key())
		c.items = c.items[:len(c.items)-1]
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	c.seen[chunk.Key()] = struct{}{}
	c.items = append(c.items, Candidate{chunk: chunk, eval: eval})
	// An arrival-ordered set is already in its order: the retrieval's order IS the
	// ranking and nothing here may overwrite it. A keepBest set holds its own order, so
	// the newcomer is moved back to where it ranks — an insertion into a slice of at
	// most `seats`, and one comparison in the common case, because a candidate that
	// could not beat the worst never got here.
	if c.keep == keepBest {
		for i := len(c.items) - 1; i > 0; i-- {
			if !c.ranksAbove(c.items[i].eval, c.items[i].chunk, c.items[i-1]) {
				break
			}
			c.items[i], c.items[i-1] = c.items[i-1], c.items[i]
		}
	}
	return nil
}

// Cut reports that this set was offered more candidates than it had seats for.
//
// It is the fact, for the set it is asked of, and it is ONE fact: a ranked half that was
// offered more than it could hold answers true, and so does a substring walk that stopped
// short. Both mean a candidate ranked outside and did not get a seat, and both reach the
// answer (C.RRF, C.Then). What answers false is a set nothing was refused by — including
// a set whose seats are exactly full, because the mark is written where an arrival finds
// them taken and not where the last one that fits sits down.
//
// It is EXPORTED because an answer that stopped short must say so, or a reader cannot
// tell a complete answer of PhraseSeats matches from a corpus with thousands more. What
// it is not is a count — see C.cut.
func (c C) Cut() bool { return c.cut }

// place is one candidate as the ORDERING sees it.
//
// Every field is a fact about the CANDIDATE — where the set holds it, whether a ranking
// placed it, what the instruments measured for it, which retrieval found it. Nothing here
// is a row's: no snippet, no matched span, no chunk position, no provenance string. That
// is the whole reason the ordering can run over the whole population while a row is still
// made only for a candidate the answer offers, and it is the answer to "does the ordering
// need anything a candidate does not hold" — it does not.
type place struct {
	// key is the document's path. It is the middle tier's ordering key and nothing
	// else's.
	key string
	// ranked is whether a RANKING placed this candidate — whether it sits inside the
	// set's ranked prefix (C.rankedLen). It is settled over the whole set, so it is
	// the same fact whatever the caller's limit is.
	ranked bool
	// exempt is whether the substring walk found the document. Such a candidate is
	// offered whatever the limit is (docs/contracts/mcp-v1.md#clause-search-superset).
	exempt bool
	// scored is whether ANY instrument measured a number for the document. It is what
	// separates the two outer tiers: a candidate nothing measured is present, last, and
	// never sorted against a number it does not have.
	//
	// WHICH instrument, and what it measured, are not here and no longer can be. The
	// ordering compares positions and names only (orderByRanking), so a place carrying a
	// score would be carrying a number nothing reads — and the one thing that ever read
	// one was the cosine re-sort that discarded the ranking.
	scored bool
}

// places is every candidate of this set, as the ordering sees it. The WHOLE set: the
// switch below, the tier a candidate falls in and the comparator within a tier are all
// judgements about the search, and a judgement made over a survivor list is a judgement
// made on part of its own evidence.
//
// # Every candidate is placed; not every instrument is asked
//
// Two of the four questions are free — what the meaning retrieval returned and what the
// substring walk found are what those retrievals REMEMBER, a map lookup each. The other
// two are reads: the term instrument takes a posting lookup for a path, and a document's
// cosine, where no retrieval returned one, takes a read of its stored parts.
//
// So the reads are taken only where they can still change something. All a place holds
// is whether ANY instrument measured a number, so the first instrument that answers
// settles it and the rest are not asked. A candidate the meaning retrieval returned is
// scored before any read is taken; only a candidate neither free question placed reaches
// the term lookup, and only one that lookup did not place reaches the parts read.
//
// This is not the limit narrowing the evidence and it is not evidence narrowing itself.
// Every candidate is placed, by enough of what places it to settle its tier, and the tier
// is the whole of what the ordering asks a place for.
func (c C) places() []place {
	corpus := c.q.in.corpus
	ranking := c.rankedLen()
	ps := make([]place, len(c.items))
	for i, cd := range c.items {
		key := cd.Key()
		p := place{key: key, ranked: i < ranking}
		// The two free ones: what the retrievals remember, a map each and no read.
		_, p.scored = corpus.RetrievedByMeaning(key)
		_, p.exempt = corpus.RetrievedByPhrase(key)
		if !p.scored {
			if _, measured := corpus.RetrievedByTerms(key); measured {
				p.scored = true
			} else if p.exempt || cd.chunk.Resolved() {
				if _, measured := corpus.BestPart(c.q, key); measured {
					p.scored = true
				}
			}
		}
		ps[i] = p
	}
	return ps
}

// arranged is the answer's candidates: every one of this set's, in the order the answer
// offers them, with the ones past the caller's limit left out.
//
// # The limit is the LAST step
//
// The ordering runs first and over everything (C.places, orderByRanking); this walks what
// it produced and stops taking additions once there are `limit` of them. A cut removes
// what an answer offers — it does not change what the answer's ordering is a ranking OF —
// so nothing the ordering decided was decided on a population this had already shaped.
// The arrangement before it ran the other way round, and the ordering's switch changed
// meaning as a result (see TestTheOrderingsSwitchIsSettledByEveryCandidate).
//
// # `limit` is not a seat count and nothing here is one
//
// `limit` is the caller's number and it is the ANSWER's: how many documents the reader is
// offered that the substring walk did not find. The three seat counts bound what a SET
// holds and are fixed where the set is opened, so no set is ever opened with a number a
// request supplied. This runs after every set is closed and it only removes.
//
// # It returns candidates and not a set, and that is the point
//
// Nothing here opens a set, re-emits one or admits anything: the answer is about to be
// made from these candidates and then they are gone. A set built here would be a second
// installation of an order and a membership, which is precisely what the entry rule's
// reEmitters allowlist exists to keep to the three stages that reorder (C.MMR, C.RRF,
// C.rerank).
//
// # The exemption is a rule about what is RECEIVED
//
// A document the substring walk found is offered whatever the limit is
// (docs/contracts/mcp-v1.md#clause-search-superset), so hybrid recall is a strict superset of exact
// recall. That is written here, where the answer decides what it holds, rather than as a
// condition inside a loop that builds every row and then removes some of them.
//
// # One place of the limit is reserved, and it is a cut and not a sort
//
// The last of the `limit` places goes to the newest document when the newest is outside
// what fits (see keptAdditions). It changes WHAT is kept and never the order of what is
// kept: a document held by the reservation appears where the ordering put it. The rule
// was a consumer's until this change, applied to the answer after the answer had been
// handed over — see keptAdditions for what it is and why it belongs here.
//
// # And the last return value is the whole of the reporting
//
// A shortfall here is the same fact `cut` carries at the gate: something ranked outside
// what the answer offers and is not in it. The two sources stay separate until MakeResult
// adds them, and they are genuinely two — the seats a derivation was offered more than it
// could hold, and the limit this caller asked for — so an answer can stop for either
// reason and says so for both. What is NOT a shortfall is a set whose seats merely
// filled: filling removes nothing from an answer, and the gate writes its mark on the
// arrival that finds them taken rather than on the last one that fits.
func (c C) arranged(limit int) ([]Candidate, bool) {
	if limit <= 0 {
		limit = DefaultAdditions
	}
	ps := c.places()
	order := orderByRanking(ps)

	// Whether there is anything to do, decided before anything is allocated. If the
	// ordering placed every candidate where the set already held it and the additions
	// fit, the answer's candidates ARE the set's, and building a second slice would be
	// a copy of the whole set made to hand back the order it already had. That is every
	// mode:"exact" answer — a substring walk retrieves one way, so nothing is scored,
	// nothing sorts and every candidate is exempt — and 455d36c measured what such a
	// copy costs on exactly that path.
	bounded := c.q.in.answerBound
	moved, additions := false, 0
	for at, i := range order {
		if i != at {
			moved = true
		}
		if bounded || !ps[i].exempt {
			additions++
		}
	}
	if !moved && additions <= limit {
		return c.items, false
	}

	kept := c.keptAdditions(order, ps, limit)
	held := make([]Candidate, 0, len(order))
	past := false
	for at, i := range order {
		if (bounded || !ps[i].exempt) && !kept[at] {
			// Not a fault and not a stop: the walk continues because a substring
			// match may sit behind this one, and one of those is never left out.
			past = true
			continue
		}
		held = append(held, c.items[i])
	}
	return held, past
}

// keptAdditions is which of the ordering's positions the answer has room for: every one
// of them when they fit, and otherwise the first `limit` — except that the LAST of those
// places is the newest document's.
//
// WHICH positions are counted depends on what the caller's number bounds. For the
// search_files tool it is the additions: a substring match is offered whatever the limit
// is. For a caller that asked BoundingTheAnswer it is every row, because that caller's
// bound is the size of the result it returns (ask_the_librarian's passages) and a row is
// not smaller for having been found by the walk. Either way this function's rule is one rule.
//
// # The reservation, and why it is here
//
// A cut takes the tail, and the newest document in a corpus is routinely in the tail: a
// report filed today that reverses one filed last month shares few of the older
// document's terms and is not what an embedder scores closest to a question phrased in
// the old document's language. Cutting it drops the correction and keeps what it
// corrected, and the symptom is a confidently stale answer — which is what the
// temporal-same-day gate exists to catch.
//
// So one place of the `limit` is the newest document's, and the guarantee is bounded to
// exactly that: at most one addition is displaced, and it is the one at the last place,
// which is the least of what the ordering had to offer. Nothing else moves, and a
// document promoted here appears at ITS OWN place in the order rather than at the end —
// this decides what is kept, never in what order.
//
// It used to be pkg/librarian's TruncatePreservingRecency, applied by two consumers of
// the answer AFTER the path had handed the answer over — a decision about which documents
// an answer offers, taken outside the derivation that decided the rest of them. It is one
// rule with one caller now, and it is a cut with a reservation rather than a substitution
// performed on somebody else's list.
//
// # Newest by WHAT
//
// By the corpus's own order over two documents (Corpus.Compare) — this package does not
// know that a document has a name, that a name may carry a date, or that a commit lands.
// The librarian's version asked whether a hit had a date LABEL and skipped it when it did
// not, because it had no order for an undated hit. Here every document has one: a
// document the record cannot place is the corpus's unlanded position, which is the newest
// there is, and it is the honest answer for a document written moments ago whose commit
// has not landed. So the filter has no counterpart inside and the guarantee widens from
// "the newest DATED document" to "the newest document", which is the rule it was always
// reaching for.
func (c C) keptAdditions(order []int, ps []place, limit int) map[int]bool {
	// Positions IN THE ORDERING, not indices into the set: what a place is being kept
	// for is where the ordering put it.
	bounded := c.q.in.answerBound
	adds := make([]int, 0, len(order))
	for at, i := range order {
		if bounded || !ps[i].exempt {
			adds = append(adds, at)
		}
	}
	kept := make(map[int]bool, len(adds))
	if len(adds) <= limit {
		for _, at := range adds {
			kept[at] = true
		}
		return kept
	}
	for _, at := range adds[:limit-1] {
		kept[at] = true
	}
	last := limit - 1
	if n := c.newest(order, adds); n >= limit-1 {
		last = n
	}
	kept[adds[last]] = true
	return kept
}

// newest is which of these additions the corpus's order puts first, as an index into
// `adds`. It is a linear scan of one comparison each, taken only where the answer has
// less room than it has additions.
//
// A corpus that cannot separate two documents answers 0 for the pair, and the earlier one
// in the ordering wins: strict >, so a tie keeps the ranking's decision rather than making
// a second one.
func (c C) newest(order []int, adds []int) int {
	if c.q.in.corpus == nil || len(adds) == 0 {
		return -1
	}
	best := 0
	for k := 1; k < len(adds); k++ {
		a := c.items[order[adds[k]]].chunk.File()
		b := c.items[order[adds[best]]].chunk.File()
		if c.q.in.corpus.Compare(a, b) < 0 {
			best = k
		}
	}
	return best
}

// rankedLen is how many of the leading candidates a RANKING placed — the prefix an answer
// orders by rank rather than by path (see orderByRanking).
//
// For every set this package opens it is the whole set, because a set's order IS its
// ranking. For what Then returns it is the receiver's length, which Then wrote.
func (c C) rankedLen() int {
	if c.combined {
		return c.ranked
	}
	return len(c.items)
}

// reEmitted is a set holding candidates this package already admitted, in a new
// order, belonging to the same field. It is where "a derived set shares nothing
// writable" is implemented, once: the items slice and the seen map are new, and only
// the float64 backing arrays inside the chunks' vectors are shared.
//
// It cannot invent a candidate — its elements can only have come out of a set — and
// it re-applies no rule, because every rule was applied when those candidates were
// admitted. It is unexported and its parameter type cannot be named outside this
// package.
func (c C) reEmitted(items []Candidate) C {
	out := C{q: c.q, seats: c.seats, keep: c.keep, cut: c.cut,
		bound: c.bound, ranked: c.ranked, combined: c.combined, cov: c.cov,
		promoted: c.promoted}
	out.items = make([]Candidate, len(items))
	copy(out.items, items)
	out.seen = make(map[string]struct{}, len(items))
	for _, it := range out.items {
		out.seen[it.Key()] = struct{}{}
	}
	return out
}

// Q is the question these candidates were selected by, and the field they belong to.
// A caller that holds a C can ask it what was asked; it cannot change it.
func (c C) Q() Q { return c.q }

// Len is how many candidates the ranking holds.
func (c C) Len() int { return len(c.items) }

// Keys is the ranking's keys in its own order, which is the ranking. It is a fresh
// slice: the caller may sort it, truncate it or keep it, and the set is unaffected.
func (c C) Keys() []string {
	out := make([]string, 0, len(c.items))
	for _, it := range c.items {
		out = append(out, it.Key())
	}
	return out
}

// All iterates the ranking in its own order.
//
// It exists so a caller can ask the ranking what it holds instead of asking for a list
// of keys and then looking each one up somewhere else. That is what the search used to
// do — Keys() into a position map into a parallel result set — and the candidates now
// carry enough (their file, their part, their evaluation) that the walk answers
// directly.
func (c C) All() iter.Seq[Candidate] {
	return func(yield func(Candidate) bool) {
		for _, it := range c.items {
			if !yield(it) {
				return
			}
		}
	}
}

// Then is this set's candidates, followed by every candidate of b that this set does
// not already hold.
//
// It is how the ANSWER comes to be one set rather than two joined by path. The door
// derives twice — the ranking, and the substring walk the contract will not let it
// bound — and the answer is every document either one holds; the door used to walk one
// list, build a map of its paths, walk the other and look each path up in that map,
// which is the join this removes.
//
// # It is the gate that decides, again
//
// Every candidate of b goes through admit, so the duplicate rule IS the dedup, the
// seat rule is this set's, and neither is written twice. A candidate b holds that this
// set already holds is refused as a duplicate and skipped — that is the whole of the
// merge. Nothing else can refuse: both sets came from this package's gate, so their
// chunks name documents and belong to this field, and any other refusal is returned.
//
// # What comes back has seats of its own
//
// `answerSeats` — every seat the two sides could bring: the substring derivation's
// ceiling, plus what the RANKED side actually holds. So the merge never refuses a
// candidate either side held: the arithmetic says it cannot, because neither side can
// bring more than the number it contributes to the sum.
//
// It is the RECEIVER's length and no longer a constant times the caller's limit. That
// changed with the expression: the ranked side is not cut to `limit` before it gets here
// (the answer's own arrangement is where `limit` is applied, C.arranged), so a bound
// written as PhraseSeats + limit would refuse candidates the ranking held. What stays
// true is the property that matters — the ANSWER is a bounded set, and the number
// bounding it is the sum of two sides that are each bounded by something other than the
// corpus.
//
// # Neither side is changed
//
// Both are read and a third set is opened, so a set that is combined is the same set
// afterwards. What comes back holds the receiver's order first, which is what makes
// the ranking's order the answer's order without anything re-sorting it.
// answerSeats is how many candidates the ANSWER's set may hold: the substring
// derivation's whole ceiling, plus everything this — the ranked side — holds. See Then.
func (c C) answerSeats() int { return PhraseSeats + c.Len() }

func (c C) Then(b C) (C, error) {
	if !c.sameField(b) {
		return C{}, fmt.Errorf("%w: %q and %q", ErrDifferentField, c.q.in.phrase, b.q.in.phrase)
	}
	out := c.q.candidates(c.answerSeats(), theAnswer)
	// The answer inherits what EITHER side was cut by, whatever that side's seats
	// bound. answerSeats is the sum of both sides', so this set refuses nothing either
	// of them held and can never set the mark itself; what it carries is the fact that
	// a candidate ranked outside a derivation and did not get a seat, which is the same
	// fact whether the seats bounded a pool or the answer.
	//
	// This line used to read the mark only from a side bounding theAnswer, and the
	// comment beside it argued that a ranked half filling its POOL is not a reader's
	// business. Two things were conflated there. Filling seats is indeed not the mark —
	// and it never was, because the gate writes the mark on an ARRIVAL that finds them
	// taken (C.admit), not on the last one that fits. Being OFFERED more than the seats
	// hold is the mark, and a reader needs it from a pool exactly as much as from the
	// walk: it is what separates "the answer holds every match there is" from "the
	// answer holds what fitted".
	out.cut = c.cut || b.cut
	// The receiver's candidates come first and every one of them is admitted (the
	// merged set's seats are the sum), so the ranking is exactly this long. This is
	// the one place a set holds candidates from more than one derivation, and the one
	// place that length is written.
	out.ranked, out.combined = len(c.items), true
	// The coverage of a merged set is whichever side MEASURED one. Only the term
	// retrieval measures it, only one side of this merge ever ran one, and a side
	// that ran none reports Known=false — so there is no case where two measurements
	// meet and none where a measurement is dropped.
	out.cov = c.cov.or(b.cov)
	// And which of them the judge promoted, which is the RANKING's fact: the receiver
	// is the ranked side and the other side is a substring walk nothing judged, so
	// there is one answer here and no pair to reconcile.
	out.promoted = c.promoted
	take := func(items []Candidate) error {
		for _, it := range items {
			if err := out.admit(it.chunk, it.eval); err != nil {
				if errors.Is(err, ErrDuplicateKey) {
					continue
				}
				return err
			}
		}
		return nil
	}
	if err := take(c.items); err != nil {
		return C{}, err
	}
	if err := take(b.items); err != nil {
		return C{}, err
	}
	return out, nil
}

// holds reports whether a key is in the ranking, and evaluation is what it was held
// with — 0 for a key the ranking does not hold.
//
// Both are UNEXPORTED, and that is the change. They were exported because the answer
// looked a result row's path up in the term derivation's set to report its score; a row
// is now made from a candidate and the two numbers it reports are asked of the
// retrievals that measured them, so the last path-keyed join into a C is gone and with
// it the only reason either was reachable from outside.
func (c C) holds(key string) bool {
	_, ok := c.seen[key]
	return ok
}

func (c C) evaluation(key string) float64 {
	for _, it := range c.items {
		if it.Key() == key {
			return it.eval
		}
	}
	return 0
}

// head is the ranking's first n candidates — the truncation MMR needs for its n and
// Rerank needs for its candidate pool. It returns the INTERIOR slice rather than a
// copy: every caller hands the result straight to a re-emission, which copies, none
// retains it, and it is unexported, so the set of callers is this package.
func (c C) head(n int) []Candidate {
	if n > len(c.items) {
		n = len(c.items)
	}
	return c.items[:n]
}

// sameField reports whether two sets belong to one question's field. Two searches'
// candidates have no fusion between them, and this is where that is decided rather
// than assumed.
//
// It compares the field's IDENTITY — which corpus, by name and by resolved directory —
// and the phrase, and it compares no implementation. Two questions of one corpus
// raised through two Corpus values are one field and fuse; two questions of different
// corpora do not, whichever implementation each was raised through. Comparing the port
// value instead answered both of those wrongly, and it made the answer depend on a
// thing outside the field.
//
// A field with no corpus is no field: the zero C has an empty identity, and an empty
// identity is the one thing that never equals another.
func (c C) sameField(b C) bool {
	return c.q.in.id != (Identity{}) && c.q.in.id == b.q.in.id &&
		c.q.in.phrase == b.q.in.phrase && c.q.in.within == b.q.in.within
}

// diversified is this set in MMR order for its first n candidates, followed by everything
// MMR did not select, in the order this set already held them.
//
//	Truncate(MMR(C), n)  ++  (C \ that)
//
// # Why the remainder is kept, and what it costs nothing
//
// Because `Truncate(·, limit)` is not a head of this set. The ANSWER's cut is
// C.arranged, and two rules there reach past the caller's number on purpose: a substring
// match is exempt from `limit` entirely
// (docs/contracts/mcp-v1.md#clause-search-limit), and the recency place (C.reading)
// may promote the newest matching document from ANYWHERE in the ranking — that place
// exists precisely to rescue a document the limit would have truncated away. A half cut
// to `limit` before the answer is arranged removes the material both rules select from,
// and the temporal gates measure exactly that: with the halves cut, the corrective
// document is not in the ranking at all and no rule can reach it.
//
// So what MMR SELECTS is the expression's — n picks out of the 2n the half was opened at,
// and the judge and the reads are bounded by that number, which is where cutting early
// pays (C.rerank, C.located). What MMR did not select is not thrown away; it is ranked
// behind the selection, where the answer's own arrangement can still reach it and a model
// never sees it.
//
// The remainder is therefore n documents wide, not a corpus wide: what the answer can
// reach past its rows is bounded by the same number the rows are.
//
// The cost is MMR's, and it is the selection's and not the remainder's: n rounds over the
// whole receiver, which the half's own bound makes 2n.
func (c C) diversified(lambda float64, n int) (C, error) {
	picks, err := c.MMR(lambda, n)
	if err != nil {
		return C{}, err
	}
	if picks.Len() >= c.Len() {
		return picks, nil
	}
	out := make([]Candidate, 0, c.Len())
	out = append(out, picks.items...)
	for _, it := range c.items {
		if !picks.holds(it.Key()) {
			out = append(out, it)
		}
	}
	return c.reEmitted(out), nil
}
