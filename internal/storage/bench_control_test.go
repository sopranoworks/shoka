package storage

import (
	"testing"
)

// The control, and the walk it used to be.
//
// The tokenizer yields each term's line, and the term table carries where each term was
// first seen, both inside buildLexicalStats. So the benchmark of it is a SUBJECT and is
// named for what it measures.
//
// A control has to be code the change does not touch. SearchFiles' walk takes its
// position from a lookup in the line starts recorded when the document landed, with an
// etag check that decides whether that record is a record of these bytes. So
// BenchmarkSubstringWalk is a SUBJECT too, and is named for what it measures.
//
// The control is BenchmarkLastCommitTimes_AllCommitted (bench_committimes
// _test.go): git commit times for a project's files, which the line lookup does not touch.
// Its numbers moving means the machine moved.
//
// Both are written to compile and run UNCHANGED across signature changes — via the shim,
// which absorbs them (SearchFiles takes a document.Query) so the loop below stays the
// same.

// BenchmarkSubstringWalk is the exact-substring walk: read every file, scan every byte,
// and name the line of the first match.
func BenchmarkSubstringWalk(b *testing.B) {
	s := benchDegradedFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		ms, err := benchSearchFiles(s, "beacon", "content")
		if err != nil {
			b.Fatalf("search: %v", err)
		}
		if len(ms) == 0 {
			b.Fatal("no matches — the walk is not walking a corpus that matches")
		}
	}
}

// BenchmarkLexicalStats_Walk is the whole-corpus term walk: read every file, tokenize
// it, count its terms. It is the hottest scan in the search.
func BenchmarkLexicalStats_Walk(b *testing.B) {
	s := benchDegradedFixture(b)
	projectPath, err := s.getProjectPath("ns", "proj")
	if err != nil {
		b.Fatalf("project path: %v", err)
	}
	b.ReportAllocs()
	for b.Loop() {
		st, serr := benchBuildLexicalStats(projectPath)
		if serr != nil {
			b.Fatalf("stats: %v", serr)
		}
		if st.n != benchFiles {
			b.Fatalf("walked %d documents, not %d — the benchmark is not measuring the corpus", st.n, benchFiles)
		}
	}
}
