package document

import "github.com/sopranoworks/shoka/pkg/doctime"

// The filename-date parse, NewFileRef's own machinery — and it is now one line,
// because the parse is not this package's to implement.
//
// # What used to be here, and why it is not
//
// This file held pkg/librarian's filenameDate copied out rule for rule: the resolution
// order, the boundary conditions, the 1900-2999 plausibility bounds, the normalized
// output. Two implementations of one rule, kept in step by a parity assertion that
// could only say they agreed on the cases it happened to list. The rule now lives in
// pkg/doctime, which both this module and the published librarian can reach, and both
// call it. See that package for the rule; see NewFileRef for when it runs.
//
// # What has NOT changed
//
// The parse is still this package's business to RUN, once, at construction, and still
// through one unexported entry point with one caller: an exported parser here would be
// a second route to the fact, and a Date that could re-parse would be a fact with two
// derivations again — TestTheParseHappensOnlyAtConstruction pins both, mechanically,
// against these sources.

// basenameDate is the one place this package asks what a document's name says about
// when it is: doctime.Parse, step 1 of the rule, called by NewFileRef and by nothing
// else.
//
// # Why it is marked noinline
//
// Not for speed here — for NewFileRef's. A FileRef is 80 bytes and its constructor is
// small enough to inline into its callers, which is what lets escape analysis keep one
// on the STACK wherever it does not outlive the call (the ordering key's derivation is
// the measured case: 3 allocations, not 4). Inlining this one-line indirection into
// NewFileRef drags doctime.Parse's call into the same budget and pushes the constructor
// over it, so the reference goes to the heap at every construction site in the corpus.
// The indirection is structural — this package does not implement the parse and must
// not appear to — so it is kept out of the budget rather than removed.
//
//go:noinline
func basenameDate(path string) (string, bool) { return doctime.Parse(path) }
