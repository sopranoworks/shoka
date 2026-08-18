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

// candidateSeats is how many candidates ONE retrieval may seat when the caller asks
// for fewer. It is the pool the fusion needs to see and is not the answer's size.
//
// Fusing has to see a wide pool or it cannot do its job: the answering document in
// the 2026-08-04 measurement sat at cosine rank 13-29 and BM25 rank 3-5 for the same
// query, so a pool of 10 per retrieval admitted it on one axis only and threw away
// the other axis's evidence for it. Thirty is the number the design measured with,
// and it is unchanged — what changed is where it is applied. It used to be a `pool`
// local the caller computed and handed to a half, with the half truncating its own
// ranking before assembling anything; it is now the field's seat count, enforced at
// the one gate, so a retrieval that ignores it cannot widen what is held.
const candidateSeats = 30

// PhraseSeats is how many candidates the SUBSTRING derivation may seat, and it is a
// different kind of number from candidateSeats.
//
// A ranked half's seats bound a POOL: the fusion has to see both axes' evidence for a
// document before deciding where it goes, and thirty is what that was measured to need.
// Every candidate of the substring derivation, by contrast, reaches the caller as a
// match — it is fused with nothing and the caller's `limit` is contractually forbidden
// from bounding it (docs/contracts/mcp-v1.md:484-485) — so this number bounds the ANSWER,
// and an answer holds more rows than a fusion needs evidence.
//
// It is EXPORTED, and it is the only seat count that is. The exact mode's walk
// (storage.SearchFiles) is the same walk this derivation streams from, and it has to stop
// at the same place: hybrid recall is a strict superset of exact recall
// (docs/contracts/mcp-v1.md:509-510), and two different ceilings on one walk would make
// that true only by luck.
//
// Two thousand, and the reason is measured rather than chosen: the largest substring set
// on this project's own live corpus is 1,534 documents of 1,578, for one common term
// (reports/2026-08-18-what-it-costs-to-carry-the-text.md §1.2). A bound below that would
// silently shorten a real answer; this one does not, and it still makes the work of a
// search a function of the seats rather than of the corpus — 1,578 documents or a
// million, no search holds more than this.
//
// What it costs when it DOES bite is stated rather than hidden: at 2,000 matching
// documents the walk stops reading, the answer holds 2,000 substring matches, and the
// rest are not returned. That is a ceiling where there was none, and the report says so.
const PhraseSeats = 2000

// answerSeats is how many candidates the ANSWER's set may hold: everything the substring
// derivation could seat, plus everything the fusion could — which is both ranked halves,
// because RRF's output is their union.
//
// It is arithmetic and not a fourth judgement. C.Then merges two sets that are already
// bounded, so a number smaller than their sum would refuse a candidate one of them held,
// and a number larger would bound nothing the sides do not bound already.
const answerSeats = PhraseSeats + 2*candidateSeats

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
}
