package tools

import (
	"context"
	"encoding/json"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingEmbedder returns a fixed vector and counts calls, so a test can assert
// exact mode makes NO embed call and hybrid makes exactly one.
type recordingEmbedder struct {
	mu    sync.Mutex
	calls int
}

func (e *recordingEmbedder) Embed(_ context.Context, _ string) (*vector.EvaluationVector, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.calls++
	return vector.New([]float64{1, 0, 0, 0})
}

func (e *recordingEmbedder) callCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.calls
}

func newSearchStorage(t *testing.T) (*storage.FSGitStorage, *recordingEmbedder) {
	t.Helper()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{})
	require.NoError(t, err)
	// Stop background workers (WAL) before t.TempDir's RemoveAll runs — without this
	// a post-Write worker races the temp-dir cleanup under -race -count=30
	// ("directory not empty"). Close is registered after TempDir, so it runs first.
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "proj"))
	emb := &recordingEmbedder{}
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	return s, emb
}

// TestSearchFilesHandler_DefaultUnchanged proves a default-parameter call is
// byte-identical to the pre-feature output (no match/similarity/degraded/notice)
// AND makes no embed call — even though semantic search is configured.
func TestSearchFilesHandler_DefaultUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHandler_DefaultUnchanged")()
	s, emb := newSearchStorage(t)
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	_, out, err := SearchFilesHandler(s)(context.Background(), nil,
		SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "beacon"})
	require.NoError(t, err)

	b, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, `{"matches":[{"path":"a.md","snippet":"beacon here"}]}`, string(b))
	assert.Equal(t, 0, emb.callCount(), "exact (default) mode must not embed")
}

// TestSearchFilesHandler_EmptyExactNotice: exact mode finding nothing, with
// semantic configured, adds the discoverability notice — and still no embed call.
func TestSearchFilesHandler_EmptyExactNotice(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHandler_EmptyExactNotice")()
	s, emb := newSearchStorage(t)

	_, out, err := SearchFilesHandler(s)(context.Background(), nil,
		SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "nothingmatchesthis"})
	require.NoError(t, err)
	assert.Empty(t, out.Matches)
	assert.False(t, out.Degraded)
	assert.NotEmpty(t, out.Notice)
	assert.Contains(t, out.Notice, "hybrid")
	assert.Equal(t, 0, emb.callCount(), "the empty-exact notice path must not embed")
}

// TestSearchFilesHandler_HybridRoutes: mode:"hybrid" routes to SearchFilesHybrid —
// it embeds the query exactly once, labels the exact match, and (with no document
// vector stored yet) reports similarity as nil, not degraded. The full
// similarity/provenance/ordering behavior over real vectors is covered
// deterministically in internal/storage (TestSearchFilesHybrid).
func TestSearchFilesHandler_HybridRoutes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHandler_HybridRoutes")()
	s, emb := newSearchStorage(t)
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	_, out, err := SearchFilesHandler(s)(context.Background(), nil,
		SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "beacon", SearchIn: "content", Mode: "hybrid"})
	require.NoError(t, err)
	require.Len(t, out.Matches, 1)
	assert.Equal(t, "exact", out.Matches[0].Match)
	assert.Nil(t, out.Matches[0].Similarity, "no document vector stored yet → nil, not 0.0")
	// The project's chunk index has not been built (no worker ran), so hybrid is in
	// the migration-degrade state: full exact matches, partial semantic, a notice.
	assert.True(t, out.Degraded, "chunk index not yet built → degraded/partial")
	assert.Equal(t, 1, emb.callCount(), "hybrid embeds the query exactly once")
}

// TestSearchFilesHandler_InvalidMode: an unknown mode is a tool error.
func TestSearchFilesHandler_InvalidMode(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchFilesHandler_InvalidMode")()
	s, _ := newSearchStorage(t)
	res, _, err := SearchFilesHandler(s)(context.Background(), nil,
		SearchFilesInput{Namespace: "ns", ProjectName: "proj", Query: "beacon", Mode: "bogus"})
	require.NoError(t, err)
	require.NotNil(t, res)
	assert.True(t, res.IsError)
}
