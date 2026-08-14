package document

// FileRef identifies the file a chunk — and through it, a candidate — refers to.
//
// # What it holds, and why only that
//
// A path, and nothing else. Three things were considered and rejected:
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
type FileRef struct {
	// Path is the file's path within the project, in the same form the search and
	// the store use it.
	Path string
}
