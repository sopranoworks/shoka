package storage

import "testing"

// The write path, by whether the document's NAME can place it.
//
// The ordering key a write puts in the postings comes from the rule for a document's
// time, and the rule's first step is free: a document whose basename carries a date is
// placed by that date and the commit-time record is never opened. A document whose name
// says nothing goes to the record. These two benchmarks are the same write on the same
// corpus, differing only in the filename, so the gap between them IS what step 2 costs on
// the write path.
//
// The two paths are the same length and tokenise identically — four tokens, the same
// lengths — because the filename is part of the document: it is tokenised into the
// document's terms and counted in its length, so a shorter or differently-shaped name
// would change how many postings the write moves and the pair would be measuring that
// instead. They differ in one thing only: 9999-99-99 is not a date any rule accepts
// (the year is past the parse's bound and the month and day are impossible), so the
// second name carries no date while looking exactly like one.
//
// Both rewrite an existing path, which is the expensive case (the previous term set must
// be read and the postings of every departed term deleted), and both call indexPut rather
// than Write for the reason BenchmarkIndexPut_Rewrite gives: Write also wakes a committer,
// whose work would dominate the number. indexPut has the same signature at every column
// measured, so this file compiles and runs unchanged at all of them.

const benchWriteEtag = "0000000000000000000000000000000000000000000000000000000000000000"

// BenchmarkIndexPut_RewriteNamed is a document whose basename carries a date: step 1
// answers and the record is not read.
func BenchmarkIndexPut_RewriteNamed(b *testing.B) {
	s := benchDegradedFixture(b)
	content := []byte(benchDoc(benchFiles))
	const path = "2026-08-19-note.md"
	s.indexPut("ns", "proj", path, content, benchWriteEtag)

	b.ReportAllocs()
	for b.Loop() {
		s.indexPut("ns", "proj", path, content, benchWriteEtag)
	}
}

// BenchmarkIndexPut_RewriteUnnamed is a document whose basename carries no date: the name
// cannot answer, so the record is read.
func BenchmarkIndexPut_RewriteUnnamed(b *testing.B) {
	s := benchDegradedFixture(b)
	content := []byte(benchDoc(benchFiles))
	const path = "9999-99-99-note.md"
	s.indexPut("ns", "proj", path, content, benchWriteEtag)

	b.ReportAllocs()
	for b.Loop() {
		s.indexPut("ns", "proj", path, content, benchWriteEtag)
	}
}

// BenchmarkResolveKey_Named and _Unnamed isolate the part of a write that the rule
// actually changes: deriving the ordering key the postings go under.
//
// The two indexPut benchmarks above measure it inside a bbolt write, where a few
// microseconds of key derivation sit under a millisecond of B+tree work — and where the
// two documents' keys land in different parts of every term's range, which moves the page
// behaviour and swamps the difference. These call the derivation and nothing else, so what
// separates them is step 1 answering versus step 2 reading the record.
func BenchmarkResolveKey_Named(b *testing.B) {
	s := benchDegradedFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		if s.resolveAsRecorded("ns", "proj", "2026-08-19-note.md").Key() == "" {
			b.Fatal("no key")
		}
	}
}

func BenchmarkResolveKey_Unnamed(b *testing.B) {
	s := benchDegradedFixture(b)
	// A path the record actually covers, so the undated case measures a HIT and not a
	// miss: a miss would skip the parse of the stored value and understate it.
	b.ReportAllocs()
	for b.Loop() {
		if s.resolveAsRecorded("ns", "proj", "doc001.md").Key() == "" {
			b.Fatal("no key")
		}
	}
}
