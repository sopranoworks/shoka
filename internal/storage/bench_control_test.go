package storage

import (
	"testing"
)

// The control, and the walk it used to be.
//
// BenchmarkLexicalHalf_Revert was the control for three measurements, until a change
// landed inside lexicalHalf. BenchmarkLexicalStats_Control replaced it for one
// measurement, until a change landed inside buildLexicalStats — which is this one: the
// tokenizer now yields each term's line, and the term table carries where each term was
// first seen. So that benchmark is a SUBJECT now and is named for what it measures.
//
// A control has to be code the change does not touch, and the same thing has now happened
// to SearchFiles: the 2026-08-18 change ("one place makes a line") moved the walk's
// position from a count of the newlines before the match to a lookup in the line starts
// recorded when the document landed, and added the etag check that decides whether that
// record is a record of these bytes. So BenchmarkSubstringWalk is a SUBJECT too, and is
// named for what it measures rather than for a role it no longer has.
//
// The control for that change is BenchmarkLastCommitTimes_AllCommitted (bench_committimes
// _test.go): git commit times for a project's files, with not one line of it in the diff.
// Its numbers moving means the machine moved.
//
// Both are written to compile and run UNCHANGED across columns — via the shim, which
// absorbs signature changes (SearchFiles takes a document.Query since the string-half
// migration) so the loop below stays byte-identical.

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
// it, count its terms. It is the hottest scan in the search and it is a subject of this
// change, which is why it is no longer named a control.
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
