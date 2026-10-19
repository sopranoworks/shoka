package storage

import (
	"context"
	"testing"
)

// The write path, isolated.
//
// Moving work from every search to every write is the point of maintaining BM25's
// statistics in the index, and an unmeasured write cost is a claim rather than a result.
// So this measures exactly the hook the work was moved into — indexPut — against a
// project that already holds benchFiles documents, so the postings bucket is a realistic
// size and the B+tree a realistic depth.
//
// It REWRITES an existing path rather than creating a new one, deliberately: that is the
// expensive case and the one this change added. A creation only writes postings; a
// rewrite must also read the document's previous term set and delete the postings of
// every term that left. Benchmarking the cheap case would report the cost of the half
// that did not change.
//
// It calls indexPut and not Write. Write also appends to the WAL and wakes a committer,
// which is background work of a different subsystem that would dominate the number and
// vary with the queue's depth. indexPut has the same signature at every column measured,
// so this file compiles and runs unchanged at all of them.
// The number to compare across columns is this benchmark's own delta: at the earlier
// columns indexPut does no lexical work at all, so the difference IS everything this
// change added — the tokenisation, the previous-term-set read, the departed-posting
// deletes and the posting writes, together.
func BenchmarkIndexPut_Rewrite(b *testing.B) {
	s := benchDegradedFixture(b)
	content := []byte(benchDoc(benchFiles))
	const etag = "0000000000000000000000000000000000000000000000000000000000000000"

	// Establish the path first, so every measured iteration is a rewrite.
	s.indexPut("ns", "proj", "doc000.md", content, etag)

	b.ReportAllocs()
	for b.Loop() {
		s.indexPut("ns", "proj", "doc000.md", content, etag)
	}
}

// BenchmarkIndex_MovePair is the move's shape — disown the source, adopt the
// destination (move.go) — measured as one operation, because that is how a move pays for
// it. It is the worst write case: every posting of a document is deleted and then written
// again, with no survivor to skip.
func BenchmarkIndex_MovePair(b *testing.B) {
	s := benchDegradedFixture(b)
	content := []byte(benchDoc(benchFiles))
	const etag = "0000000000000000000000000000000000000000000000000000000000000000"

	b.ReportAllocs()
	for b.Loop() {
		s.indexDelete("ns", "proj", "fresh.md")
		s.indexPut("ns", "proj", "fresh.md", content, etag)
	}
}

// BenchmarkVectorScan_PerChunk is the loop that runs once per STORED CHUNK — every chunk
// of every file in the project, on every search — rather than once per candidate.
//
// It is measured on its own because that is where naming each stored vector could cost
// something: the scan pairs the query with benchFiles*benchChunksPerFile vectors, so a
// per-pairing cost lands here multiplied, and nowhere else does. The benchmark is
// byte-identical at every column; benchVectorScan in the shim absorbs the signature.
func BenchmarkVectorScan_PerChunk(b *testing.B) {
	// The SEMANTIC fixture, whose stored vectors sit near the query — so the scan's
	// similarity floor keeps results and the loop is measured with its output intact
	// rather than filtered away.
	s := benchSemanticFixture(b)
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
	for b.Loop() {
		if benchVectorScan(s, st, benchVecValues(qv), hybridCandidatePool) == 0 {
			b.Fatal("the scan returned nothing; the fixture is not exercising it")
		}
	}
}
