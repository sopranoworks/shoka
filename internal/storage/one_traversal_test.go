package storage

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"math"
	"math/rand"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The per-chunk scans read a stored vector once — and compute NOTHING the record
// already carries.
//
// The norm is settled when a vector is created (the embedder's answer, the decoder's
// read) and stored in the record, so the scan's per-chunk work is the dot product and
// a division per window, and the maximum over them: document.Chunk.Meets, the one
// comparison a question makes of a chunk. Reverting either loop to a form that
// re-derives a norm — naming the raw values, or a fused pass that re-sums them — would
// break no behaviour and no other assertion in this package (the number is identical,
// which pkg/vector's TestCosineIsBitIdenticalToTheSettledNormForm asserts to the bit)
// and would put a second accumulation over every stored vector in the index back on
// every search.
//
// RESTATED 2026-09-02 (one chunk, several vectors). It used to require that each loop
// call document.Cosine — "the one comparison" — and forbid vector.Cosine. A chunk now
// carries one vector per window and its similarity is the maximum over them, taken
// INSIDE the chunk (document.Chunk.Meets) so that no loop outside it iterates the
// windows or can forget to. So the one comparison a scan makes is Meets, and a scan that
// called document.Cosine on a chunk would be comparing the question against ONE window —
// the representative some earlier question chose, or the first — and silently scoring a
// several-window chunk by the wrong vector. The prohibition is the same as before, one
// level down: nothing in these loops names a component, a norm or a window.

// scanLoops are the functions that read EVERY stored chunk of a file or of a project.
// They are named individually rather than scanned for, because the property is about
// these loops and a rule phrased over the whole package would either be vacuous or
// would forbid vector.New where it is correct — queryEmbedding's input was made by
// one, once per search, and that is not per-chunk work.
var scanLoops = []string{"vectorSearchChunks", "chunkVecsForPath"}

// TestTheScanComputesNoNorm is the caller-side half of the stored-norm anchor.
func TestTheScanComputesNoNorm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheScanComputesNoNorm")()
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
				if pkg, ok := sel.X.(*ast.Ident); ok && (pkg.Name == "ranking" || pkg.Name == "vector" || pkg.Name == "document") {
					calls[pkg.Name+"."+sel.Sel.Name] = true
				}
				// A method call on a chunk — `c.Meets(…)` — is named by its method,
				// since the receiver is a local whose type the parser does not know.
				if sel.Sel.Name == "Meets" {
					calls["Chunk.Meets"] = true
				}
			}
			return true
		})
		require.True(t, calls["Chunk.Meets"],
			"%s must ask the chunk its similarity (Meets); the maximum over a chunk's windows is the chunk's own", name)
		require.False(t, calls["document.Cosine"],
			"%s compares the question against ONE of a chunk's vectors; a chunk of several windows is then scored by the wrong one", name)
		require.False(t, calls["vector.Cosine"],
			"%s reaches past the chunk; the one comparison a question makes of a chunk is Meets", name)
		require.False(t, calls["vector.New"],
			"%s re-derives a norm the record already carries; that is the accumulation the stored norm removed", name)
		require.False(t, calls["vector.Decoded"],
			"%s re-materialises a vector the store already decoded", name)
		require.False(t, calls["ranking.NewChunk"] || calls["ranking.NewStoredChunk"] ||
			calls["document.NewChunk"] || calls["document.NewStoredChunk"],
			"%s builds a chunk per stored record; the store's decode already did", name)
	}
	for _, want := range scanLoops {
		require.True(t, found[want],
			"%s is not in vector_store.go; the anchor is measuring nothing", want)
	}
}

// TestTheScanReturnsWhatRecomputingTheNormWouldReturn is the behavioural half, over a
// real store rather than a pair of slices: the similarity the scan reports through the
// STORED norm is bit-identical to a reference that re-derives everything from the raw
// component values — sum of squares, square root, dot product, division, in the same
// order the producers use. Same winning chunk, same line span, zero tolerance on the
// float.
//
// It computes the reference the long way from the same records the scan reads, so a
// change to either side shows up as a disagreement rather than as two tests that were
// updated together.
func TestTheScanReturnsWhatRecomputingTheNormWouldReturn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheScanReturnsWhatRecomputingTheNormWouldReturn")()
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

	query := spread(1, width)
	stored := map[string][][]float64{}
	for f := 0; f < 6; f++ {
		path := string(rune('a'+f)) + ".md"
		chunks := make([]document.Chunk, 0, 4)
		vals := make([][]float64, 0, 4)
		for c := 0; c < 4; c++ {
			v := spread(100+f*10+c, width)
			vals = append(vals, v)
			chunks = append(chunks, mustStoredChunk(t, path, c,
				document.Span{StartLine: c * 10, EndLine: c*10 + 9}, v))
		}
		stored[path] = vals
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.concludeVectorPass("ns", "proj", 0, 0)

	// The reference: every quantity re-derived from the raw values, in the producers'
	// own order — ascending-index sums, one sqrt per vector, dot/(|a|·|b|).
	refCosine := func(a, b []float64) float64 {
		var dot, sqA, sqB float64
		for i := range a {
			dot += a[i] * b[i]
		}
		for _, v := range a {
			sqA += v * v
		}
		for _, v := range b {
			sqB += v * v
		}
		return dot / (math.Sqrt(sqA) * math.Sqrt(sqB))
	}
	wantBest := func(vals [][]float64) (int, float64) {
		bestC, bestSim := -1, 0.0
		for c, v := range vals {
			sim := refCosine(query, v)
			if bestC < 0 || sim > bestSim {
				bestC, bestSim = c, sim
			}
		}
		return bestC, bestSim
	}

	q := queryEmbeddingFor(t, query)
	got, serr := s.vectorSearchChunks(st, q)
	require.NoError(t, serr)
	require.Len(t, got, len(stored), "every file must clear the floor, or the comparison is partial")

	sims := map[string]float64{}
	for _, r := range got {
		sims[r.Path] = r.Similarity
		bestC, bestSim := wantBest(stored[r.Path])
		require.Equal(t, math.Float64bits(bestSim), math.Float64bits(r.Similarity),
			"%s: the stored-norm cosine must be bit-identical to re-deriving everything (%v vs %v)",
			r.Path, bestSim, r.Similarity)
		require.Equal(t, bestC*10, r.StartLine, "%s: the same chunk must win", r.Path)
	}

	// Non-vacuity: the fixture distinguishes files, or the equality above proves less
	// than it reads.
	distinct := map[float64]bool{}
	for _, sim := range sims {
		distinct[sim] = true
	}
	require.Greater(t, len(distinct), 1, "the fixture's files all scored alike; strengthen it")

	// And the per-path read agrees with the corpus scan, through the same records.
	for path, vals := range stored {
		v := s.chunkVecsForPath(st, path, q, document.Chunk{})
		require.True(t, v.Found)
		_, bestSim := wantBest(vals)
		require.Equal(t, math.Float64bits(bestSim), math.Float64bits(v.Best.Similarity), "%s via chunkVecsForPath", path)
	}
	_ = context.Background
}
