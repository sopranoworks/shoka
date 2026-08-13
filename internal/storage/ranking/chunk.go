package ranking

import (
	"errors"
	"fmt"
)

// The ways a chunk can fail to name something real. Separate sentinels for the same
// reason the vector rejections are: a caller that wants to distinguish them uses
// errors.Is rather than reading a string, and each means a different thing — no
// document, no such part, no such position.
var (
	// ErrUnnamedChunk is a chunk with no file. It is what the ZERO VALUE is: the one
	// Chunk another package can produce without calling NewChunk, and the one every
	// admission refuses.
	ErrUnnamedChunk = errors.New("ranking: chunk names no file")
	// ErrNegativeOrdinal is a part index below zero. Parts are 0-based positions in
	// document order (chunking.Chunk.Ordinal), so a negative one names no part.
	ErrNegativeOrdinal = errors.New("ranking: part's ordinal is negative")
	// ErrNegativeOffset is a position before the start of what it is measured from —
	// either a chunk's byte offset in its document or a part's line within itself.
	ErrNegativeOffset = errors.New("ranking: offset is negative")
	// ErrUnresolvedChunk is a provisional chunk offered where a resolved one is
	// required. It is not a malformed value — a provisional chunk is a legitimate,
	// fully-named thing — it is one that has not yet been resolved against a partition,
	// and a similarity is between a query and a PART.
	ErrUnresolvedChunk = errors.New("ranking: chunk names no part of a known partition")
)

// Part is WHICH part of a document a position falls in AND WHERE within that part, when a
// partition is known — or the absence of one.
//
// # Why this is a type and not an int
//
// Because the absence has to be representable and must not collide with part 0. An int
// cannot do that: 0 is the first part and is also what an unset int is, which is exactly
// the confusion Chunk was made to end. A named zero VALUE of a named type can: Part{} is
// "no partition is known", Part.Known says so, and no caller has to remember a sentinel.
//
// Its fields are unexported, so the only Part another package can build is that zero
// value. NewPart is the only way to name a real one, and TestAddIsTheOnlyWayIn's R11
// fails on a Part composite literal anywhere in this package outside it.
//
// The zero value is meaningful and is not an error: a provisional chunk holds one.
//
// # It carries the CONVERTED position, and that is what makes conversion once-only
//
// A chunk's own offset is a BYTE offset, which is what a scan of a document produces. A
// line is a different quantity, obtainable only by reading the document, and it exists
// exactly when a partition does — so it lives here, in the value that only comes into
// existence when a partition has been read. There is no state in which a byte offset has
// been converted and the result is somewhere else, and no state in which a line is
// present without the part it is measured from.
//
// That is what stops anything converting twice. A Part cannot be built without its line
// (NewPart takes it), a Part cannot be built outside NewPart (R11), and NewPart is
// called in exactly one place in the search — where the document was read. Nothing
// downstream has a byte offset to re-convert, because everything downstream that needs a
// position has this.
type Part struct {
	// ordinal is the part's 0-based position in document order — the store's own name
	// for it, and what the index's chunk key is built from.
	ordinal int
	// line is where in THIS part the position is: lines from the part's start. It is the
	// converted form of the chunk's byte offset, and it exists only here.
	line int
	// known distinguishes "part 0" from "no partition". It is a discriminant and not a
	// convenience: both states occur, both are legitimate, and the alternative is a
	// sentinel ordinal, which is the convention this type exists to avoid.
	known bool
}

// NewPart names part `ordinal` of some document's partition, and the line within it.
//
// The two are one argument list on purpose: a part without a line would leave the
// converted position to be filled in later, which is the mutable state §3 of the
// directive that produced this forbids and which R9 forbids mechanically.
func NewPart(ordinal, line int) (Part, error) {
	if ordinal < 0 {
		return Part{}, fmt.Errorf("%w: %d", ErrNegativeOrdinal, ordinal)
	}
	if line < 0 {
		return Part{}, fmt.Errorf("%w: line %d in part %d", ErrNegativeOffset, line, ordinal)
	}
	return Part{ordinal: ordinal, line: line, known: true}, nil
}

// Known reports whether a partition is known at all. It is the question a reader and the
// conversion ask; Ordinal is only meaningful when it is true.
func (p Part) Known() bool { return p.known }

// Ordinal is the part's position in document order. It reads 0 for an unknown part,
// which is why Known is the question to ask first — and why nothing in this package
// branches on Ordinal without it.
func (p Part) Ordinal() int { return p.ordinal }

// Line is where in this part the position is, in lines from the part's start. Like
// Ordinal it reads 0 for an unknown part, and for the same reason: it is the converted
// position, and there is no conversion without a partition.
func (p Part) Line() int { return p.line }

// Chunk names WHICH DOCUMENT a candidate refers to, WHERE IN IT it was found, and —
// when a partition is known — WHICH PART that position falls in.
//
// # Resolved and provisional
//
// A chunk is RESOLVED when its part is known: the index holds that part, and the part
// carries the LINE the position converts to. It is PROVISIONAL when the part is not
// known: the whole document is the part, and all that is known is where in its bytes the
// position is.
//
// The byte offset means the same thing in both states — bytes from the document's start
// — and is never rewritten. What resolution ADDS is the part and the line. An earlier
// shape had one offset field whose unit depended on the state, which is the same
// two-meanings-one-value fault this series has been removing everywhere else.
//
// Provisional is legible from the value — Resolved() — and not from a convention. There
// is no sentinel ordinal to remember, no negative to test for, and no doc comment a
// reader has to have read: the absence lives in Part's zero value, which is the only
// Part another package can build, and the only one NewChunk will accept without one
// having been named.
//
// Both states are named things. Neither is Chunk{}, which names no document at all and
// which Candidates.admit refuses (candidates.go).
//
// # Why the chunk holds bytes and the part holds lines
//
// Because that is where each becomes knowable. A scan of a document produces byte
// offsets and nothing else without a cumulative counter over the whole corpus; a line
// requires reading the document, and vectorindex.ChunkVec carries StartLine and EndLine
// and nothing byte-addressed, so the resolution needs the document anyway. Putting the
// line in Part puts it exactly where the read that produced it also produced the part.
//
// The line is also the unit the RESULT reports (SearchMatch.Offset), so nothing has to
// be converted at the far end either.
//
// # What it holds, and why only that
//
//   - the file — FileRef composed in, not subsumed: which document is a question the
//     search asks on its own (the result set is keyed by path, and Key is that path),
//     and which part of it is not;
//   - the part — the store's own name for a part and the line within it, or the absence
//     of a partition;
//   - the byte offset — where in the document, in its own bytes, always.
//
// What is deliberately NOT here: the line SPAN (a span is where a part is, not which
// part it is, and it is renumbered by a re-index while the ordinal is stable), the
// chunk's text (the ranking never reads it; the reranker is handed the result's excerpt,
// which is provenance), and any "whole document" alternative to a part — that is what
// provisional IS, and giving it a second spelling would put a reader back to guessing.
//
// # The zero value is not a chunk
//
// Every field is unexported and NewChunk is the only constructor (R10 fails on a Chunk
// composite literal anywhere in this package outside it). So the only Chunk another
// package can build is Chunk{}, whose file is empty — and admission refuses it, which is
// what makes "no candidate in any ranking holds a position nothing named" a property of
// the types rather than a promise about the code.
type Chunk struct {
	// file is which document this position is in. It is also the candidate's identity:
	// Key is file.Path.
	file FileRef
	// part is which part of that document the position falls in and the line within it,
	// or the zero Part when no partition is known. See Resolved.
	part Part
	// byteOffset is where in the document, in bytes from its start. It means the same
	// thing in both states and is never rewritten.
	byteOffset int
}

// NewChunk names a position in a document, and which part that position falls in when
// the caller knows a partition.
//
// It is the ONLY constructor, for both states, which is what keeps "a provisional chunk
// is a named thing" true rather than aspirational: there is no second entry point whose
// checks could differ, and no way to make one of either state without passing through
// this.
//
//	NewChunk(f, Part{}, 812)   a provisional chunk: byte 812 of the document
//	NewChunk(f, p, 812)        the same position, resolved: p says which part and which
//	                           line, and 812 is still where in the document it is
//
// What it can and cannot check, said plainly. It verifies that the file is named and
// that the offset could be a position. It CANNOT verify that the document has that part
// or is that long — that would need the store and the document, which are the wrong side
// of the dependency (see FromLexicalSearchCandidates on why this package does not open an
// index). What the type guarantees is that a chunk names a file and a position in it;
// what a RESOLVED chunk additionally means is that whoever named the part had the
// partition in hand, which in this repository is only ever the conversion, reading the
// records it is resolving against.
func NewChunk(file FileRef, part Part, byteOffset int) (Chunk, error) {
	if file.Path == "" {
		return Chunk{}, ErrUnnamedChunk
	}
	if byteOffset < 0 {
		return Chunk{}, fmt.Errorf("%w: %q at byte %d", ErrNegativeOffset, file.Path, byteOffset)
	}
	return Chunk{file: file, part: part, byteOffset: byteOffset}, nil
}

// File is the document this position is in.
func (c Chunk) File() FileRef { return c.file }

// Part is which part of that document the position falls in and where within it, or the
// unknown part.
func (c Chunk) Part() Part { return c.part }

// ByteOffset is where in the document, in bytes from its start. It is what the scan saw
// and is the same number in both states; the LINE, when there is one, is Part().Line().
func (c Chunk) ByteOffset() int { return c.byteOffset }

// Resolved reports whether this chunk names a part of a known partition. A false means
// the chunk is provisional — the whole document, offset from its start — and is the one
// thing FromLexicalSearchCandidates is there to change.
func (c Chunk) Resolved() bool { return c.part.Known() }

// Key is the file's path, which is a candidate's identity in a ranking. It is derived
// rather than stored, on the same reasoning that keeps Candidate.Key derived: a key
// beside the thing it names is one fact written twice.
func (c Chunk) Key() string { return c.file.Path }

// names reports whether this chunk names a document at all. It is the zero value's one
// distinguishing property, and it is what admission refuses on.
//
// It is unexported and returns a bool rather than an error because its only caller is
// the admission, which supplies the error itself with the key it already has. An
// exported predicate would be a rule anybody could apply anywhere, which is the shape
// this package spent four commits removing.
func (c Chunk) names() bool { return c.file.Path != "" }
