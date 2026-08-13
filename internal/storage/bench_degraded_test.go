package storage

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// A third benchmark, for the path the other two cannot reach.
//
// BenchmarkSearchFilesHybrid_SemanticLive and _Revert both configure a vector index, so
// both take the LIVE path and neither calls OrderHybrid at all. That was fine while the
// changes under measurement were on the live path. It is not fine for a change that
// deletes an implementation used ONLY on the degraded one (storage's fuseRRF), because
// those two benchmarks would report that deleting it changed nothing — which is true of
// them and not of the search.
//
// So this fixture configures NO embedder. SearchFilesHybrid then returns on its first
// degrade, and what it measures is the substring walk, the BM25 half, withLexical and
// OrderHybrid — which is where the fusion this change moved actually runs.
//
// Same corpus, same size, same query as the other two, and the same absence of any
// embedder, LLM, reranker or network call. Like them, it is written to compile and run
// UNCHANGED at 9b8177b.
func benchDegradedFixture(b *testing.B) *FSGitStorage {
	b.Helper()
	dir := b.TempDir()
	s, err := NewFSGitStorageWithOptions(dir, Options{})
	if err != nil {
		b.Fatalf("storage: %v", err)
	}
	b.Cleanup(func() { _ = s.Close() })
	if err := s.CreateProject("ns", "proj"); err != nil {
		b.Fatalf("create project: %v", err)
	}
	ctx := context.Background()
	for i := 0; i < benchFiles; i++ {
		if _, werr := s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("doc%03d.md", i), benchDoc(i), nil); werr != nil {
			b.Fatalf("write: %v", werr)
		}
	}
	if !s.WaitForWAL(120 * time.Second) {
		b.Fatal("WAL did not drain")
	}
	// No SetVectorConfig: this IS the fixture.
	return s
}

// BenchmarkSearchFilesHybrid_NoEmbedder measures the no-embedding path end to end.
func BenchmarkSearchFilesHybrid_NoEmbedder(b *testing.B) {
	s := benchDegradedFixture(b)
	ctx := context.Background()

	// Guard the fixture rather than trusting it: if this ever stopped degrading, the
	// benchmark would silently become a second copy of _Revert.
	probe, err := s.SearchFilesHybrid(ctx, "ns", "proj", benchQuery, "content", 10)
	if err != nil {
		b.Fatalf("probe: %v", err)
	}
	if !probe.Degraded {
		b.Fatal("the fixture is not on the no-embedding path")
	}
	lexical := 0
	for _, m := range probe.Matches {
		if m.Lexical != nil {
			lexical++
		}
	}
	if lexical == 0 {
		b.Fatal("no lexically scored matches — the fixture is not measuring the BM25 half or the fusion")
	}

	b.ReportAllocs()
	for b.Loop() {
		res, serr := s.SearchFilesHybrid(ctx, "ns", "proj", benchQuery, "content", 10)
		if serr != nil {
			b.Fatalf("search: %v", serr)
		}
		if len(res.Matches) == 0 {
			b.Fatal("no matches — the fixture is not measuring a real search")
		}
	}
}
