package storage

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"math/rand"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/ranking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/stretchr/testify/require"
)

// The per-chunk scans read a stored vector once.
//
// ranking.MeasureAgainst exists so that they can; this is what keeps them using it.
// Reverting either loop to "name the vector, then compare it" would break no behaviour
// and no other assertion in this package — the number is identical, which
// ranking.TestOneTraversalIsBitIdenticalToTwo asserts to the bit — and would put a
// second full read of every 6 KB vector in the index back on every search.

// scanLoops are the functions that read EVERY stored chunk of a file or of a project.
// They are named individually rather than scanned for, because the property is about
// these loops and a rule phrased over the whole package would either be vacuous or would
// forbid NewEmbedding where it is correct — queryEmbedding and BestChunkFor both name a
// vector they keep, and neither is per-chunk work.
var scanLoops = []string{"vectorSearchChunks", "chunkVecsForPath"}

// TestTheScanNamesNoStoredVector is the caller-side half of the one-traversal anchor.
func TestTheScanNamesNoStoredVector(t *testing.T) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "vector_store.go", nil, 0)
	require.NoError(t, err)

	found := map[string]bool{}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok {
			continue
		}
		var name string
		for _, want := range scanLoops {
			if fn.Name.Name == want {
				name = want
			}
		}
		if name == "" || fn.Body == nil {
			continue
		}
		found[name] = true

		calls := map[string]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "ranking" {
					calls[sel.Sel.Name] = true
				}
			}
			return true
		})
		require.True(t, calls["MeasureAgainst"],
			"%s must measure a stored vector in one pass", name)
		require.False(t, calls["NewEmbedding"],
			"%s names a stored vector it does not keep; that is a second traversal of it", name)
		require.False(t, calls["Cosine"],
			"%s compares vectors it has already read; MeasureAgainst read them", name)
	}
	for _, want := range scanLoops {
		require.True(t, found[want],
			"%s is not in vector_store.go; the anchor is measuring nothing", want)
	}
}

// TestTheScanReturnsWhatNamingThenComparingReturned is the behavioural half, over a real
// store rather than over a pair of slices: the same chunk wins, with the same similarity
// bit for bit, and the same line span comes back with it.
//
// It computes the reference the long way — naming each stored vector, then comparing it
// — from the same records the scan reads, so a change to either side shows up as a
// disagreement rather than as two tests that were updated together.
func TestTheScanReturnsWhatNamingThenComparingReturned(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	const width = 96
	emb := &scriptedEmbedder{dims: width}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: width})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)

	// Vectors with components of mixed magnitude — five orders between the largest and
	// the smallest — so a sum whose grouping changed would show in the low bits, and all
	// pointing broadly the same way so every file clears the similarity floor and the
	// comparison is over a full result set rather than over whatever survived it.
	spread := func(seed, n int) []float64 {
		rng := rand.New(rand.NewSource(int64(seed)))
		v := make([]float64, n)
		for i := range v {
			v[i] = (1 + rng.NormFloat64()*0.4) * math.Pow(10, float64(i%5)-2)
		}
		return v
	}

	stored := map[string][]vectorindex.ChunkVec{}
	for f := 0; f < 6; f++ {
		path := "doc" + string(rune('a'+f)) + ".md"
		body := ""
		for c := 0; c < 4; c++ {
			body += "# part " + string(rune('0'+c)) + "\n\nthe beacon harbour, rebuilt\n\n"
		}
		_, werr := s.Write(context.Background(), "sess", "ns", "proj", path, body, nil)
		require.NoError(t, werr)

		chunks := make([]vectorindex.ChunkVec, 0, 4)
		for c := 0; c < 4; c++ {
			chunks = append(chunks, vectorindex.ChunkVec{
				Ordinal: c, StartLine: c * 4, EndLine: c*4 + 3,
				StartByte: c * 40, EndByte: c*40 + 40,
				Vector: spread(f*10+c, width),
			})
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
		stored[path] = chunks
	}
	s.setVectorProjectReady("ns", "proj")

	query, qerr := ranking.NewEmbedding("query", spread(99, width))
	require.NoError(t, qerr)

	// The reference: for each file, the best chunk found by naming every stored vector
	// and then comparing it — the two-pass path, kept here and nowhere in the source.
	type best struct {
		sim        float64
		start, end int
	}
	want := map[string]best{}
	for path, chunks := range stored {
		for _, c := range chunks {
			e, eerr := ranking.NewEmbedding(path, c.Vector)
			require.NoError(t, eerr)
			sim, cerr := ranking.Cosine(query, e)
			require.NoError(t, cerr)
			if b, ok := want[path]; !ok || sim > b.sim {
				want[path] = best{sim: sim, start: c.StartLine, end: c.EndLine}
			}
		}
	}
	require.Len(t, want, len(stored))
	// Non-vacuity: the files must not all score the same, or "the same chunk won" would
	// be satisfied by any chunk at all.
	distinct := map[float64]bool{}
	for _, b := range want {
		distinct[b.sim] = true
	}
	require.GreaterOrEqual(t, len(distinct), len(stored)-1,
		"the fixture's files score alike; a wrong winner would not be visible")

	got, serr := s.vectorSearchChunks(st, query, len(stored))
	require.NoError(t, serr)
	require.Len(t, got, len(stored), "every file scores; the floor is below any of them")
	for _, r := range got {
		w, ok := want[r.Path]
		require.True(t, ok)
		require.Equal(t, w.sim, r.Similarity,
			"%s: the scan's similarity must be the two-pass number exactly, not close to it", r.Path)
		require.Equal(t, w.start, r.StartLine, "%s: the same chunk won", r.Path)
		require.Equal(t, w.end, r.EndLine, "%s: the same chunk won", r.Path)
	}

	// And the per-path view, which is the other scan loop.
	for path, chunks := range stored {
		v := s.chunkVecsForPath(st, path, query, chunks[2].StartByte)
		require.True(t, v.Found)
		require.Equal(t, want[path].sim, v.Best.Similarity,
			"%s: chunkVecsForPath measures what vectorSearchChunks measures", path)
		require.True(t, v.Resolved)
		require.Equal(t, 2, v.At.Ordinal, "%s: the byte still resolves by comparison", path)
	}
}
