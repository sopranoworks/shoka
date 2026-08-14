package storage

import (
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/ranking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// benchLexicalHalfFunc binds lexicalHalf's arguments. st is kept in the signature
// for bench_revert_test.go; nothing in the lexical half consults the vector index.
func benchLexicalHalfFunc(s *FSGitStorage, st *vectorindex.Store) func(string, int) (map[string]float64, []lexicalHit, TermCoverage) {
	_ = st
	return func(q string, limit int) (map[string]float64, []lexicalHit, TermCoverage) {
		return s.lexicalHalf("ns", "proj", q, limit)
	}
}

// benchChunkVec builds one stored chunk record for the fixture, and is the second thing
// this shim exists for.
//
// The line span is the fixture's own synthetic one. A record also carries a BYTE
// span, and the construction, and only the construction, lives here.
//
// The span is derived from the document the same way the splitter derives it: the byte
// offset of the first source line, to one before the byte offset of the line after the
// last. A fixture that left it zero would resolve NOTHING, and the benchmark would
// measure a search that quietly skipped the work it is there to measure.
func benchChunkVec(doc string, ordinal, startLine, endLine int, v []float64) vectorindex.ChunkVec {
	starts := benchLineStarts(doc)
	clamp := func(n int) int {
		if n < 0 {
			return 0
		}
		if n > len(starts)-1 {
			return len(starts) - 1
		}
		return n
	}
	sl, el := clamp(startLine), clamp(endLine)
	if el <= sl {
		el = sl
	}
	sb, eb := starts[sl], starts[el]
	if eb > sb {
		eb-- // the separator the join does not include
	}
	return vectorindex.ChunkVec{
		Ordinal: ordinal, StartLine: startLine, EndLine: endLine,
		StartByte: sb, EndByte: eb, Vector: v,
	}
}

// benchLineStarts is chunking's own running sum, repeated here because the fixture must
// not depend on an unexported helper.
func benchLineStarts(doc string) []int {
	lines := strings.Split(doc, "\n")
	out := make([]int, len(lines)+1)
	n := 0
	for i, l := range lines {
		out[i] = n
		n += len(l) + 1
	}
	out[len(lines)] = n
	return out
}

// benchVectorScan runs the whole-corpus chunk scan — vector_store.go's ForEachChunk loop,
// which executes ONCE PER STORED CHUNK, not once per search — and is the third thing this
// shim exists for.
//
// The scan takes the query as a named value, so the wrapping happens here rather than in
// the benchmark that calls it.
func benchVectorScan(s *FSGitStorage, st *vectorindex.Store, qv []float64, limit int) int {
	q, err := ranking.NewEmbedding("query", qv)
	if err != nil {
		return 0
	}
	out, serr := s.vectorSearchChunks(st, q, limit)
	if serr != nil {
		return 0
	}
	return len(out)
}
