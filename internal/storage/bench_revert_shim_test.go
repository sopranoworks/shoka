package storage

import (
	"context"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/ranking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The AFTER shim: this file is the only part of the benchmark that differs between
// 8cb435c and the reverted tip. bench_revert_test.go is byte-identical at both.
//
// Two things are gone. lexicalHalf no longer takes a candidate filter, so the closure
// below binds one argument fewer. And BenchmarkIndexedPathsScan_Revert, which lived
// here at 8cb435c, has no subject any more — IndexedPaths does not exist.

// benchLexicalHalfFunc binds the arguments that differ between the two commits. st is
// kept in the signature so bench_revert_test.go does not have to change; after the
// revert nothing in the lexical half consults the vector index.
//
// The closure's return is the half's own at this column: the candidate set first —
// the half returns its retrieval output as a ranking.LexicalSearchCandidates now —
// then the untruncated score map and the coverage. The one benchmark that
// destructures it (BenchmarkLexicalHalf_Revert) is forced to differ with it.
func benchLexicalHalfFunc(s *FSGitStorage, st *vectorindex.Store) func(string, int) (ranking.LexicalSearchCandidates, map[string]float64, TermCoverage) {
	_ = st
	return func(q string, limit int) (ranking.LexicalSearchCandidates, map[string]float64, TermCoverage) {
		qq, err := document.NewQuery(q, nil)
		if err != nil {
			return ranking.LexicalSearchCandidates{}, nil, TermCoverage{}
		}
		return s.lexicalHalf("ns", "proj", qq, limit)
	}
}

// benchSearchFiles absorbs SearchFiles' signature the same way: the benchmark that
// calls it stays byte-identical across columns while the query becomes a Query here.
func benchSearchFiles(s *FSGitStorage, text, searchIn string) ([]SearchMatch, error) {
	q, err := document.NewQuery(text, nil)
	if err != nil {
		return nil, err
	}
	return s.SearchFiles("ns", "proj", q, searchIn)
}

// benchChunkVec builds one stored chunk record for the fixture, and is the second thing
// this shim exists for.
//
// The line span is the fixture's own synthetic one, unchanged at every column. What
// differs by column is the record's own type: a ChunkVec at the earlier columns, a
// document.Chunk carrying its vector (norm settled at construction) at this one — so the
// construction, and only the construction, lives here. The name is a placeholder: the
// path a stored record answers to is PutFileChunks' argument (it lives in the bbolt
// key, and decode reads it from there), so what the fixture chunk carries is not read
// back and only has to be non-empty for the constructor.
//
// The span is derived from the document the same way the splitter derives it: the byte
// offset of the first source line, to one before the byte offset of the line after the
// last. A fixture that left it zero would resolve NOTHING, and the benchmark would
// measure a search that quietly skipped the work it is there to measure.
func benchChunkVec(doc string, ordinal, startLine, endLine int, v []float64) document.Chunk {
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
	ev, err := vector.New(v)
	if err != nil {
		panic(err)
	}
	ch, err := document.NewStoredChunk(document.FileRef{Path: "bench.md"}, ordinal, document.Span{
		StartLine: startLine, EndLine: endLine, StartByte: sb, EndByte: eb,
	}, ev)
	if err != nil {
		panic(err)
	}
	return ch
}

// benchEmbedder embeds a string as a deterministic function of its bytes. It is not a
// model and makes no call of any kind; it exists so SearchFilesHybrid has a query
// vector. It lives in the SHIM because the Embedder interface's return type is what
// changed at this column — the arithmetic that generates the values is identical at
// every column, so the vectors (and therefore the work measured) are too.
type benchEmbedder struct{ dims int }

func (e *benchEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	g := benchLCG(0)
	for _, b := range []byte(text) {
		g = benchLCG(uint64(g)*31 + uint64(b))
	}
	v := make([]float64, e.dims)
	for i := range v {
		v[i] = g.float()*2 - 1
	}
	return vector.New(v)
}

// benchStoredChunk is the type a fixture's stored chunk has AT THIS COLUMN — the
// ranking's own Chunk. Earlier columns' shims alias vectorindex.ChunkVec instead, so
// the bench files' fixture loops are byte-identical everywhere.
type benchStoredChunk = document.Chunk

// benchVecValues reads the raw values out of whatever the column's embedder returns —
// a method here, a field at the earlier columns.
func benchVecValues(qv *vector.EvaluationVector) []float64 { return qv.Values() }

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
// The scan's signature is what changed: it takes the query as the ranking's own value
// now (a Chunk holding an EvaluationVector), so the wrapping happens here and the
// benchmark that calls it is byte-identical at every column. Building the query chunk is
// once-per-search work at every column — naming it is a pointer wrap; the norm is the
// one traversal of the query vector each column's scan pays exactly once.
func benchVectorScan(s *FSGitStorage, st *vectorindex.Store, qv []float64, limit int) int {
	ev, err := vector.New(qv)
	if err != nil {
		return 0
	}
	q, err := queryEmbedding(benchQuery, ev)
	if err != nil {
		return 0
	}
	out, serr := s.vectorSearchChunks(st, q, limit)
	if serr != nil {
		return 0
	}
	return len(out)
}
