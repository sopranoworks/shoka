package storage

import (
	"context"
	"strings"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The AFTER shim: this file is the only part of the benchmark that differs between
// 8cb435c and the reverted tip. bench_revert_test.go is byte-identical at both.
//
// Two things are gone. There is no lexicalHalf to take a candidate filter — or a
// namespace — so the closure below raises a question the way the door does. And
// BenchmarkIndexedPathsScan_Revert, which lived here at 8cb435c, has no subject any
// more — IndexedPaths does not exist.

// hybridCandidatePool is the pool width the fixtures scan at. At the earlier columns
// it is storage's own production constant; the seat count moved into the path's package
// with the rest of the field, so at THIS column the name is supplied here — in the one
// file that is allowed to differ between columns — and the benchmark sources that use
// it stay byte-identical rather than a second production constant being kept in storage
// to drift from the first. The value is unchanged.
const hybridCandidatePool = 30

// benchLexicalHalfFunc binds the arguments that differ between the two commits. st is
// kept in the signature so bench_revert_test.go does not have to change; after the
// revert nothing in the term derivation consults the vector index.
//
// # What it drives now
//
// The term derivation, through the door's own entrance: a question raised of a corpus
// bound to the project, then Q.ToClex. There is no stage taking a namespace to bind
// any more, which is the whole of what this shim absorbs at this column — the earlier
// ones called s.lexicalHalf(namespace, project, query, pool) directly. The benchmark
// that calls it (BenchmarkLexicalHalf_Revert) stays byte-identical across columns.
func benchLexicalHalfFunc(s *FSGitStorage, st *vectorindex.Store) func(string, int) (search.C, map[string]float64, TermCoverage) {
	_ = st
	return func(q string, limit int) (search.C, map[string]float64, TermCoverage) {
		corpus := s.corpusFor("ns", "proj")
		question, err := search.Ask(corpus, q, "content", search.ModeHybrid, limit, "", "")
		if err != nil {
			return search.C{}, nil, TermCoverage{}
		}
		c, derr := question.ToClex()
		if derr != nil {
			return search.C{}, nil, TermCoverage{}
		}
		// At this column the coverage is no longer asked of the corpus: the term
		// retrieval reports it beside its stream and the SET carries it (search.C.cov),
		// reaching a reader only through MakeResult. The benchmark discards this value
		// (`set, _, _ :=`), and the WORK is unchanged either way — coverageOf still runs
		// inside the term retrieval that ToClex pulls — so the shim absorbs the change
		// by returning the zero rather than making an answer to read one field of it.
		return c, nil, TermCoverage{}
	}
}

// benchSearchFiles absorbs SearchFiles' signature the same way: the benchmark that
// calls it stays byte-identical across columns while the query became a Query and back
// to a string, the field's date range became two arguments, and the result became the
// path's own answer.
func benchSearchFiles(s *FSGitStorage, text, searchIn string) ([]SearchMatch, error) {
	res, serr := s.SearchFiles("ns", "proj", text, searchIn, "", "")
	return res.Matches, serr
}

// benchHybrid absorbs SearchFilesHybrid's signature: the date range arrived as two
// arguments at the door, and an unnarrowed search is two empty strings. Every benchmark
// that drives the door goes through this, so those benchmarks' sources stay
// byte-identical across columns.
func benchHybrid(s *FSGitStorage, ctx context.Context, query string, limit int) (HybridSearchResult, error) {
	return s.SearchFilesHybrid(ctx, "ns", "proj", query, "content", limit, "", "")
}

// benchBuildLexicalStats absorbs the fallback walk's signature: it takes the ordering-key
// lookup at this column and did not at the earlier ones. The lookup treats every document
// as not yet landed, which costs nothing and orders nothing — the benchmark that calls
// this (BenchmarkLexicalStats_Walk) measures the read-and-tokenise walk, not the order —
// so the work measured is the same work at every column and the benchmark's own source
// stays byte-identical.
func benchBuildLexicalStats(projectPath string) (*lexicalStats, error) {
	return buildLexicalStats(projectPath, unlandedOrders)
}

// benchResolveKey absorbs the name of the write path's key derivation. At THIS column it
// is the rule (storage.resolveAsRecorded: the name first, the record only when the name
// cannot answer); at the earlier one it is orderAsRecorded, which always read the record.
// That difference is the subject, which is why the benchmark's own source is
// byte-identical at both.
func benchResolveKey(s *FSGitStorage, rel string) string {
	return s.resolveAsRecorded("ns", "proj", rel).Key()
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
	ch, err := document.NewStoredChunk(document.NewFileRef("bench.md"), ordinal, document.Span{
		StartLine: startLine, EndLine: endLine, StartByte: sb, EndByte: eb,
	}, []document.Window{{Vec: ev}}, "", false)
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
	out, serr := s.vectorSearchChunks(st, q)
	if serr != nil {
		return 0
	}
	// The scan has no bound of its own any more — "closest" is an order over every
	// stored part — so the column's limit is applied here, in the file that absorbs
	// signature differences, and the benchmark measures the same work at both columns.
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return len(out)
}
