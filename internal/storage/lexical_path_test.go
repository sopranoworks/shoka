package storage

import (
	"context"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/ranking"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNoEmbeddingPathAppliesNoVectorRule is the assertion the two-type split exists
// to make possible.
//
// With no embedding model there is no vector arithmetic anywhere in the search, so
// there is nothing for a vector rule to protect and none is applied. The lexical
// half is a ranking.LexicalSearchCandidates, whose method set (enforced by
// TestAddIsTheOnlyWayIn's R8 in the ranking package) contains no operation that reads
// a vector — so this is not a promise about what the code does today, it is a
// property of the type that carries the result.
//
// What is checked here is the consequence a caller sees: every document BM25 ranked
// reaches the caller, in BM25's order, with BM25's score, and none of them carries an
// invented similarity. 8cb435c is the commit that broke exactly this.
func TestNoEmbeddingPathAppliesNoVectorRule(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("phrase.md", "the beacon harbour was rebuilt last spring")
	write("terms-many.md", "harbour, harbour, harbour and one more harbour, plus a beacon")
	write("terms-few.md", "a single mention of the harbour, nothing else here at all")
	write("unrelated.md", "mountain paths and the long walk between them")

	require.False(t, s.VectorConfigured(), "the fixture is the no-embedding path")

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon harbour", "content", 10)
	require.NoError(t, err)
	require.True(t, res.Degraded)
	require.Equal(t, "Semantic search is not configured; returning exact and term matches only.", res.Notice)

	got := map[string]SearchMatch{}
	for _, m := range res.Matches {
		got[m.Path] = m
		assert.Nil(t, m.Similarity, "%s carries a similarity on a path that computed none", m.Path)
	}
	require.Contains(t, got, "phrase.md", "the substring half reads the working tree and needs no vector")
	assert.Equal(t, "exact", got["phrase.md"].Match)
	require.Contains(t, got, "terms-many.md")
	require.Contains(t, got, "terms-few.md")
	require.NotContains(t, got, "unrelated.md", "BM25 scored it zero; it was never a candidate")

	// The order the caller gets is BM25's own, not a re-derivation: compare against
	// the half's output directly rather than against another ordering helper.
	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "beacon harbour", hybridCandidatePool)
	wantLexical := make([]string, 0, len(lexOrder))
	for _, h := range lexOrder {
		if h.Path != "phrase.md" { // the exact hit is not a lexical-only addition
			wantLexical = append(wantLexical, h.Path)
		}
		require.NotNil(t, got[h.Path].Lexical, "%s was ranked by BM25 and must carry its score", h.Path)
	}
	gotLexical := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		if m.Match == "lexical" {
			gotLexical = append(gotLexical, m.Path)
		}
	}
	require.Equal(t, wantLexical, gotLexical, "BM25's ranking is the result on this path")
}

// TestLexicalHalfIsUnconstrainedUntilItIsConverted follows one candidate through the
// seam the split introduced, with the vector index CONFIGURED, POPULATED and READY —
// the exact condition under which the removed admission rule used to fire.
//
// The half admits a document the index does not hold, because the lexical set has no
// vector rule to refuse it with. The conversion refuses it, because what comes after
// the conversion is MMR and a cosine. And the search still returns it, because being
// left out of a ranking is not being left out of a result. Three separate facts, one
// document, asserted in the order they happen.
func TestLexicalHalfIsUnconstrainedUntilItIsConverted(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("indexed.md", "a harbour beacon that the index already holds")
	write("unindexed.md", "another harbour beacon, never embedded at all")

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"harbour beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("indexed.md", []byte("indexed.md"),
		[]vectorindex.ChunkVec{{Ordinal: 0, StartLine: 0, EndLine: 1, Vector: []float64{1, 0, 0, 0}}}))
	s.setVectorProjectReady("ns", "proj")

	_, lexOrder, _ := s.lexicalHalf("ns", "proj", "harbour beacon", hybridCandidatePool)
	paths := make([]string, 0, len(lexOrder))
	for _, h := range lexOrder {
		paths = append(paths, h.Path)
	}
	require.Contains(t, paths, "unindexed.md", "BM25 reads the working tree")

	// 1. The half admits it. No vector, no objection.
	half := lexicalHalfCandidates(lexOrder, s.log())
	require.Contains(t, half.Keys(), "unindexed.md")
	require.Equal(t, len(lexOrder), half.Len(), "the lexical set refuses nothing BM25 ranked")

	// 2. The conversion refuses it, and hands it back rather than dropping it.
	vecs := map[string][]float64{"indexed.md": {1, 0, 0, 0}}
	ranked, unranked := ranking.FromLexicalSearchCandidates(half, func(k string) []float64 { return vecs[k] })
	require.Contains(t, ranked.Keys(), "indexed.md")
	require.NotContains(t, ranked.Keys(), "unindexed.md")
	require.Contains(t, unranked.Keys(), "unindexed.md",
		"a candidate the ranking cannot measure is returned, not discarded")

	// 3. The search returns it anyway, ranked by nothing, with no invented similarity.
	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "harbour beacon", "content", 10)
	require.NoError(t, err)
	byPath := map[string]SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
	}
	require.Contains(t, byPath, "unindexed.md")
	assert.Nil(t, byPath["unindexed.md"].Similarity)
	require.NotNil(t, byPath["unindexed.md"].Lexical)
	assert.Greater(t, *byPath["unindexed.md"].Lexical, 0.0)
	require.Contains(t, byPath, "indexed.md")
	require.NotNil(t, byPath["indexed.md"].Similarity)
}

// TestSemanticHalfRelevanceIsTheScansOwnSimilarity is the assertion that licenses
// recomputing the cosine in semanticHalfCandidates.
//
// The half is now built through ranking.CalcRelevanceBetween, so the ranking's
// relevance is a value the ranking computed rather than a number the search asserted.
// That is only a restructuring if the two numbers are the same number — and they are,
// exactly: vectorSearchChunksVecs returns a path's best-chunk similarity together with
// that same chunk's vector, and the two cosine loops accumulate the same products in
// the same order over the same operands.
//
// require.Equal on float64 is deliberate. A delta would pass while the two drifted,
// and drift is the thing being ruled out: the claim in the report is that no ordering
// and no similarity a caller sees changed, and an approximate equality would not
// support it.
func TestSemanticHalfRelevanceIsTheScansOwnSimilarity(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	const dims = 6
	query := []float64{0.31, -0.52, 0.11, 0.87, -0.04, 0.63}
	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{"beacon": query}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})

	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i := 0; i < 8; i++ {
		path := fmt.Sprintf("doc%d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", path, "a beacon and some other words here", nil)
		require.NoError(t, werr)
		chunks := make([]vectorindex.ChunkVec, 3)
		for c := range chunks {
			// Awkward on purpose: components of differing magnitude and sign, so a
			// summation order that differed anywhere would show up in the low bits.
			v := make([]float64, dims)
			for d := range v {
				v[d] = query[d]*float64(c+1)*0.37 + float64(d-i)*0.019 - 0.4
			}
			chunks[c] = vectorindex.ChunkVec{Ordinal: c, StartLine: c * 10, EndLine: c*10 + 9, Vector: v}
		}
		require.NoError(t, st.PutFileChunks(path, []byte(path), chunks))
	}
	s.setVectorProjectReady("ns", "proj")

	sem, vecs, err := s.vectorSearchChunksVecs(st, query, hybridCandidatePool)
	require.NoError(t, err)
	require.NotEmpty(t, sem, "the fixture must produce a semantic half to compare")

	half := semanticHalfCandidates(sem, vecs, query, s.log())
	require.Equal(t, len(sem), half.Len(), "every scan hit is ranked; none is refused")
	for _, r := range sem {
		require.Equal(t, r.Similarity, half.Relevance(r.Path),
			"%s: the recomputed cosine must be the scan's own, bit for bit", r.Path)
	}
}
