package document

import (
	"path"
	"path/filepath"
	"strings"
	"time"
)

// FileRef identifies the file a chunk — and through it, a candidate — refers to.
//
// # What it holds, and why only that
//
// A path, and the one fact derived from it: the date written into its basename, parsed
// once, here, when the FileRef is constructed. Three other things were considered and
// rejected:
//
//   - namespace and project — fixed for the whole of a search (they are arguments to
//     SearchFilesHybrid), so they distinguish no two candidates in any ranking built
//     over these;
//   - the content hash the vector index stores per file (vectorindex.Store.FileHash)
//     — it exists and would say WHICH VERSION of the file was embedded, which is a
//     real question, but nothing downstream asks it and reading it costs one bbolt
//     lookup per candidate. A field nothing reads, paid for per candidate, is padding;
//   - the merged result's index — that is result provenance, not a property of the
//     file, and putting it here would recreate the coupling this type was widened to
//     remove.
//
// It is a struct rather than a bare string because a chunk referring to a file is a
// different claim from a chunk having a name, and because the two questions the
// ranking's directives kept running together — what this refers to, and how it is
// keyed — become one field and one accessor rather than two strings that can disagree.
//
// It is composed into Chunk (chunk.go) rather than subsumed by it: which document is a
// question the search asks on its own, and which part of it is not.
//
// # It is a reference: one per file, not one per record
//
// A file's chunks all refer to the same file, so they hold the same *FileRef — the
// value exists once per file, whatever the file's chunk count, and its cost (the
// parse, the path string, the struct itself) is bounded by the corpus's file count
// rather than its record count. NewFileRef returns the pointer; see it for what
// builds one, and what prevents one file's reference from reaching another file's
// chunks.
//
// # The date is parsed once, at construction
//
// The filename date is pure string work over the basename, and it used to be redone at
// every comparison — the librarian's ranking parses the same ≤limit basenames O(n log n)
// times per search. It is derived from the path, so it lives beside the path, computed
// by the one constructor. Nothing recomputes it: Date is a field read, and the parser
// (date.go) is unexported with NewFileRef as its only caller — a package-level parser
// anybody could run over any string would be a second route to the fact.
//
// # Absence is an answer, not an unattempted state
//
// A path with no parseable date answers Date with ok=false. That is a RECORDED fact —
// dated is written by the same constructor call that wrote the path and the date, from
// the same parse — not a sentinel: no date value means anything, and "" in a dateless
// FileRef is never read as a date because the discriminant is what callers ask.
//
// The parts cannot disagree because there is exactly one writer: the fields are
// unexported, NewFileRef sets all three from one parse, and no function may rewrite
// them afterwards (the entry anchor's R9 names path, date and dated). The only FileRef
// another package can build without NewFileRef is the zero value — and the zero value
// is not an unexamined state either: NewFileRef("") RETURNS the zero value, because
// the empty basename has no parseable date, so ("", false) is the parse's own answer
// for it. "Not yet examined" is therefore not a representable state of this type. A
// zero FileRef also names no file, which every chunk constructor refuses
// (ErrUnnamedChunk), so no candidate in any ranking holds a date nothing determined.
type FileRef struct {
	// path is the file's path within the project, in the same form the search and
	// the store use it. Read it through Path.
	path string
	// date is the normalized YYYY-MM-DD written into the basename, when there is
	// one. It is meaningful only when dated is true; read the pair through Date.
	// It is the label string and not a time: step 1 of the rule (doctime.Parse)
	// produces a DAY and a day is not an instant, so storing the label is storing
	// exactly what was derived, with no conversion to drift.
	date string
	// dated distinguishes "this basename carries no date" from nothing at all. It
	// is a discriminant with one writer, exactly as Part.known is: NewFileRef sets
	// it from the same parse that produced date, which is what makes the two agree.
	dated bool
	// landed is the instant the resolution found for this reference. It is NOT set
	// at construction and it is NOT derived from anything here — see Resolve.
	landed time.Time
	// found says the resolution came back with an instant. It is meaningful only
	// when resolved is true.
	found bool
	// resolved distinguishes "the resolution has not run for this reference" from
	// "it ran". Three states and no sentinel: not run, ran and found nothing, ran
	// and found this. A reference whose NAME carries a date is still unresolved,
	// because carrying a name date says nothing about this field.
	resolved bool
}

// Resolved is the instant the resolution found for this reference, and whether it has
// run at all.
//
// # The two facts do not share a field
//
// Date is what the document CALLS itself: a day, with no time of day, parsed from the
// basename at construction. This is what the record said: the instant its commit
// landed, to the second. They answer different questions and a reader that wanted one
// must never be handed the other, so they are two fields with two accessors.
//
// There are three states and none of them is a sentinel. `ran` false is NOT RESOLVED —
// nobody has asked. `ran` true with `found` false is "the resolution ran and came back
// with nothing", which is what stops it running a second time. Neither means "this
// document has no time": that fact has its own spelling elsewhere (storage/recency's
// unlanded key) and is not this type's business.
func (f *FileRef) Resolved() (landed time.Time, found, ran bool) {
	if f == nil {
		return time.Time{}, false, false
	}
	return f.landed, f.found, f.resolved
}

// Resolve records on this reference what the resolution found for it. It is the ONE
// mutation this type has, and it is deliberately not a construction-time value: the
// instant costs a record read, the rule only pays for it when the name cannot answer,
// and by then the reference exists.
//
// # It is write-once, and a miss counts
//
// The second call is ignored. That is not politeness — it is "do not resolve twice for
// the same document" made a property of the type rather than a discipline every caller
// has to keep: once a reference carries what was resolved, the value it carries cannot
// change under a reader that already read it.
//
// A resolution that found NOTHING is recorded too (found=false), for the same reason: a
// reference whose record has no answer would otherwise be looked up again by every
// comparison it took part in, which is exactly the per-comparison work the rule exists
// to avoid.
//
// # It cannot invent a time
//
// Nothing in this package calls it, and this type has no store, no reader and no handle
// with which to look an instant up. Whatever goes in came from the caller, and the one
// caller is the resolution (storage.resolve). That last part is CONVENTION, not
// mechanism: the method is exported because the resolution is in another package, and
// an exported setter can be called by anyone who can name a *FileRef. What is mechanism
// is that it can only be called once and that a *name* cannot end up here by accident —
// the parse (basenameDate, one line into doctime.Parse) is unexported, its one caller is
// NewFileRef, and NewFileRef writes date and dated, never these two.
func (f *FileRef) Resolve(landed time.Time, found bool) {
	if f == nil || f.resolved {
		return
	}
	f.landed, f.found, f.resolved = landed, found, true
}

// NewFileRef names a file by its path and parses the date out of its basename — once,
// here, for the lifetime of the value.
//
// It returns a POINTER, and the pointer is the point: a reference to a file is one
// thing per file, shared by every chunk of that file, so what this returns is the
// reference itself and holding it IS sharing it. The per-file boundaries build one —
// FileChunks for a stored file, the scan when its walk crosses into a file's key
// group, the embed path for the file it is indexing, the lexical half for a hit —
// and every chunk built from that file holds the same pointer. What keeps one
// file's reference out of another file's chunks is that each of those boundaries
// derives the reference from the file's own path right where the file is in hand,
// and that a FileRef cannot be re-pointed afterwards: no writer exists (unexported
// fields, one constructor, R9 — which the entry anchor extends to writes THROUGH
// the shared pointer).
//
// It cannot fail: any string is a path as far as this type is concerned (whether it
// names a real document is the store's question, and admission's), and a basename
// without a parseable date is an ordinary answer, not an error. *NewFileRef("") is
// the zero FileRef — names nothing, carries no date — and a chunk refuses it exactly
// as it refuses a nil reference.
func NewFileRef(path string) *FileRef {
	date, ok := basenameDate(path)
	return &FileRef{path: path, date: date, dated: ok}
}

// Path is the file's path within the project, in the same form the search and the
// store use it. On a nil reference — the zero Chunk's state — it answers "", the
// same names-nothing answer the zero FileRef gave when chunks held it by value.
func (f *FileRef) Path() string {
	if f == nil {
		return ""
	}
	return f.path
}

// Date is the normalized YYYY-MM-DD date written into the file's basename, and
// whether there is one. ok=false is a parsed answer — the basename carries no date —
// recorded when the FileRef was constructed; asking again re-reads the fields and
// never re-parses. On a nil reference it answers ("", false), which is the zero
// FileRef's own answer.
func (f *FileRef) Date() (date string, ok bool) {
	if f == nil {
		return "", false
	}
	return f.date, f.dated
}

// NormalizePath returns the slash-form within-project path with leading and trailing
// slashes removed and "." / ".." collapsed. "" / "." / "/" all map to "" (the root
// directory).
//
// It is the ONE declaration of that rule as of 2026-08-28. It was three, byte for byte
// identical, one in each of the packages that stores a path as a key:
// `internal/storage/catalog`, `internal/storage/index` and `internal/storage/vectorindex`.
// Each was unexported and each was written for the same reason — a key that differs only in
// a leading slash is a second entry for one document — and nothing kept them in step.
//
// The three copies happened to agree. That is not the same as being one rule: two of the
// three carried the doc comment and one carried none, and a fix to any of them would have
// left the other two answering the older question. The catalog's rows, the bolt index's
// keys and the vector index's file names are the same document's identity in three stores,
// so they are one rule by definition.
func NormalizePath(p string) string {
	p = filepath.ToSlash(p)
	p = strings.Trim(p, "/")
	if p == "" || p == "." {
		return ""
	}
	p = path.Clean(p)
	return strings.Trim(p, "/")
}
