package storage

import (
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkLexicalParts isolates the ONE thing this change adds to the search: naming
// which part of each ranked document its BM25 score came from.
//
// It measures what lexicalHalf now does after the truncation — for each of the pool's
// hits, read the file, split it into heading-anchored parts and total the query's
// idf-weighted term mass per part — and nothing else, so the cost can be stated on its
// own rather than inferred from a difference between two whole searches.
//
// It exists only at the new tip: there is nothing to measure at the earlier two. The
// three timing columns are taken from worktrees that do not contain this file, so no
// column compiles a function the others do not.
func BenchmarkLexicalParts(b *testing.B) {
	s := benchDegradedFixture(b)
	projectPath, err := s.getProjectPath("ns", "proj")
	if err != nil {
		b.Fatalf("project path: %v", err)
	}
	stats, err := buildLexicalStats(projectPath)
	if err != nil {
		b.Fatalf("stats: %v", err)
	}
	ranked := lexicalRank(stats, benchQuery)
	if len(ranked) > hybridCandidatePool {
		ranked = ranked[:hybridCandidatePool]
	}
	if len(ranked) != hybridCandidatePool {
		b.Fatalf("the pool is %d, not %d — the fixture is not measuring a full pool", len(ranked), hybridCandidatePool)
	}
	// The read is inside the loop because it is inside lexicalHalf: the file is
	// re-read rather than carried over from the walk, and leaving it out would report
	// a cost the search does not pay.
	b.ReportAllocs()
	for b.Loop() {
		mass := stats.queryMass(lexicalTokens(benchQuery))
		for _, h := range ranked {
			data, rerr := os.ReadFile(filepath.Join(projectPath, filepath.FromSlash(h.Path)))
			if rerr != nil {
				b.Fatalf("read %s: %v", h.Path, rerr)
			}
			if lexicalParts(mass, string(data), 0) < 0 {
				b.Fatal("a part index below zero is impossible")
			}
		}
	}
}
