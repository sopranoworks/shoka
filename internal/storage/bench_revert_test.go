package storage

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Benchmarks for the 8cb435c revert. They exist to answer one question — did removing
// the candidate filter make anything slower — and they are built to be runnable
// UNCHANGED at 8cb435c and at the reverted tip. Everything that must differ between the
// two commits (lexicalHalf's signature, and IndexedPaths, which only exists at 8cb435c)
// lives in bench_revert_shim_test.go, which is the only file that differs.
//
// No embedder, no LLM, no reranker, no network: benchEmbedder is a pure function of its
// input string and the document vectors are written into the index directly.

const (
	// benchFiles is large enough that the per-search full scans are the dominant cost
	// and are therefore visible: buildLexicalStats reads every file on every search,
	// and the semantic half cosines every chunk. It is small enough that the fixture
	// builds in seconds, because it is rebuilt for every benchmark function.
	benchFiles = 500
	// benchChunksPerFile keeps the chunk scan (benchFiles*benchChunksPerFile vectors)
	// the same order of magnitude as a real project's.
	benchChunksPerFile = 3
	// benchDims is a realistic embedding width — the cosine loop's cost is per
	// dimension, so a toy width would understate the semantic half.
	benchDims = 768
	// benchDocWords gives each document ~2 KB of prose for the lexical walk to read
	// and tokenize.
	benchDocWords = 300

	benchQuery = "beacon lighthouse harbour signal"
)

// benchLCG is a deterministic 64-bit linear congruential generator. The fixture must be
// byte-identical between the two commits, so it cannot use math/rand's global state.
type benchLCG uint64

func (g *benchLCG) next() uint64 {
	*g = benchLCG(uint64(*g)*6364136223846793005 + 1442695040888963407)
	return uint64(*g)
}

func (g *benchLCG) float() float64 { return float64(g.next()>>11) / float64(1<<53) }

// benchEmbedder embeds a string as a deterministic function of its bytes. It is not a
// model and makes no call of any kind; it exists so SearchFilesHybrid has a query
// vector.
type benchEmbedder struct{ dims int }

func (e *benchEmbedder) Embed(_ context.Context, text string) (*llm.EmbeddingVector, error) {
	g := benchLCG(0)
	for _, b := range []byte(text) {
		g = benchLCG(uint64(g)*31 + uint64(b))
	}
	v := make([]float64, e.dims)
	for i := range v {
		v[i] = g.float()*2 - 1
	}
	return &llm.EmbeddingVector{Model: "bench-model", Dimensions: e.dims, Values: v}, nil
}

var benchVocab = strings.Fields(
	"beacon lighthouse harbour signal keeper lamp fog rock tide chart channel " +
		"pilot vessel lantern reef sound bell buoy watch shore current depth " +
		"anchor rope hull deck mast sail chain wave stone tower glass oil")

// benchDoc builds document i deterministically. Every fourth document contains the
// query's leading term, so the lexical half has a non-trivial ranking to produce and
// the exact-substring walk has real hits to filter.
func benchDoc(i int) string {
	g := benchLCG(uint64(i)*2654435761 + 1)
	var sb strings.Builder
	fmt.Fprintf(&sb, "# document %03d\n\n", i)
	for w := 0; w < benchDocWords; w++ {
		if w > 0 && w%12 == 0 {
			sb.WriteByte('\n')
		} else if w > 0 {
			sb.WriteByte(' ')
		}
		if i%4 == 0 && w%37 == 0 {
			sb.WriteString("beacon")
			continue
		}
		sb.WriteString(benchVocab[g.next()%uint64(len(benchVocab))])
	}
	sb.WriteByte('\n')
	return sb.String()
}

// benchFixture builds a project of benchFiles documents in a temp dir with a fully
// populated chunk-vector index, and returns the storage and that index. Every file is
// indexed, so the candidate filter at 8cb435c admits all of them: the benchmark
// compares the cost of the two code paths, not two different result sets.
func benchFixture(b *testing.B) (*FSGitStorage, *vectorindex.Store) {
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

	s.SetVectorConfig(&VectorIndexConfig{
		Embedder: &benchEmbedder{dims: benchDims}, Model: "bench-model",
		Provider: "bench", Dimensions: benchDims,
	})
	st, err := s.vectorFor("ns", "proj")
	if err != nil {
		b.Fatalf("vector store: %v", err)
	}
	g := benchLCG(12345)
	for i, p := range paths {
		chunks := make([]vectorindex.ChunkVec, benchChunksPerFile)
		for c := range chunks {
			v := make([]float64, benchDims)
			for d := range v {
				v[d] = g.float()*2 - 1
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
	return s, st
}

// BenchmarkSearchFilesHybrid_Revert measures the whole search end to end.
func BenchmarkSearchFilesHybrid_Revert(b *testing.B) {
	s, _ := benchFixture(b)
	ctx := context.Background()
	b.ReportAllocs()
	for b.Loop() {
		res, err := s.SearchFilesHybrid(ctx, "ns", "proj", benchQuery, "content", 10)
		if err != nil {
			b.Fatalf("search: %v", err)
		}
		if len(res.Matches) == 0 {
			b.Fatal("no matches — the fixture is not measuring a real search")
		}
	}
}

// BenchmarkLexicalHalf_Revert measures the BM25 half alone, because the removed
// `continue` changes how many documents are scored.
func BenchmarkLexicalHalf_Revert(b *testing.B) {
	s, st := benchFixture(b)
	half := benchLexicalHalfFunc(s, st)
	b.ReportAllocs()
	for b.Loop() {
		_, order, _ := half(benchQuery, hybridCandidatePool)
		if len(order) == 0 {
			b.Fatal("empty lexical ranking — the fixture is not measuring a real ranking")
		}
	}
}
