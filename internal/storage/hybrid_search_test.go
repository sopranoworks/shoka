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
	assert.Equal(t, "exact", byPath["notembedded.md"].Match)
	assert.Equal(t, "semantic", byPath["semantic.md"].Match)
	assert.NotContains(t, byPath, "offtopic.md", "below the semantic floor and not an exact match")

	// Two-axis: a low-similarity exact match is visible and distinguishable from an
	// on-topic hit — an exact match is NEVER given a fake 1.0.
	require.NotNil(t, byPath["lowexact.md"].Similarity)
	assert.InDelta(t, 0.0, *byPath["lowexact.md"].Similarity, 1e-9)
	require.NotNil(t, byPath["high.md"].Similarity)
	assert.InDelta(t, 1.0, *byPath["high.md"].Similarity, 1e-9)

	// Not-yet-embedded exact hit: similarity absent (nil), never a genuine 0.0.
	assert.Nil(t, byPath["notembedded.md"].Similarity)

	// Ordering: scored desc, then nil-similarity exact hits last.
	require.Len(t, res.Matches, 4)
	assert.ElementsMatch(t, []string{"high.md", "semantic.md"},
		[]string{res.Matches[0].Path, res.Matches[1].Path}, "the two 1.0 hits lead")
	assert.Equal(t, "lowexact.md", res.Matches[2].Path, "0.0 exact hit after the 1.0s")
	assert.Equal(t, "notembedded.md", res.Matches[3].Path, "nil-similarity exact hit last")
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
// exact matches with Degraded=true, not an error and not empty.
func TestSearchFilesHybrid_DegradesWhenEmbedFails(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	emb := newFakeEmbedder(4)
	emb.failAll = true
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	assert.True(t, res.Degraded)
	assert.NotEmpty(t, res.Notice)
	require.Len(t, res.Matches, 1)
	assert.Nil(t, res.Matches[0].Similarity)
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
