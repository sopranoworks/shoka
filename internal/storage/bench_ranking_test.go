package storage

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// A second benchmark, for the half the inherited fixture cannot reach.
//
// benchFixture (bench_revert_test.go) gives every chunk an independent pseudo-random
// vector, so its cosines against the query sit near 0 and essentially nothing clears
// vectorMinSim's 0.45 floor: the semantic half returns an empty (or near-empty) list
// and the end-to-end benchmark measures the lexical half plus the walk. That was fine
// for the 8cb435c revert, which touched neither half's shape. It is not fine for a
// change whose cost is per RANKED CANDIDATE in both halves.
//
// So this fixture aligns the document vectors with the query vector — every file's
// best chunk lands around cosine 0.9 — and the semantic half returns a full pool.
// Everything else is the same corpus, the same size, the same query and the same
// absence of any embedder, LLM, reranker or network call.
//
// Like bench_revert_test.go, this file is written to compile and run UNCHANGED at
// 9b8177b, so the two columns come from one source.
func benchSemanticFixture(b *testing.B) *FSGitStorage {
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
	paths := make([]string, benchFiles)
	for i := range paths {
		paths[i] = fmt.Sprintf("doc%03d.md", i)
		if _, werr := s.Write(ctx, "sess", "ns", "proj", paths[i], benchDoc(i), nil); werr != nil {
			b.Fatalf("write %s: %v", paths[i], werr)
		}
	}
	if !s.WaitForWAL(120 * time.Second) {
		b.Fatal("WAL did not drain")
	}

	emb := &benchEmbedder{dims: benchDims}
	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: emb, Model: "bench-model", Provider: "bench", Dimensions: benchDims,
	})
	qv, err := emb.Embed(ctx, benchQuery)
	if err != nil {
		b.Fatalf("query vector: %v", err)
	}
	st, err := s.vectorFor("ns", "proj")
	if err != nil {
		b.Fatalf("vector store: %v", err)
	}
	g := benchLCG(98765)
	for i, p := range paths {
		chunks := make([]vectorindex.ChunkVec, benchChunksPerFile)
		for c := range chunks {
			// The query vector plus a small per-chunk perturbation: a cosine well
			// above the floor, and different per chunk and per file, so the scan's
			// best-chunk choice and the ranking's ordering are both real work.
			v := make([]float64, benchDims)
			for d := range v {
				v[d] = qv.Values[d] + (g.float()*2-1)*0.35
			}
			chunks[c] = vectorindex.ChunkVec{
				Ordinal: c, StartLine: c*10 + 1, EndLine: c*10 + 10, Vector: v,
			}
		}
		if err := st.PutFileChunks(p, []byte(fmt.Sprintf("hash%03d", i)), chunks); err != nil {
			b.Fatalf("put chunks %s: %v", p, err)
		}
	}
	s.setVectorProjectReady("ns", "proj")
	return s
}

// BenchmarkSearchFilesHybrid_SemanticLive measures the whole search on a corpus
// where BOTH halves produce a full candidate pool.
func BenchmarkSearchFilesHybrid_SemanticLive(b *testing.B) {
	s := benchSemanticFixture(b)
	ctx := context.Background()

	// Guard the fixture rather than trusting it: a benchmark whose semantic half
	// silently returned nothing would report the same number as benchFixture and
	// look like a measurement.
	probe, err := s.SearchFilesHybrid(ctx, "ns", "proj", benchQuery, "content", 10)
	if err != nil {
		b.Fatalf("probe: %v", err)
	}
	semantic := 0
	for _, m := range probe.Matches {
		if m.Match == "semantic" || m.Match == "both" {
			semantic++
		}
	}
	if semantic == 0 {
		b.Fatal("no semantic matches — the fixture is not measuring the semantic half")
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
