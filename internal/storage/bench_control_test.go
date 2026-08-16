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
// A control has to be code the change does not touch. BenchmarkSubstringWalk_Control is
// SearchFiles: the same corpus, the same read of every file, the same scan of every
// byte. Its numbers moving means the machine moved.
//
// Both are written to compile and run UNCHANGED across signature changes — via the shim,
// which absorbs them (SearchFiles takes a document.Query) so the loop below stays the
// same.

// BenchmarkSubstringWalk_Control is the reference: the exact-substring walk.
func BenchmarkSubstringWalk_Control(b *testing.B) {
	s := benchDegradedFixture(b)
	b.ReportAllocs()
	for b.Loop() {
		ms, err := benchSearchFiles(s, "beacon", "content")
		if err != nil {
			b.Fatalf("search: %v", err)
		}
		if len(ms) == 0 {
			b.Fatal("no matches — the control is not walking a corpus that matches")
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
		st, serr := buildLexicalStats(projectPath)
		if serr != nil {
			b.Fatalf("stats: %v", serr)
		}
		if st.n != benchFiles {
			b.Fatalf("walked %d documents, not %d — the benchmark is not measuring the corpus", st.n, benchFiles)
		}
	}
}
