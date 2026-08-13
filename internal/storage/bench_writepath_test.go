package storage

import (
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
// expensive case. A creation only writes postings; a rewrite must also read the
// document's previous term set and delete the postings of every term that left.
//
// It calls indexPut and not Write. Write also appends to the WAL and wakes a committer,
// which is background work of a different subsystem that would dominate the number and
// vary with the queue's depth.
// The lexical work in the number is the tokenisation, the previous-term-set read, the
// departed-posting deletes and the posting writes, together.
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
