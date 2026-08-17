package document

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
	// It is the label string and not a time: the librarian's rule (filenameDate)
	// produces and compares labels, and storing the same domain is what keeps
	// parity with that rule comparable bit for bit, with no conversion to drift.
	date string
	// dated distinguishes "this basename carries no date" from nothing at all. It
	// is a discriminant with one writer, exactly as Part.known is: NewFileRef sets
	// it from the same parse that produced date, which is what makes the two agree.
	dated bool
}

// NewFileRef names a file by its path and parses the date out of its basename — once,
// here, for the lifetime of the value.
//
// It cannot fail: any string is a path as far as this type is concerned (whether it
// names a real document is the store's question, and admission's), and a basename
// without a parseable date is an ordinary answer, not an error. NewFileRef("") is the
// zero FileRef — names nothing, carries no date — which is the value every chunk
// constructor refuses.
func NewFileRef(path string) FileRef {
	date, ok := basenameDate(path)
	return FileRef{path: path, date: date, dated: ok}
}

// Path is the file's path within the project, in the same form the search and the
// store use it.
func (f FileRef) Path() string { return f.path }

// Date is the normalized YYYY-MM-DD date written into the file's basename, and
// whether there is one. ok=false is a parsed answer — the basename carries no date —
// recorded when the FileRef was constructed; asking again re-reads the fields and
// never re-parses.
func (f FileRef) Date() (date string, ok bool) { return f.date, f.dated }
