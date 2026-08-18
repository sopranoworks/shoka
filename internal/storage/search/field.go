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
	// corpus is what the question was raised of, bound before it was raised and
	// resolved when the field opened.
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
