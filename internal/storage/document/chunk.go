// Package document names positions in documents: which document, where in it, which
// part of a partition that position falls in, and — when a part embedded to one — the
// vector it embedded to. It is the substrate vocabulary shared by the layers built on
// documents, and deliberately nothing more: no set, no ordering, no admission.
//
// # Why this package exists, and why here
//
// It is placed on the same grounds pkg/vector's EvaluationVector was: at the lowest
// layer every consumer reaches, and no lower. Three packages need Chunk — the vector
// index, to encode and decode a record; the ranking, to hold a candidate; the search,
// to resolve positions and build results. The index is a persistence substrate and the
// ranking is a stage built above it, so the type can live in neither without an edge
// pointing from one to the other — which is exactly what holding it in ranking caused:
// vectorindex imported the ranking layer to know what it stores. Nothing in the
// published pkg/ module holds or produces a chunk, so — unlike the vector, whose
// producers live there — publishing this type would widen that module's API for no
// consumer, and it stays in the root module, beside the packages that speak it.
//
// It imports pkg/vector and the standard library, and must keep importing nothing
// else: anything more would be a layer's business smuggled into the vocabulary.
package document

import (
	"errors"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// The ways a chunk can fail to name something real. Separate sentinels for the same
// reason the vector rejections are: a caller that wants to distinguish them uses
// errors.Is rather than reading a string, and each means a different thing — no
// document, no such part, no such position.
//
// The wording is the ranking package's, where these sentinels lived while the type
// did: every existing errors.Is caller reads the same object through either name
// (ranking aliases ErrUnnamedChunk, the one it raises itself), and the strings a log
// reader has learned did not change because a declaration moved.
var (
	// ErrUnnamedChunk is a chunk with no file. It is what the ZERO VALUE is: the one
	// Chunk another package can produce without calling NewChunk, and the one every
	// admission refuses.
	ErrUnnamedChunk = errors.New("ranking: chunk names no file")
	// ErrNegativeOrdinal is a part index below zero. Parts are 0-based positions in
	// document order (chunking.Chunk.Ordinal), so a negative one names no part.
	ErrNegativeOrdinal = errors.New("ranking: part's ordinal is negative")
	// ErrNegativeOffset is a position before the start of what it is measured from —
	// either a chunk's byte offset in its document or a position's offset within its
	// part.
	ErrNegativeOffset = errors.New("ranking: offset is negative")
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
// value. NewPart is the only way to name a real one, and the entry anchor — ranking's
// TestAddIsTheOnlyWayIn, whose scanner walks this package's sources too — fails its
// R11 on a Part composite literal anywhere in this package outside it.
//
// The zero value is meaningful and is not an error: a provisional chunk holds one.
//
// # It carries the position RELATIVE to the part, in the same unit
//
// A chunk's own offset is a BYTE offset, which is what a scan of a document produces.
// This is the same quantity measured from the part's start instead of the document's, so
// it is a subtraction — offset minus the part's own StartByte — and not a conversion.
//
// It used to be a LINE, which was a different quantity in a different unit, obtainable
// only by opening the document and counting newlines from byte zero. That read was the
// last full traversal on the search path and it is gone: the store now records each
// part's byte span beside its line span (Span, on every stored chunk), so which part an
// offset falls in is a comparison, and where in that part it lands is arithmetic.
//
// Nothing reports this number. A result's offset comes from the stored part's StartLine,
// which is still a line and still stored — so removing the line from HERE changed no
// output. What it removed is the only reason the ranking path had to read a file.
type Part struct {
	// ordinal is the part's 0-based position in document order — the store's own name
	// for it, and what the index's chunk key is built from.
	ordinal int
	// offset is where in THIS part the position is: bytes from the part's start. Same
	// unit as the chunk's own offset, measured from a different origin.
	offset int
	// known distinguishes "part 0" from "no partition". It is a discriminant and not a
	// convenience: both states occur, both are legitimate, and the alternative is a
	// sentinel ordinal, which is the convention this type exists to avoid.
	known bool
}

// NewPart names part `ordinal` of some document's partition, and the offset within it.
//
// The two are one argument list on purpose: a part whose within-part offset was filled
// in later would be mutable state, which R9 forbids mechanically.
func NewPart(ordinal, offset int) (Part, error) {
	if ordinal < 0 {
		return Part{}, fmt.Errorf("%w: %d", ErrNegativeOrdinal, ordinal)
	}
	if offset < 0 {
		return Part{}, fmt.Errorf("%w: byte %d in part %d", ErrNegativeOffset, offset, ordinal)
	}
	return Part{ordinal: ordinal, offset: offset, known: true}, nil
}

// Known reports whether a partition is known at all. It is the question a reader and the
// conversion ask; Ordinal is only meaningful when it is true.
func (p Part) Known() bool { return p.known }

// Ordinal is the part's position in document order. It reads 0 for an unknown part,
// which is why Known is the question to ask first — and why nothing in this package
// branches on Ordinal without it.
func (p Part) Ordinal() int { return p.ordinal }

// Offset is where in this part the position is, in bytes from the part's start. Like
// Ordinal it reads 0 for an unknown part, and for the same reason: it is measured from a
// part, and there is no part without a partition.
func (p Part) Offset() int { return p.offset }

// Span is where a part of a document is, in both units the store keeps: the 0-based
// line span (EndLine exclusive) a result reports, and the byte span (EndByte
// exclusive) a search resolves positions against. The two cover the same source
// range — chunking.Chunk states the invariant they share.
//
// It has exported fields and no constructor because it CLAIMS nothing: a span is
// coordinates, not a judgement, and the zero Span is simply "no span is known" —
// the state every provisional chunk is in. What may not happen to
// one after admission is the same thing that may not happen to any other field of a
// measured candidate, and R9 governs the field it lives in.
type Span struct {
	StartLine int
	EndLine   int
	StartByte int
	EndByte   int
}

// Chunk names WHICH DOCUMENT a candidate refers to, WHERE IN IT it was found, and —
// when a partition is known — WHICH PART that position falls in. It also HOLDS the
// vector that part embedded to, when there is one: a vector is what some part of a
// document embedded to, so the part is where it lives, and a name paired with a
// vector is one value rather than two that must be checked against each other.
//
// # Resolved and provisional
//
// A chunk is RESOLVED when its part is known: the index holds that part, and the part
// carries the same position measured from the part's own start. It is PROVISIONAL when
// the part is not known: the whole document is the part, and all that is known is where
// in its bytes the position is.
//
// The byte offset means the same thing in both states — bytes from the document's start
// — and is never rewritten. What resolution ADDS is the part and the offset within it.
// An earlier shape had one offset field whose unit depended on the state, which is the
// same two-meanings-one-value fault this series has been removing everywhere else.
//
// Provisional is legible from the value — Resolved() — and not from a convention. There
// is no sentinel ordinal to remember, no negative to test for, and no doc comment a
// reader has to have read: the absence lives in Part's zero value, which is the only
// Part another package can build, and the only one NewChunk will accept without one
// having been named.
//
// Both states are named things. Neither is Chunk{}, which names no document at all and
// which the ranking's admission refuses (ranking.Candidates.admit).
//
// # Both halves are bytes, and that is the point
//
// A scan of a document produces byte offsets. The store now records each part's byte
// span (Span, decoded with the vector), so which part an offset is in is a comparison
// against records the search already reads, and where in that part it is is a
// subtraction. No unit changes anywhere along the path, and nothing opens a file to
// find out.
//
// # What it holds, and why only that
//
//   - the file — FileRef composed in, not subsumed: which document is a question the
//     search asks on its own (the result set is keyed by path, and Key is that path),
//     and which part of it is not;
//   - the part — the store's own name for a part and the offset within it, or the
//     absence of a partition;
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
// Every field is unexported and the constructors are the only way in (the entry
// anchor's R10 fails on a Chunk composite literal anywhere in this package outside
// them). So the only Chunk another package can build is Chunk{}, whose file is empty —
// and the ranking's admission refuses it, which is what makes "no candidate in any
// ranking holds a position nothing named" a property of the types rather than a promise
// about the code.
type Chunk struct {
	// file is which document this position is in — the file's ONE shared reference
	// (see FileRef: one per file, held by every chunk of that file), nil only in the
	// zero Chunk. It is also the candidate's identity: Key is file.Path().
	file *FileRef
	// part is which part of that document the position falls in and the offset within
	// it, or the zero Part when no partition is known. See Resolved.
	part Part
	// byteOffset is where in the document, in bytes from its start. It means the same
	// thing in both states and is never rewritten.
	byteOffset int
	// span is where the part is, in lines and in bytes, when the chunk came from the
	// store — the zero Span otherwise. A provisional chunk has no partition and
	// therefore no span.
	span Span
	// vec is what this part embedded to, or nil for a chunk that carries no vector —
	// which is an ORDINARY state: a lexical hit, a substring match, a file the
	// indexer has not reached. nil says "no vector" once, as a lump: the vector and
	// its norm travel as one value, so there is no state where one is present and
	// the other is not. It is SHARED, never copied — every holder reads the same
	// array; see vector.EvaluationVector.Values on what a caller owes.
	vec *vector.EvaluationVector
}

// NewChunk names a position in a document, and which part that position falls in when
// the caller knows a partition.
//
// It is the one constructor for a POSITION — provisional or resolved — and what it
// builds carries NO vector: nil stays the one spelling of "carries none", and the only
// constructors that put a vector into a chunk are the store's, NewStoredChunk (which
// requires one) and ResolvedAt (which carries it through). The 2026-08-14 wiring made
// that true by survey — no production caller passed one — and this signature makes it
// true by construction: a vector-carrying chunk IS a stored chunk, or a position
// resolved into one.
//
//	NewChunk(f, Part{}, 812)   a provisional chunk: byte 812 of the document —
//	                           the lexical half's state
//	NewChunk(f, p, 812)        the same position, resolved against a partition
//
// What it can and cannot check, said plainly. It verifies that the file is named and
// that the offset could be a position. It CANNOT verify that the document has that part
// or is that long — that would need the store and the document, and a vocabulary
// package that opened an index would drag persistence into every layer that speaks it
// (see ranking.FromLexicalSearchCandidates for the same rule applied one layer up).
func NewChunk(file *FileRef, part Part, byteOffset int) (Chunk, error) {
	if file.Path() == "" {
		// nil and the zero FileRef alike: no document is named.
		return Chunk{}, ErrUnnamedChunk
	}
	if byteOffset < 0 {
		return Chunk{}, fmt.Errorf("%w: %q at byte %d", ErrNegativeOffset, file.Path(), byteOffset)
	}
	return Chunk{file: file, part: part, byteOffset: byteOffset}, nil
}

// NewStoredChunk is the decoder's constructor: part `ordinal` of a document, at the
// span the store recorded for it, carrying the vector the record holds. The
// within-part offset is 0 — "somewhere in this part" — and the byte offset is the
// span's own start, because a decoded chunk's position IS its part until a search
// resolves a finer one (ResolvedAt).
//
// The vector is REQUIRED. A stored chunk is a chunk the index holds, and the index
// exists to hold vectors: a record with no usable vector is refused at decode, so a
// stored chunk without one is not a state this package represents.
func NewStoredChunk(file *FileRef, ordinal int, span Span, vec *vector.EvaluationVector) (Chunk, error) {
	if vec == nil {
		return Chunk{}, fmt.Errorf("%w: %q part %d has no vector to store", vector.ErrNilVector, file.Path(), ordinal)
	}
	part, err := NewPart(ordinal, 0)
	if err != nil {
		return Chunk{}, err
	}
	if span.StartByte < 0 || span.StartLine < 0 {
		return Chunk{}, fmt.Errorf("%w: %q part %d spans from byte %d, line %d",
			ErrNegativeOffset, file.Path(), ordinal, span.StartByte, span.StartLine)
	}
	if file.Path() == "" {
		return Chunk{}, ErrUnnamedChunk
	}
	return Chunk{file: file, part: part, byteOffset: span.StartByte, span: span, vec: vec}, nil
}

// ResolvedAt is this stored chunk with a position resolved INTO it: the byte offset a
// scan produced, expressed also from the part's own start. It is how a provisional
// position becomes a resolved one — the caller has established containment against
// this chunk's span (that is why it chose this chunk), and the within-part offset is
// a subtraction, clamped at 0 for a caller whose finest position is the part itself.
//
// The span and the vector are carried through untouched: resolution adds a position,
// it does not move the part or re-measure anything.
func (c Chunk) ResolvedAt(at int) (Chunk, error) {
	if !c.names() {
		// The zero Chunk — what a missing map entry yields. Refused here, where the
		// resolution is attempted, so no caller can promote "nothing was read" into
		// a resolved position.
		return Chunk{}, ErrUnnamedChunk
	}
	within := at - c.span.StartByte
	if within < 0 {
		within = 0
	}
	part, err := NewPart(c.part.ordinal, within)
	if err != nil {
		return Chunk{}, err
	}
	if at < 0 {
		return Chunk{}, fmt.Errorf("%w: %q at byte %d", ErrNegativeOffset, c.file.Path(), at)
	}
	return Chunk{file: c.file, part: part, byteOffset: at, span: c.span, vec: c.vec}, nil
}

// File is the document this position is in: the file's one shared reference — every
// chunk of a file returns the SAME pointer, which is what makes "one reference per
// file" checkable rather than promised. It is nil for the zero Chunk, and the
// reference's own accessors answer the names-nothing answers for nil.
func (c Chunk) File() *FileRef { return c.file }

// Part is which part of that document the position falls in and where within it, or the
// unknown part.
func (c Chunk) Part() Part { return c.part }

// ByteOffset is where in the document, in bytes from its start. It is what the scan saw
// and is the same number in both states; the same position measured from the part, when
// there is a part, is Part().Offset().
func (c Chunk) ByteOffset() int { return c.byteOffset }

// Resolved reports whether this chunk names a part of a known partition. A false means
// the chunk is provisional — the whole document, offset from its start — and is the one
// thing FromLexicalSearchCandidates is there to change.
func (c Chunk) Resolved() bool { return c.part.Known() }

// Vector is what this chunk's part embedded to, or nil for a chunk that carries no
// vector — the ordinary state of a lexical hit or a substring match. Cosine judges
// nil itself, so a caller holding two chunks compares them without asking this first.
func (c Chunk) Vector() *vector.EvaluationVector { return c.vec }

// Span is where this part is, in lines and bytes, when the chunk came from the
// store; the zero Span otherwise. Coordinates, not a judgement — see the type.
func (c Chunk) Span() Span { return c.span }

// Key is the file's path, which is a candidate's identity in a ranking. It is derived
// rather than stored, on the same reasoning that keeps Candidate.Key derived: a key
// beside the thing it names is one fact written twice.
func (c Chunk) Key() string { return c.file.Path() }

// names reports whether this chunk names a document at all. It is the zero value's one
// distinguishing property, and it is what the ranking's admission refuses on.
//
// It is unexported and returns a bool rather than an error because its callers supply
// the error themselves with the key they already have: ResolvedAt here, and the
// admission one layer up, which asks the same question through the Key it reads anyway
// (an empty Key IS a chunk that names nothing — one fact, already exported). An
// exported predicate would be a rule anybody could apply anywhere, which is the shape
// the ranking package spent four commits removing.
func (c Chunk) names() bool { return c.file.Path() != "" }
