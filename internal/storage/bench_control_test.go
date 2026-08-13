package storage

import (
	"testing"
)

// A CONTROL, and it exists because this change took the previous one away.
//
// BenchmarkLexicalHalf_Revert was the control for the last three measurements: it
// isolates the BM25 half, and nothing those changes touched was in it, so a shift in
// its numbers was a shift in the machine rather than in the code. This change is inside
// lexicalHalf — it names each ranked hit's part — so that benchmark is now a SUBJECT and
// cannot also be the reference.
//
// buildLexicalStats is what takes its place. It is the whole-corpus term walk, the
// hottest scan in the search, and this change does not touch it: the naming runs after
// lexicalRank has truncated to the candidate pool, so the walk reads, tokenizes and
// counts exactly what it did before. Its numbers moving means the machine moved.
//
// It is written to compile and run UNCHANGED at 9b8177b, d4ab9f0 and the new tip, and
// it shares benchDegradedFixture with the no-embedder benchmark so the corpus is the
// same corpus.
func BenchmarkLexicalStats_Control(b *testing.B) {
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
			b.Fatalf("walked %d documents, not %d — the control is not measuring the corpus", st.n, benchFiles)
		}
	}
}
