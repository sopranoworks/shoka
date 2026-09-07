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
// It imports pkg/vector, pkg/doctime and the standard library, and must keep importing
// nothing else: anything more would be a layer's business smuggled into the vocabulary.
// Both of those are vocabulary in the same sense — a measurement's operand and a
// document's time — and both are in pkg/ because a consumer outside this module derives
// the same facts from the same rules (see date.go).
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
// The wording is the search path's, where these sentinels lived while the type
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
	// ErrNegativeOffset is a position before the start of the document it is measured
	// in: a line below zero names no line of anything.
	ErrNegativeOffset = errors.New("ranking: offset is negative")
	// ErrWindowOrder is a window set that is not in text order from the part's start:
	// a first window that does not start where the part does, or a window before the one
	// preceding it. The store writes them in order and the offsets are what a reader
	// grows text from, so an unordered set is a record nothing could read back right.
	ErrWindowOrder = errors.New("document: a chunk's windows are not in text order")
)

// Part is WHICH part of a document a position falls in, when a partition is known — or
// the absence of one.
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
// # It names the part, and nothing else
//
// It used to carry the position within the part as well — the same offset measured from
// the part's start instead of the document's, in bytes. That was a SECOND spelling of a
// position the chunk already held, in a unit no consumer speaks, and nothing outside a
// test ever read it.
//
// A chunk has one position and it is a line (Chunk.span). This names which part that
// line falls in. Which part and where are two questions, and only the first one is
// this type's.
type Part struct {
	// ordinal is the part's 0-based position in document order — the store's own name
	// for it, and what the index's chunk key is built from.
	ordinal int
	// known distinguishes "part 0" from "no partition". It is a discriminant and not a
	// convenience: both states occur, both are legitimate, and the alternative is a
	// sentinel ordinal, which is the convention this type exists to avoid.
	known bool
}

// NewPart names part `ordinal` of some document's partition.
func NewPart(ordinal int) (Part, error) {
	if ordinal < 0 {
		return Part{}, fmt.Errorf("%w: %d", ErrNegativeOrdinal, ordinal)
	}
	return Part{ordinal: ordinal, known: true}, nil
}

// Known reports whether a partition is known at all. It is the question a reader and the
// conversion ask; Ordinal is only meaningful when it is true.
func (p Part) Known() bool { return p.known }

// Ordinal is the part's position in document order. It reads 0 for an unknown part,
// which is why Known is the question to ask first — and why nothing in this package
// branches on Ordinal without it.
func (p Part) Ordinal() int { return p.ordinal }

// Span is where a part of a document is, in both units the store keeps: the 0-based
// line span (EndLine exclusive) a result reports and a search resolves positions
// against, and the byte span (EndByte exclusive) the record has held since the
// per-chunk spans landed. The two cover the same source range — chunking.Chunk states
// the invariant they share.
//
// Nothing on the search path reads the byte half any more: a position is a line, so
// containment is a line comparison. It stays in the record because the record's layout
// is what an existing index is written in.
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
// vectors that part embedded to, when there are any: a vector is what some stretch of a
// part of a document embedded to, so the part is where it lives, and a name paired with
// its vectors is one value rather than two that must be checked against each other.
//
// # Resolved and provisional
//
// A chunk is RESOLVED when its part is known: the index holds that part, and the span is
// that part's own. It is PROVISIONAL when the part is not known: the whole document is
// the part, and all that is known is the line the position is on.
//
// The POSITION means the same thing in both states — span.StartLine, a 0-based line of
// the document — and is never rewritten. What resolution ADDS is the part, and with it
// the part's extent. An earlier shape had three spellings of the position (a byte offset
// from the document, the same offset from the part, and the span) of which two had no
// reader at all, and the state decided which was meaningful — the same
// two-meanings-one-value fault this series has been removing everywhere else.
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
// # One position, and it is a line
//
// Every position on this path is a 0-based line of the document, and it is one the
// scan that produced it already knew: the write-side scan records the line each term
// first occurs on, and the store records each part's line span with the vector. So which
// part a position falls in is a comparison against records the search already reads, no
// unit changes anywhere along the path, and nothing opens a file to find out — which is
// also what every consumer reports, so nothing converts at the far end either.
//
// # What it holds, and why only that
//
//   - the file — FileRef composed in, not subsumed: which document is a question the
//     search asks on its own (the result set is keyed by path, and Key is that path),
//     and which part of it is not;
//   - the part — the store's own name for a part, or the absence of a partition;
//   - the span — where it is, whose StartLine is the position, always;
//   - the text — what it SAYS, taken by whatever produced it at the moment it produced
//     it, because everything that names a position had the document open to name it.
//
// What is deliberately NOT here: any second spelling of the position (a byte offset into
// the document and the same offset measured from the part both lived here and neither
// had a reader outside a test), and any "whole document" alternative to a part — that is
// what provisional IS, and giving it a second spelling would put a reader back to
// guessing.
//
// # The chunk owns its vectors (2026-09-02, one chunk, several vectors)
//
// A part the embedder would not take whole is embedded as OVERLAPPING WINDOWS of its
// text — at the width the embedder accepts, each starting half a width after the last —
// and the chunk carries one vector per window. The chunk is still one unit: one row in
// the store, one candidate in a ranking, one row in an answer. What changes is only how
// its similarity to a question is measured — the best of its windows — and that decision
// is the chunk's own:
//
//   - a caller asks Meets and gets a number. The maximum is taken here, over a slice no
//     caller can see, so there is no caller that loops over the windows and none that
//     can forget to;
//   - the window that won is the chunk's REPRESENTATIVE from then on: Vector returns
//     its vector, and everything that takes a cosine between two chunks — MMR's
//     redundancy, spread's resemblance — takes it against that. Nothing outside the path
//     chooses it and nothing re-derives it: it is decided where the question meets the
//     chunk and travels with the chunk;
//   - WindowOffset is where the representative starts within the part, and Excerpt is
//     the passage grown outward from it — one index at a time toward whichever
//     neighbouring index scored higher, on the scores Meets kept (excerpt.go) — for
//     whatever serves the part's text;
//   - a chunk of ONE window answers all three identically, and no caller can branch on
//     how many windows a chunk has, because no caller can see.
//
// The store's encoder is the one thing that must see every window, and it reaches them
// through EachWindow. That is the hole the compiler cannot close, so
// TestNothingOutsideTheStoreWalksAChunksWindows holds that vectorindex.encodeChunk is its
// only caller in either module, and that document.Cosine — the chunk-to-chunk comparison
// — is called from the two pairwise stages and nowhere else, so a question meets a chunk
// through Meets alone.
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
	// part is which part of that document the position falls in, or the zero Part when
	// no partition is known. See Resolved.
	part Part
	// span is where this chunk is, and its StartLine IS the position — the one number
	// this whole path speaks, in both states. For a stored chunk it is the part's own
	// span, recorded with the part at land. For a provisional one only StartLine is
	// known: the line a scan named, with no extent to go with it, because this side
	// has no partition to take one from.
	span Span
	// windows is what this part embedded to: one window for a part the embedder took
	// whole, several for one it would not — each the vector of a stretch of the part's
	// text, with where that stretch starts. Empty for a chunk that carries no vector,
	// which is an ORDINARY state: a lexical hit, a substring match, a file the indexer
	// has not reached.
	//
	// It is UNEXPORTED and nothing hands it out. A caller asks the chunk for its
	// similarity to a question (Meets) and gets a number; the chunk takes the maximum
	// over these internally. There is no exported slice, no count and no index, so a
	// caller cannot iterate them and cannot forget to — see the type's doc, "The chunk
	// owns its vectors". The one reader that must see every window is the store's
	// encoder, through EachWindow, and a scan of both modules holds that it is the only
	// one.
	//
	// The slice is SHARED, never copied — the same rule every vector in it is under; see
	// vector.EvaluationVector.Values on what a caller owes.
	windows []Window
	// rep is which window REPRESENTS the chunk: the one whose vector Vector returns and
	// the one MMR's redundancy term and spread's resemblance take their cosine against.
	// It is settled where the question meets the chunk (Meets) and travels with the
	// chunk from there; it is 0 — the first window — for a chunk no question has met, and
	// for a one-window chunk it can be nothing else.
	rep int
	// scores is what every window scored against the question that met the chunk
	// (Meets): index-aligned with windows, scores[i] is windows[i]'s cosine, and nil for
	// a chunk no question has met. They are the numbers Meets computes to find the
	// maximum, KEPT rather than discarded, because the excerpt grows from the winner
	// toward whichever neighbouring index scored higher (Excerpt) and that comparison is
	// the chunk's own: nothing outside it measures again, and no exported slice, index or
	// accessor hands a score out.
	//
	// They are the QUESTION's and not the window's, which is why they are not on Window:
	// windows is shared, never copied, and a score written into it would be written by
	// whichever question met the chunk last. Written in Meets, copied by Worded, and
	// governed by the entry anchor's R9 everywhere else, as rep is.
	scores []float64
	// text is what this chunk SAYS: the words at the position it names, taken by
	// whatever produced it, at the moment it produced it.
	//
	// It is a constructor parameter and not a field filled later, because every
	// producer already has the document open when it names a position — the phrase
	// walk read it to find the match, the term retrieval reads it to show the part
	// its postings pointed at, the meaning retrieval reads the part it measured. A
	// field filled afterwards would need a second pass over documents that were
	// already in hand, and it would give the type a state ("named but not yet read")
	// that no producer is ever in.
	//
	// The one place it is legitimately empty is the store's decoder: an index record
	// holds a span and a vector and no words, so a chunk decoded from one carries
	// none. Such a chunk is a RECORD, not a candidate — a retrieval that offers it as
	// one builds it again through this constructor, with the text it read.
	text string
	// closed is whether the part's ends are marks its author made, so that an excerpt
	// of it does not grow past them (chunking.Chunk.Closed). It is a fact of the PART,
	// decided by the splitter and stored with the record, and it is the one thing a
	// consumer of the excerpt may ask about a boundary: never the format the part came
	// from, which nothing on this side is told. False for every provisional chunk — a
	// line with no extent has no ends to be closed at — and for every Markdown part.
	closed bool
}

// NewChunk names a position in a document, and which part that position falls in when
// the caller knows a partition.
//
// It is the one constructor for a POSITION — provisional or resolved — and what it
// builds carries the words at that position and NO vector: an empty window set stays the
// one spelling of "carries none", and the only constructor that puts a vector into a
// chunk is the store's, NewStoredChunk (which requires at least one). The 2026-08-14 wiring made that true by survey — no production caller
// passed one — and this signature makes it true by construction: a vector-carrying
// chunk IS a stored chunk.
//
//	NewChunk(f, Part{}, 36, text)   a provisional chunk: line 36 of the document —
//	                                the lexical half's state
//	NewChunk(f, p, 36, text)        the same position, against a named part
//
// What it can and cannot check, said plainly. It verifies that the file is named and
// that the line could be a position. It CANNOT verify that the document has that part
// or is that long — that would need the store and the document, and a vocabulary
// package that opened an index would drag persistence into every layer that speaks it
// (see search.Corpus for the same rule applied one layer up: a retrieval opens the
// store, the vocabulary does not).
func NewChunk(file *FileRef, part Part, line int, text string) (Chunk, error) {
	if file.Path() == "" {
		// nil and the zero FileRef alike: no document is named.
		return Chunk{}, ErrUnnamedChunk
	}
	if line < 0 {
		return Chunk{}, fmt.Errorf("%w: %q at line %d", ErrNegativeOffset, file.Path(), line)
	}
	return Chunk{file: file, part: part, span: Span{StartLine: line}, text: text}, nil
}

// Window is one stretch of a part's text as it was embedded: where it starts within the
// part, how long it is, and what it embedded to. It is the INPUT shape — what the write
// path hands NewStoredChunk and what the store's decoder rebuilds — and it is the only
// exported spelling of a window there is: a chunk takes a slice of them and never hands
// one back.
//
// Offset and Length are in bytes from the start of the part's SOURCE span, so
// Span.StartByte + Offset is a byte of the document. A part the embedder took whole has
// one window at Offset 0 covering the part.
type Window struct {
	Offset int
	Length int
	Vec    *vector.EvaluationVector
}

// NewStoredChunk is the decoder's constructor: part `ordinal` of a document, at the
// span the store recorded for it, carrying the vectors its windows embedded to. Its
// position is the span's own StartLine, because a stored chunk's position IS its part:
// the cosine that scores it is computed over the part, so the part's start is where the
// measurement is.
//
// At least one window is REQUIRED, and every window must carry a vector. A stored chunk
// is a chunk the index holds, and the index exists to hold vectors: a record with no
// usable vector is refused at decode, so a stored chunk without one is not a state this
// package represents. The first window starts where the part starts — a part the
// embedder took whole is one window at offset 0, and a part embedded as several has its
// first at 0 by construction — and the windows are in text order.
//
// closed is the part's own fact (see the field): whether its ends are marks the author
// made, which the splitter decided and the record carries. It is a parameter here and
// nowhere else, because this is the one road by which a stored fact enters a chunk.
//
// The slice is taken, not copied, on the same terms as the vectors in it.
func NewStoredChunk(file *FileRef, ordinal int, span Span, windows []Window, text string, closed bool) (Chunk, error) {
	if len(windows) == 0 {
		return Chunk{}, fmt.Errorf("%w: %q part %d has no vector to store", vector.ErrNilVector, file.Path(), ordinal)
	}
	for i, w := range windows {
		if w.Vec == nil {
			return Chunk{}, fmt.Errorf("%w: %q part %d window %d has no vector", vector.ErrNilVector, file.Path(), ordinal, i)
		}
		if w.Offset < 0 || w.Length < 0 {
			return Chunk{}, fmt.Errorf("%w: %q part %d window %d at offset %d, length %d",
				ErrNegativeOffset, file.Path(), ordinal, i, w.Offset, w.Length)
		}
		if i == 0 && w.Offset != 0 {
			return Chunk{}, fmt.Errorf("%w: %q part %d: its first window starts at %d, not where the part starts",
				ErrWindowOrder, file.Path(), ordinal, w.Offset)
		}
		if i > 0 && w.Offset < windows[i-1].Offset {
			return Chunk{}, fmt.Errorf("%w: %q part %d: window %d starts at %d, before window %d at %d",
				ErrWindowOrder, file.Path(), ordinal, i, w.Offset, i-1, windows[i-1].Offset)
		}
	}
	part, err := NewPart(ordinal)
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
	return Chunk{file: file, part: part, span: span, windows: windows, text: text, closed: closed}, nil
}

// Worded is this same chunk carrying the words its span covers — the same file, part,
// span, windows and representative, with the text a retrieval read for it.
//
// It exists because a chunk decoded from the store carries no words (see the text
// field), and the one that offers it as a candidate reads them later, once, for what
// survived the selection. Before a chunk could carry several vectors the retrieval rebuilt
// the chunk through NewStoredChunk with the one vector it could see; that would now build
// a one-window chunk out of a several-window one and lose which window won. So the words
// are added to the chunk as it stands, and nothing else about it moves — R9 holds that no
// function writes a chunk's fields, so this is a literal in a maker, like the constructors.
// The scores the question left on it travel too, by the same rule that every field does.
func (c Chunk) Worded(text string) Chunk {
	return Chunk{file: c.file, part: c.part, span: c.span, windows: c.windows, rep: c.rep, scores: c.scores, text: text, closed: c.closed}
}

// Meets is the chunk's similarity to a question — the best its windows score against what
// the question embedded to — and the chunk with the window that scored it as its
// representative.
//
// # The maximum is taken here and nowhere else
//
// A caller gets a number and a chunk. It cannot see the windows, so it cannot take the
// maximum itself, cannot take it over the wrong set and cannot forget to take it. A chunk
// of one window answers what vector.Cosine would answer for that vector, with itself as the
// representative, and the caller cannot tell — which is the point.
//
// A tie keeps the EARLIEST window, so the representative is reproducible from the chunk
// and the question alone. The refusals are vector.Cosine's, unchanged: a question with no
// vector, a width that does not match, a chunk with no windows — an error, never a
// number, and the chunk comes back as it was.
//
// # Every score is kept
//
// The number per window that finding the maximum computes is kept on the chunk that
// comes back (the scores field), index-aligned with the windows. It is what the excerpt
// grows by (Excerpt): from the winner toward whichever adjacent index scored higher.
// Nothing measures again to know that, and nothing outside the chunk reads the numbers.
// One allocation of a float per window, per meeting, is what keeping them costs beyond
// computing them.
func (c Chunk) Meets(q *vector.EvaluationVector) (Chunk, float64, error) {
	if len(c.windows) == 0 {
		return c, 0, vector.ErrNilVector
	}
	best, at := 0.0, -1
	scores := make([]float64, len(c.windows))
	for i := range c.windows {
		sim, err := vector.Cosine(q, c.windows[i].Vec)
		if err != nil {
			return c, 0, err
		}
		scores[i] = sim
		if at < 0 || sim > best {
			best, at = sim, i
		}
	}
	return Chunk{file: c.file, part: c.part, span: c.span, windows: c.windows, rep: at, scores: scores, text: c.text, closed: c.closed}, best, nil
}

// EachWindow calls fn for every window of this chunk, in text order.
//
// # This is for the store's encoder and for nothing else
//
// A record has to hold every window, and the encoder is the one reader that must see
// them all. Every other reader of a chunk asks it a question (Meets) and takes the answer;
// a reader that walked the windows itself would be re-deriving what the chunk decides,
// and the one that walked them and forgot would be the one added next. The compiler
// cannot close this hole, so TestNothingOutsideTheStoreWalksAChunksWindows holds that
// vectorindex.encodeChunk is its only caller in either module's production sources.
func (c Chunk) EachWindow(fn func(Window)) {
	for _, w := range c.windows {
		fn(w)
	}
}

// File is the document this position is in: the file's one shared reference — every
// chunk of a file returns the SAME pointer, which is what makes "one reference per
// file" checkable rather than promised. It is nil for the zero Chunk, and the
// reference's own accessors answer the names-nothing answers for nil.
func (c Chunk) File() *FileRef { return c.file }

// Part is which part of that document the position falls in, or the unknown part.
func (c Chunk) Part() Part { return c.part }

// Resolved reports whether this chunk names a part of a known partition. A false means
// the chunk is provisional — the whole document, offset from its start — which is the
// ordinary state of a candidate the term retrieval produced, because the partition is
// not a property of the document (see search.Corpus.Terms).
func (c Chunk) Resolved() bool { return c.part.Known() }

// Vector is the chunk's REPRESENTATIVE vector: what the window that answered the
// question embedded to — or, for a chunk no question has met, its first window's — or nil
// for a chunk that carries no vector, the ordinary state of a lexical hit or a substring
// match. Cosine judges nil itself, so a caller holding two chunks compares them without
// asking this first.
//
// It is ONE vector, and it is the one MMR and spread compare chunks by: the chunk's
// similarity to a question is Meets, never a cosine against this.
func (c Chunk) Vector() *vector.EvaluationVector {
	if len(c.windows) == 0 {
		return nil
	}
	return c.windows[c.rep].Vec
}

// WindowOffset is where the representative window starts within the part, in bytes from
// the part's own start. It is 0 for a chunk of one window — the part was embedded whole —
// and 0 for a chunk that carries no vector at all; a reader that needs to tell those
// apart asks Vector.
//
// It is the chunk's answer to a question that was asked of it, like the representative
// it belongs to: no consumer computes it, and there is nothing outside the chunk it could
// be computed from.
func (c Chunk) WindowOffset() int {
	if len(c.windows) == 0 {
		return 0
	}
	return c.windows[c.rep].Offset
}

// Span is where this chunk is: the part's own span when the chunk came from the store,
// and a StartLine with no extent when it is provisional. Its StartLine is THE position
// in both states. Coordinates, not a judgement — see the type.
func (c Chunk) Span() Span { return c.span }

// Text is what this chunk says: the words at the position it names, taken by whatever
// produced it. It is empty for a chunk decoded from an index record, which holds no
// words — see the field.
func (c Chunk) Text() string { return c.text }

// Closed reports whether this part's ends are marks its author made, so that an excerpt
// of it may not grow past them. It is the chunk's answer to the one boundary question a
// consumer of the excerpt may ask; a consumer is never told the part's format, and this
// is not it. False for a provisional chunk and for every Markdown part.
func (c Chunk) Closed() bool { return c.closed }

// Key is the file's path, which is a candidate's identity in a ranking. It is derived
// rather than stored, on the same reasoning that keeps Candidate.Key derived: a key
// beside the thing it names is one fact written twice.
func (c Chunk) Key() string { return c.file.Path() }

// names reports whether this chunk names a document at all. It is the zero value's one
// distinguishing property, and it is what the ranking's admission refuses on.
//
// It is unexported and returns a bool rather than an error because its callers supply
// the error themselves with the key they already have: the admission one layer up asks
// the same question through the Key it reads anyway
// (an empty Key IS a chunk that names nothing — one fact, already exported). An
// exported predicate would be a rule anybody could apply anywhere, which is the shape
// the search path spent four commits removing.
func (c Chunk) names() bool { return c.file.Path() != "" }
