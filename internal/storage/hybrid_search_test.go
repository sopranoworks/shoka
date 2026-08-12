package storage

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// scriptedEmbedder returns a caller-specified vector per exact input text (default
// = zero vector, orthogonal to everything), so a test controls cosine similarity
// exactly. Used for the QUERY embedding; document vectors are Put directly.
type scriptedEmbedder struct {
	mu    sync.Mutex
	dims  int
	vec   map[string][]float64
	calls int
}

func (e *scriptedEmbedder) Embed(_ context.Context, text string) (*llm.EmbeddingVector, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	v, ok := e.vec[text]
	if !ok {
		v = make([]float64, e.dims)
	}
	return &llm.EmbeddingVector{Model: "test-model", Dimensions: e.dims, Values: v}, nil
}

func (e *scriptedEmbedder) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

// TestSearchFilesHybrid is the core two-axis proof: exact provenance + a real
// cosine per result (incl. exact matches, never a fake 1.0), a low-similarity
// exact match staying visible, a not-yet-embedded exact hit with nil similarity,
// the semantic floor excluding off-topic files, and the similarity-desc ordering.
func TestSearchFilesHybrid(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))

	write := func(path, content string) {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	// Query "beacon" → qv = [1,0,0,0].
	write("high.md", "beacon is the very topic here")            // exact + cos 1.0
	write("lowexact.md", "utterly unrelated wording but beacon") // exact + cos 0.0
	write("semantic.md", "conceptually the same theme entirely") // semantic only (no substring)
	write("offtopic.md", "nothing whatsoever to do with it")     // neither
	write("notembedded.md", "beacon shows up but is unindexed")  // exact, no vector stored

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	// Populate document vectors directly (no worker), controlling cosine vs qv.
	// One chunk per file so best-chunk == the file's single vector.
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	putVec := func(path string, v []float64) {
		require.NoError(t, st.PutFileChunks(path, []byte(path),
			[]vectorindex.ChunkVec{{Ordinal: 0, StartLine: 0, EndLine: 1, Vector: v}}))
	}
	putVec("high.md", []float64{1, 0, 0, 0})     // cos 1.0
	putVec("lowexact.md", []float64{0, 0, 0, 1}) // cos 0.0
	putVec("semantic.md", []float64{1, 0, 0, 0}) // cos 1.0
	putVec("offtopic.md", []float64{0, 0, 0, 1}) // cos 0.0
	// notembedded.md: intentionally no chunks.
	s.setVectorProjectReady("ns", "proj") // vectors populated directly; mark ready

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	require.False(t, res.Degraded)
	assert.Equal(t, 1, emb.callCount(), "the query must be embedded exactly once")

	byPath := map[string]SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
	}

	// Provenance labels.
	assert.Equal(t, "both", byPath["high.md"].Match, "exact AND a top semantic hit")
	assert.Equal(t, "exact", byPath["lowexact.md"].Match)
	assert.Equal(t, "semantic", byPath["semantic.md"].Match)
	assert.NotContains(t, byPath, "offtopic.md", "below the semantic floor and not an exact match")

	// A file the vector index does not hold is NOT EVALUATED. notembedded.md contains
	// the query as a literal substring and would score on BM25, and it is still absent:
	// it is not a candidate at all, so it is neither ranked nor returned. It used to be
	// returned here with a nil Similarity.
	assert.NotContains(t, byPath, "notembedded.md", "unindexed: not a candidate on any axis")

	// Two-axis: a low-similarity exact match is visible and distinguishable from an
	// on-topic hit — an exact match is NEVER given a fake 1.0.
	require.NotNil(t, byPath["lowexact.md"].Similarity)
	assert.InDelta(t, 0.0, *byPath["lowexact.md"].Similarity, 1e-9)
	require.NotNil(t, byPath["high.md"].Similarity)
	assert.InDelta(t, 1.0, *byPath["high.md"].Similarity, 1e-9)

	// Term-level scoring is the THIRD signal: every CANDIDATE containing "beacon"
	// carries a BM25 score, and the one that does not carries none.
	require.NotNil(t, byPath["high.md"].Lexical)
	require.NotNil(t, byPath["lowexact.md"].Lexical)
	assert.Nil(t, byPath["semantic.md"].Lexical, "no query term occurs in it")

	// Ordering is now RRF over the similarity ranking and the lexical ranking, and
	// that CHANGES this case deliberately: lowexact.md — which contains the term but
	// is semantically unrelated — moves ahead of semantic.md, which is on-topic but
	// contains no query term. Two signals agreeing beats one signal alone. That is
	// the trade term-level scoring exists to make, and it is what took the answering
	// document in the 2026-08-04 measurement from 2 of 13 phrasings into the result
	// list to 8. The two-axis principle is unaffected: every entry still carries its
	// own provenance and its own true (possibly 0.0) similarity, so a caller can
	// still tell "contains the word" from "is about the subject".
	require.Len(t, res.Matches, 3)
	paths := []string{res.Matches[0].Path, res.Matches[1].Path, res.Matches[2].Path}
	assert.Equal(t, []string{"high.md", "lowexact.md", "semantic.md"}, paths,
		"high.md leads on both signals; lowexact.md scores on both (a 0.0 cosine is "+
			"still a rank) and so precedes the single-signal entries; no CANDIDATE is dropped")
}

// TestSearchFilesHybrid_DegradesWhenNotConfigured: no classifier → exact-only,
// Degraded=true, a notice, and no similarity — never an error.
func TestSearchFilesHybrid_DegradesWhenNotConfigured(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	assert.True(t, res.Degraded)
	assert.NotEmpty(t, res.Notice)
	require.Len(t, res.Matches, 1)
	assert.Equal(t, "a.md", res.Matches[0].Path)
	assert.Nil(t, res.Matches[0].Similarity)
}

// TestSearchFilesHybrid_DegradesWhenEmbedFails: backend down (embed errors) →
// the INDEXED exact matches with Degraded=true, not an error and not empty.
//
// The embedder being down does not make an unindexed file evaluable: the index still
// exists and still says which files it holds. So b.md, which is written but not
// indexed, is absent from this route too.
func TestSearchFilesHybrid_DegradesWhenEmbedFails(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)
	_, err = s.Write(context.Background(), "sess", "ns", "proj", "b.md", "beacon there", nil)
	require.NoError(t, err)

	emb := newFakeEmbedder(4)
	emb.failAll = true
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	// a.md is indexed; b.md is not.
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("a.md", []byte("a.md"),
		[]vectorindex.ChunkVec{{Ordinal: 0, StartLine: 0, EndLine: 1, Vector: []float64{1, 0, 0, 0}}}))

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	assert.True(t, res.Degraded)
	assert.NotEmpty(t, res.Notice)
	require.Len(t, res.Matches, 1)
	assert.Equal(t, "a.md", res.Matches[0].Path)
	assert.Nil(t, res.Matches[0].Similarity, "the embed failed, so no cosine was computed")
}

// TestSearchMatch_JSON pins the additive, backward-compatible serialization: the
// exact-mode shape is unchanged, and Similarity as *float64 distinguishes "no
// vector" (absent) from a genuine 0.0 cosine (present).
func TestSearchMatch_JSON(t *testing.T) {
	b, err := json.Marshal(SearchMatch{Path: "a.md", Snippet: "x", Offset: 3})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","snippet":"x","offset":3}`, string(b))

	b, err = json.Marshal(SearchMatch{Path: "a.md"})
	require.NoError(t, err)
	assert.Equal(t, `{"path":"a.md"}`, string(b), "filename-only: omitempty drops snippet/offset and the new fields")

	zero := 0.0
	b, err = json.Marshal(SearchMatch{Path: "a.md", Match: "exact", Similarity: &zero})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","match":"exact","similarity":0}`, string(b), "a genuine 0.0 cosine is present, not dropped")

	b, err = json.Marshal(SearchMatch{Path: "a.md", Match: "exact"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"path":"a.md","match":"exact"}`, string(b), "nil similarity is absent")
}
