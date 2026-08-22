package search

import (
	"errors"
	"fmt"
)

// The question's own errors — the ones raised while the field is being opened,
// before any retrieval has run.
var (
	// ErrNoPhrase is a question with no words. It is what the zero Q is, and it is
	// the first thing Ask refuses: a question that asks nothing opens no field.
	ErrNoPhrase = errors.New("search: the question has no words")
	// ErrNoCorpus is a question raised of nothing. The zero Q carries no corpus, so
	// this is what every derivation on it reports rather than dereferencing nil.
	ErrNoCorpus = errors.New("search: the question was raised of no corpus")
	// ErrSearchIn is a side of a document that does not exist. The contract names
	// three (docs/contracts/mcp-v1.md), and a fourth is a caller error rather than a
	// default to be silently applied.
	ErrSearchIn = errors.New("search: search_in must be filename, content, or both")
)

// SearchIn is which side of a document the question is asked of. It is the
// contract's own vocabulary, as an enumeration rather than a string, so a stage
// downstream cannot be handed a spelling nothing validated.
type SearchIn uint8

const (
	// InFilename asks only the document's name.
	InFilename SearchIn = iota
	// InContent asks only the document's text.
	InContent
	// InBoth asks both, and is the default the door applies for an unset value.
	InBoth
)

// String is the contract's spelling, which is what the walk still switches on and
// what a log line shows.
func (s SearchIn) String() string {
	switch s {
	case InFilename:
		return "filename"
	case InContent:
		return "content"
	default:
		return "both"
	}
}

// parseSearchIn is the one place the request's string becomes the field's value.
// The empty string is the documented default; anything else unrecognised is refused
// rather than defaulted, which is what the door has always done.
func parseSearchIn(s string) (SearchIn, error) {
	switch s {
	case "filename":
		return InFilename, nil
	case "content":
		return InContent, nil
	case "", "both":
		return InBoth, nil
	}
	return InBoth, fmt.Errorf("%w: %q", ErrSearchIn, s)
}

// Mode is which derivation the question will use. It is fixed when the field opens
// because it is a property of the request, not a branch taken later: ModeExact asks
// for the substring walk alone, ModeHybrid for the two derivations.
type Mode uint8

const (
	// ModeExact is the substring walk, unchanged byte for byte since v1.
	ModeExact Mode = iota
	// ModeHybrid is the derivation this package performs.
	ModeHybrid
)

// poolPerRow is how many candidates ONE ranked half seats for each row the answer
// offers. It is a FACTOR and not a seat count, and that is the whole of what changed
// here: a pool is what an answer is selected FROM, so its size follows from the answer's
// size and there is no independent number for it to be.
//
// What stood here was `candidateSeats = 30`, and a field's seats were
// max(limit, candidateSeats) — a given number and a derived one put in the same slot and
// compared. The comparison also made `limit > pool` a case, and it is not one: a pool
// narrower than the answer it feeds has nothing to select from, and the `max` existed
// only because the two were being compared at all.
//
// Three, and the three is the 2026-08-04 measurement read as the ratio it always was.
// The answering document sat at cosine rank 13-29 and BM25 rank 3-5 for the same query,
// against an answer of ten rows: a pool of ten per retrieval admitted it on one axis only
// and threw away the other axis's evidence for it, and thirty per retrieval held both.
// Thirty per ten rows is three per row. So the number the design measured with is
// unchanged for the question it was measured on — a caller that names no limit is offered
// DefaultAdditions rows and still opens each half at thirty — and what changed is that
// thirty is now a consequence rather than a constant standing beside the limit.
//
// It is not a knob. A different factor would be a different reading of that measurement,
// and there is nothing to search for here.
const poolPerRow = 3

// seatsFor is how many candidates ONE ranked half may seat for a question offering
// `limit` rows. It is the derivation, and search.Ask is its only caller: a field's seats
// are decided once, where the field is made, out of the number the caller gave.
//
// # An absent limit is answered here
//
// A caller that names none still gets a pool, and the pool it gets is the one its answer
// implies: an unbounded caller is offered DefaultAdditions rows (C.arranged), so that is
// the number the derivation is applied to. The alternative — a floor that happens to sit
// near it — is the comparison this replaced, and it would put the default back in two
// places that could drift.
func seatsFor(limit int) int {
	if limit <= 0 {
		limit = DefaultAdditions
	}
	return poolPerRow * limit
}

// PhraseSeats is how many candidates the SUBSTRING derivation may seat, and it is a
// different kind of number from a ranked half's seats. It is a CONSTANT, and it stays one
// while the halves' seats become a derivation of `limit`, because it is not a pool and it
// is not the caller's to move.
//
// A ranked half's seats bound a POOL: the fusion has to see both axes' evidence for a
// document before deciding where it goes, and three per offered row is what that was
// measured to need (poolPerRow).
// Every candidate of the substring derivation, by contrast, reaches the caller as a
// match — it is fused with nothing and the caller's `limit` is contractually forbidden
// from bounding it (docs/contracts/mcp-v1.md#clause-search-limit) — so this number bounds the ANSWER.
//
// It is EXPORTED, and it is the only seat count that is. There is now exactly one
// ceiling on the substring walk because there is exactly one consumer of it: mode:"exact"
// is this same derivation (storage.SearchFiles raises the question and calls ToCexact),
// so hybrid recall being a strict superset of exact recall
// (docs/contracts/mcp-v1.md#clause-search-superset) is a consequence rather than two numbers agreeing.
// What the export is for is the tests that have to name the number.
//
// # Two hundred, and the reason is what an answer is FOR
//
// It was 2000, and 2000 was the largest number a fixture produced (the worst query on
// this project's live corpus matched 1,534 documents of 1,578) rounded up so the ceiling
// would never be felt. A ceiling chosen so as not to be felt is a ceiling that cannot be
// acted on: nobody reads two thousand rows, an answer that size is not an answer, and
// until 3.'s marker existed the reader was not even told it had been reached.
//
// An answer is for a reader to find what they are looking for, or to learn that they must
// ask more precisely. Both of those are settled long before two hundred rows: the reader
// who scans two hundred paths and has not found it is not going to find it at row 900,
// and what they need is not more rows but the two moves this change makes work — add a
// term (BM25 now lifts the document that carries both) or narrow the dates (Within now
// bounds the walk). So the ceiling sits where the answer stops being readable rather than
// where a corpus stops producing matches, the reader is TOLD when it bites (C.Cut, the
// `truncated` field), and being told is what turns a ceiling from a silent loss into the
// prompt to narrow.
//
// What it costs is stated rather than hidden: a query matching more than two hundred
// documents now returns two hundred of them, in walk order, in BOTH modes — and says so.
const PhraseSeats = 200

// answerSeats is how many candidates the ANSWER's set may hold: everything the substring
// derivation could seat, plus everything the fusion could — which is both ranked halves,
// because RRF's output is their union.
//
// It is arithmetic and not a fourth judgement. C.Then merges two sets that are already
// bounded, so a number smaller than their sum would refuse a candidate one of them held,
// and a number larger would bound nothing the sides do not bound already.
//
// It is the QUESTION's and no longer a package constant, and for the same reason as
// seatsFor: one of the two summands is now the question's. It is still the same sum of
// the same two bounds — no comparison, and nothing decided here that the sides did not
// decide already.
func (q Q) answerSeats() int { return PhraseSeats + 2*q.in.seats }

// Identity is WHICH corpus a field is: the namespace, the project, and the directory
// the corpus resolved to when the field opened.
//
// # It is a value, and it is compared by value
//
// Every member is a string and the type is comparable, so `a == b` is the whole of
// "the same corpus" — which is what sameField asks. Nothing here is a handle, a
// reader or a pointer: an identity outlives the implementation it was taken from, and
// a log line, a diagnostic or an error that needs to say which corpus was searched
// reads it from the field rather than type-asserting the port.
//
// # Its fields are exported, and that is not a way in
//
// A corpus is implemented outside this package and has to be able to say which project
// it is (Corpus.Open returns one), so the members must be writable there. What that
// does not give anyone is a field: `field` is unexported, Ask is the only thing that
// puts an Identity into one, and it takes it from Open rather than from a caller.
type Identity struct {
	// Namespace is the project's namespace.
	Namespace string
	// Project is the project's name within it.
	Project string
	// Dir is where the corpus resolved to on disk. It is part of the identity
	// because two projects of the same name in two roots are two corpora, and
	// because "resolved from the root" is what opening the field DID.
	Dir string
}

// String is the identity as a log line spells it: namespace/project, which is this
// system's own name for a project everywhere else.
func (i Identity) String() string { return i.Namespace + "/" + i.Project }

// field is CTX: what a question opens, and what tells one question's world from
// another's.
//
// # It is unexported, and that is the mechanism
//
// A type another package cannot NAME is a type another package cannot construct,
// fill, copy or read a part of — including the zero value, which is the way every
// other guarded type in this repository can still be manufactured from outside. There
// is no exported constructor for it, no accessor that returns one, and no exported
// field anywhere that holds one: `Q` holds it, and `Q`'s fields are unexported too.
//
// # It is a value
//
// Everything on it is fixed when the question is accepted and varies nowhere
// afterwards. The corpus is the one thing here that is not a scalar, and it is what
// the field IS — "which corpus, which project, resolved from the root" — rather than
// a reader the stages take turns being handed: the alternative is a corpus argument
// threaded through every stage, which is the assembly-from-outside this whole change
// removes.
type field struct {
	// phrase is the question as it was asked. Every retrieval takes it from here.
	phrase string
	// id is WHICH corpus this is: the namespace, the project and the directory the
	// corpus resolved to, taken from the corpus when the field opened and held here
	// as the field's own.
	//
	// It is held rather than borrowed because a field has to be able to say what
	// field it is out of its own contents. One that could only answer "ask the
	// corpus" would have no answer at all once the referent was gone, and identity
	// is not a thing to keep by reference to a live implementation: sameField
	// compares THIS, so two questions of one corpus asked through two
	// implementations are one field and two questions of different corpora are not,
	// whatever implementation each holds.
	id Identity
	// corpus is what the question was raised of, bound before it was raised and
	// resolved when the field opened. It is the WAY TO the corpus — what a retrieval
	// reaches through when it needs what may have changed — and not what the corpus
	// IS, which is id.
	corpus Corpus
	// searchIn is which side of a document the question is asked of.
	searchIn SearchIn
	// mode is which derivation the request asked for.
	mode Mode
	// limit is how many additions the ANSWER may carry. It is the caller's number,
	// kept because the answer's assembly is the door's, and it is not the seat count.
	limit int
	// seats is how many candidates one retrieval may seat, which is the caller's
	// limit when that is wider than the pool the fusion needs.
	seats int
	// answerBound says that `limit` bounds the ANSWER — every row of it — rather than
	// the additions alone.
	//
	// There are two kinds of consumer and they need different things from one number.
	// The search_files tool's reader is told that a substring match is never bounded by
	// `limit` (docs/contracts/mcp-v1.md#clause-search-superset), so hybrid recall is a strict superset
	// of exact recall; a reader can scroll. The librarian's "reader" is a context window,
	// and an answer that ignores its bound because every document happens to contain the
	// query as a literal is an answer that does not fit — on a corpus of 200 matching
	// documents it is 200 rows, six times a run.
	//
	// The librarian used to apply its own bound to the answer AFTER receiving it, which
	// is a consumer deciding what an answer offers. This is that bound, said where the
	// answer is made, so the cut and the guarantee that goes with it
	// (C.keptAdditions) are in one place for both kinds of caller.
	answerBound bool
	// readPlaces is how many of the answer's rows the caller will READ rather than list,
	// and 0 — the search_files tool, the web UI, anything with a reader who can scroll —
	// means the question has no read places and the answer says nothing about them.
	//
	// It is the caller's number, like `limit`, and it is here for the same reason: what
	// the answer OFFERS and which of it the caller reads are two decisions, and both of
	// them need what only the derivation has. See C.reading.
	readPlaces int
	// served is what the caller has already put in front of its reader during this
	// attempt, as a set of paths.
	//
	// A set and not a predicate: the field is a value and everything on it is fixed when
	// the question is accepted, and a callback would let a caller's state change under a
	// derivation that had already begun. What it is used for is one condition of one rule
	// (C.reading) — a row already shown cannot win the recency place, because promoting
	// it would spend that place on a marker saying it was already shown.
	served map[string]struct{}
	// verdicts is what the judge has already said, in THIS field.
	//
	// It is a pointer, and it is the one member here that is not a value. That is what
	// the cache IS: a field is opened once, every Q derived from it (Q.embedded,
	// Q.BoundingTheAnswer) and every C made within it copy this struct, and they must
	// all reach the SAME verdicts or a cache that was written by one copy would be
	// invisible to the next. When the field goes, so does this — there is no registry,
	// no global map and nothing keyed by a corpus, so a verdict cannot outlive the
	// question it was a verdict about.
	//
	// Nothing outside can see it. The type is unexported, this member is unexported, no
	// accessor returns one, no configuration names it and no outcome counts it: a
	// consumer cannot tell whether a hit or a call produced the order it was handed,
	// which is the whole point — a cache a consumer can observe is a stage a consumer
	// can reason about, and that is outside the path again.
	verdicts *verdicts
	// within is which part of the corpus is being looked at: the range of dates a
	// document's name may carry for this question to be asked of it.
	//
	// It is here, beside searchIn and mode, because it is the same kind of statement
	// they are — a property of the FIELD and not of the question. What is being asked
	// does not change when a reader narrows to a fortnight; what changes is the corpus
	// the asking is over, which is what CTX is. Being here is also what makes a
	// narrowed search a different field: sameField compares it, so the candidates of
	// two differently-narrowed searches never meet.
	within Within
}

// servedAlready is whether the caller has already put this document in front of its
// reader. A question that said nothing about it answers false everywhere, which is what
// makes the condition inert for every caller that does not read rows at all.
func (q Q) servedAlready(path string) bool {
	_, yes := q.in.served[path]
	return yes
}
