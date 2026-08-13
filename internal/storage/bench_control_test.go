package storage

import (
	"testing"
)

// A CONTROL benchmark.
//
// BenchmarkLexicalHalf_Revert isolates the BM25 half. lexicalHalf names each ranked
// hit's part, so that benchmark is a SUBJECT of that naming and cannot also be its
// reference.
//
// buildLexicalStats is the reference. It is the whole-corpus term walk, the hottest scan
// in the search, and the naming does not touch it: the naming runs after lexicalRank has
// truncated to the candidate pool. Its numbers moving means the machine moved.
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
