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
// What it does NOT restore is the failure the split was a reaction to. 8cb435c applied
// a VECTOR-SEARCH ADMISSION RULE over a whole search, and a file the index did not yet
// hold stopped being findable. There is no vector rule at this gate at all — not one
// that is skipped on some path, one that does not exist — so there is nothing for a
// well-meaning hand to hoist.
package search

import (
	"errors"
	"fmt"
	"iter"

	"github.com/sopranoworks/shoka/internal/storage/document"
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
	// seats is how many candidates this set may hold. EVERY set has some: there is no
	// value of this that means "unbounded", and nothing in this package opens a set
	// without saying a number.
	//
	// It is the SET's and not the field's because a search has three bounds in it and
	// they bound different things: the pool a fusion needs (candidateSeats, the two
	// ranked derivations), the answer's substring half (phraseSeats), and the answer
	// itself (answerSeats, what C.Then opens). A single number on the field could
	// express one of those, never three.
	//
	// Only this package opens a set (Q.candidates is unexported), so this is not a
	// dial a caller reaches: it is which of the three bounds the derivation that
	// opened the set is under.
	seats int
}

// candidates opens an empty set belonging to this question's field, holding at most
// `seats` candidates. It is unexported and is the only way a C comes to exist with a
// field in it.
//
// A seat count of zero or less is not "unbounded": there is no unbounded set, and the
// gate reads this number for every admission. The three numbers a derivation may open
// with are candidateSeats, phraseSeats and answerSeats, and each says where it is
// written.
func (q Q) candidates(seats int) C { return C{q: q, seats: seats} }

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
// Because a retrieval that forgot it would otherwise widen what is held. Q.Seats is
// read by the retrievals so they can bound their own work, and this is what makes that
// an optimisation rather than the mechanism: a corpus that returned its whole term
// table would find the extra rows refused here, one per call, with the reason.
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
	if len(c.items) >= c.seats {
		return fmt.Errorf("%w: %d taken, %q not held", ErrNoSeat, c.seats, chunk.Key())
	}
	if c.seen == nil {
		c.seen = make(map[string]struct{})
	}
	c.seen[chunk.Key()] = struct{}{}
	c.items = append(c.items, Candidate{chunk: chunk, eval: eval})
	return nil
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
	out := C{q: c.q, seats: c.seats}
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
// `answerSeats`, which is every seat the two sides could bring: the substring
// derivation's, plus the fused ranking's two halves'. So the merge never refuses a
// candidate either side held — the arithmetic says it cannot — and it is still a bounded
// set, which is the property that matters: nothing in this path holds a number of
// documents that follows the corpus.
//
// # Neither side is changed
//
// Both are read and a third set is opened, so a set that is combined is the same set
// afterwards. What comes back holds the receiver's order first, which is what makes
// the ranking's order the answer's order without anything re-sorting it.
func (c C) Then(b C) (C, error) {
	if !c.sameField(b) {
		return C{}, fmt.Errorf("%w: %q and %q", ErrDifferentField, c.q.in.phrase, b.q.in.phrase)
	}
	out := c.q.candidates(answerSeats)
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
	return c.q.in.id != (Identity{}) && c.q.in.id == b.q.in.id && c.q.in.phrase == b.q.in.phrase
}
