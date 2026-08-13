package storage

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/stretchr/testify/require"
)

// lineConversionAllowed is the one function that may turn a byte offset into a line, and
// the file it must be in.
//
// Both halves matter, for the reason TestVectorsAreNeverWritten states about
// decodeChunk: a rule keyed on the name alone would let a lookalike elsewhere inherit
// the exemption.
var lineConversionAllowed = struct {
	fn   string
	file string
}{fn: "resolveLexicalLines", file: "hybrid_search.go"}

// TestOnePlaceConvertsAByteOffsetToALine is how "deferred means deferred, not repeated"
// is kept true.
//
// The lexical half hands out byte offsets; exactly one function turns one into a line,
// and it does so in a single loop over lexOrder. Everything after it consumes a
// ranking.Part, which carries the converted line and cannot be built without one — so
// there is nothing downstream holding a byte offset that could convert it a second time.
//
// What this adds over reading the code: a second conversion introduced later would be
// invisible in review — it would look like a helpful little helper — and would silently
// re-read documents the search had already read. The property being defended is a
// PERFORMANCE one, which is the kind that decays without a test.
//
// # Why one call site is enough to say no file is read twice
//
// A ranking holds a key once (Candidates.admit), and lexOrder comes from lexicalRank,
// which ranks a map of documents — so the paths in it are distinct. One loop over
// distinct paths, one os.ReadFile each. There is no cache to keep coherent, and that is
// the point: the structure is the guarantee.
func TestOnePlaceConvertsAByteOffsetToALine(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)

	var converters []string
	scanned := 0
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, perr := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, perr, name)
		scanned++

		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				id, ok := n.(*ast.Ident)
				if !ok || id.Name != "newline" {
					return true
				}
				where := fn.Name.Name
				if name != lineConversionAllowed.file || where != lineConversionAllowed.fn {
					converters = append(converters, fset.Position(id.Pos()).String()+" in "+where)
				}
				return true
			})
		}
	}
	require.GreaterOrEqual(t, scanned, 40,
		"the scan found %d source files under internal/storage; the walker is broken", scanned)
	require.Empty(t, converters,
		"only %s in %s may count newlines: a byte offset becomes a line once, where the document was read",
		lineConversionAllowed.fn, lineConversionAllowed.file)
}

// TestTheLineIsConvertedOncePerDocument is the behavioural half: the conversion asks for
// each document exactly once, because its input holds each path exactly once.
//
// It is asserted over a fixture where several candidates share a query term, which is
// the case a per-term or per-occurrence conversion would get wrong.
func TestTheLineIsConvertedOncePerDocument(t *testing.T) {
	s, st := lineFixture(t)

	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "beacon harbour", hybridCandidatePool)
	require.NotEmpty(t, lexOrder)

	seen := map[string]int{}
	for _, h := range lexOrder {
		seen[h.Path]++
	}
	for path, n := range seen {
		require.Equal(t, 1, n, "%s appears %d times in the half's output; a file would be read %d times", path, n, n)
	}

	pos := s.resolveLexicalLines(st, "ns", "proj", lexOrder)
	require.Len(t, pos, len(lexOrder),
		"one entry per candidate: one read each, and the map cannot hold two for one path")
}

// lineFixture is a project whose documents all match the query, so every one of them is
// a lexical candidate.
func lineFixture(t *testing.T) (*FSGitStorage, *vectorindex.Store) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	for i := 0; i < 5; i++ {
		_, err := s.Write(t.Context(), "sess", "ns", "proj", fmt.Sprintf("doc%d.md", i),
			"# title\n\nfiller\n\n# body\n\nthe beacon was rebuilt, and the harbour with it\n", nil)
		require.NoError(t, err)
	}
	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon harbour": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i := 0; i < 5; i++ {
		require.NoError(t, st.PutFileChunks(fmt.Sprintf("doc%d.md", i), []byte(fmt.Sprintf("doc%d.md", i)),
			[]vectorindex.ChunkVec{
				{Ordinal: 0, StartLine: 0, EndLine: 4, Vector: []float64{1, 0, 0, 0}},
				{Ordinal: 1, StartLine: 4, EndLine: 8, Vector: []float64{0, 1, 0, 0}},
			}))
	}
	s.setVectorProjectReady("ns", "proj")
	return s, st
}
