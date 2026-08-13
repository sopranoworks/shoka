package ranking

import (
	"errors"
	"fmt"
)

// The two ways a chunk can fail to name something real. They are separate sentinels
// for the same reason the vector rejections are: a caller that wants to distinguish
// them uses errors.Is rather than reading a string, and the two mean different things —
// one is "no document", the other is "no such part of it".
var (
	// ErrUnnamedChunk is a chunk with no file. It is what the ZERO VALUE is: the one
	// Chunk another package can produce without calling NewChunk, and the one every
	// admission refuses.
	ErrUnnamedChunk = errors.New("ranking: chunk names no file")
	// ErrNegativeOrdinal is a part index below zero. Chunk ordinals are 0-based
	// positions in document order (chunking.Chunk.Ordinal), so a negative one names
	// no part of any document.
	ErrNegativeOrdinal = errors.New("ranking: chunk's ordinal is negative")
)

// Chunk names WHICH DOCUMENT a candidate refers to and WHICH PART of that document —
// one fact, in one type.
//
// # Why the pair is one type
//
// It used to be two fields on the candidate: a FileRef, which was a type, and an int,
// which was not. So a candidate could hold ordinal 0 meaning the first part of the
// document and ordinal 0 meaning nobody set one, and nothing could tell those apart —
// which is how the previous report came to describe a lexical candidate as carrying "an
// unread zero" and treat that as tolerable.
//
// The cause was not that one kind of candidate has no part. It was that the field could
// not refuse to exist: a raw int represents a state that must not occur, so a rule
// outside the value has to be trusted to keep it from occurring. A type that is
// constructible only when it names something real has no such state, so there is no
// rule to trust and no reader wondering which zero this is.
//
// # What it holds, and why only that
//
// The file, and the part's ordinal. FileRef is COMPOSED IN rather than subsumed: what
// identifies a document and what identifies a part of one are different questions with
// different answers, and the search asks the first on its own — the result set is keyed
// by path, and Key() is the path — while nothing asks the second without the first.
// Folding the path into this type as a bare string would have made Chunk the only way
// to say "this file", which is a claim the retrieval halves cannot always support (see
// below on what the lexical half names).
//
// What is deliberately NOT here:
//
//   - the line span (StartLine/EndLine). vectorindex.ChunkVec carries one and the
//     RESULT reports one, but a span is where a part IS, not which part it is: two
//     spans can be adjacent, overlapping or recomputed by a re-index, while the ordinal
//     is the store's own stable name for the part and is what the chunk key is built
//     from (vectorindex.go:218, path plus the ordinal as a big-endian uint32);
//   - the chunk's text. The ranking never reads it — the reranker is handed the
//     result's excerpt, which is provenance and belongs to the result set;
//   - a "whole document" alternative to an ordinal. It would be an unnamed part with a
//     name, and every reader would have to handle it. Both halves name a real part; see
//     the storage side for how the lexical half names one.
//
// # The zero value is not a chunk
//
// Every field is unexported and NewChunk is the only constructor (enforced by
// TestAddIsTheOnlyWayIn's R10, which fails on a Chunk composite literal anywhere in
// this package outside NewChunk). So the only Chunk another package can build is
// Chunk{}, whose file is empty — and Candidates.admit refuses it (candidates.go), which
// is what makes "no candidate in any ranking holds a part it did not name" a property
// of the types rather than a promise about the code.
type Chunk struct {
	// file is which document this part belongs to. It is also the candidate's
	// identity: Key is file.Path.
	file FileRef
	// ordinal is which part, 0-based in document order — the p of Sim(Q, Chunk(D, p)),
	// named the way the store names it.
	ordinal int
}

// NewChunk names part `ordinal` of `file`, or says why that is not a part of a
// document.
//
// It is the ONLY constructor, and it is exported because the storage side is where both
// halves learn which part they measured: the semantic half from the chunk whose vector
// scored the file, the lexical half from the part its query terms are concentrated in.
// Neither of those facts is available inside this package, so a package-private
// constructor would only have moved the problem.
//
// What it can and cannot check, said plainly. It verifies that the file is named and
// that the ordinal could be a part index. It CANNOT verify that the document has that
// many parts — that would need the store, which is the wrong side of the dependency
// (see FromLexicalSearchCandidates on why this package does not open an index). What
// the type therefore guarantees is that a chunk names A file and A part of it, and
// what the caller owes is that the part is one the document has. Every caller in the
// repository takes the ordinal from the partition it just computed or from the record
// it just read, which is the strongest form that guarantee can take from here.
func NewChunk(file FileRef, ordinal int) (Chunk, error) {
	if file.Path == "" {
		return Chunk{}, ErrUnnamedChunk
	}
	if ordinal < 0 {
		return Chunk{}, fmt.Errorf("%w: %q at %d", ErrNegativeOrdinal, file.Path, ordinal)
	}
	return Chunk{file: file, ordinal: ordinal}, nil
}

// File is the document this part belongs to.
func (c Chunk) File() FileRef { return c.file }

// Ordinal is which part of that document, 0-based in document order.
func (c Chunk) Ordinal() int { return c.ordinal }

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
