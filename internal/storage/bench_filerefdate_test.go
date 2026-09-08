package storage

import (
	"context"
	"fmt"
	"testing"
	"time"
)

// The dated-basename corpus, for the 2026-08-15 fileref-carries-the-date directive.
//
// The scan's per-record work depends on the basename since the FileRef learned its
// date at construction: a dateless name is the parse's cheap path (every form is
// rejected without allocating) and a dated name is its expensive one (the leading
// form matches and the normalized label is built). BenchmarkVectorScan_PerChunk's
// corpus is doc%03d.md — dateless — so this fixture is the same corpus under dated
// names, and the pair brackets the parse's cost per stored record.
//
// Like every campaign benchmark on this branch, this file is byte-identical at both
// columns and touches only surface both columns have; at the base column the parse
// does not exist and the two benchmarks should read alike.
func benchDatedFixture(b *testing.B) *FSGitStorage {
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
		// The leading hyphenated form — the convention's own shape, and the form a
		// real reports/ tree carries. Every basename in this corpus parses.
		paths[i] = fmt.Sprintf("2026-08-%02d-doc%03d.md", i%28+1, i)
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
		chunks := make([]benchStoredChunk, benchChunksPerFile)
		for c := range chunks {
			v := make([]float64, benchDims)
			for d := range v {
				v[d] = benchVecValues(qv)[d] + (g.float()*2-1)*0.35
			}
			chunks[c] = benchChunkVec(benchDoc(i), c, c*10+1, c*10+10, v)
		}
		if err := st.PutFileChunks(p, []byte(fmt.Sprintf("hash%03d", i)), chunks); err != nil {
			b.Fatalf("put chunks %s: %v", p, err)
		}
	}
	s.concludeVectorPass("ns", "proj", 0, 0)
	return s
}

// BenchmarkVectorScan_DatedNames is BenchmarkVectorScan_PerChunk over the dated
// corpus: the same benchFiles*benchChunksPerFile records, every one of whose
// basenames carries a parseable leading date. The delta between this and the
// dateless scan, within a column, is what the dated form costs per record; the delta
// between columns is what naming each record's file costs at all.
func BenchmarkVectorScan_DatedNames(b *testing.B) {
	s := benchDatedFixture(b)
	st := s.vectorForRead("ns", "proj")
	if st == nil {
		b.Fatal("no vector store")
	}
	emb := &benchEmbedder{dims: benchDims}
	qv, err := emb.Embed(context.Background(), benchQuery)
	if err != nil {
		b.Fatalf("embed: %v", err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if benchVectorScan(s, st, benchVecValues(qv), hybridCandidatePool) == 0 {
			b.Fatal("the scan returned nothing; the fixture is not exercising it")
		}
	}
}
