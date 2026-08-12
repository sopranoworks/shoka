package storage

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// A file with no vector index is not evaluated. Not in the lexical half, not in the
// semantic half, not as an exact substring match, not while the index is still
// building. These tests pin that at the surface, on the paths a candidate can enter by.

func unindexedFixture(t *testing.T) (*FSGitStorage, *vectorindex.Store) {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	write := func(p, body string) {
		t.Helper()
		_, err := s.Write(context.Background(), "sess", "ns", "proj", p, body, nil)
		require.NoError(t, err)
	}
	// indexed.md contains the term once. unindexed.md contains it three times in a
	// shorter document, so BM25 ranks it FIRST — it is not left out for being weak.
	write("indexed.md", "a beacon is mentioned here among other unrelated words")
	write("unindexed.md", "beacon beacon beacon")

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("indexed.md", []byte("indexed.md"),
		[]vectorindex.ChunkVec{{Ordinal: 0, StartLine: 0, EndLine: 1, Vector: []float64{1, 0, 0, 0}}}))
	// unindexed.md: deliberately no chunks.
	return s, st
}

// TestUnindexed_IsNotACandidateOnAnyAxis: unindexed.md contains the query as a literal
// substring AND outranks the indexed document on BM25. It is absent anyway, because
// being indexed is what makes a file a candidate — this is not a weak hit being cut.
func TestUnindexed_IsNotACandidateOnAnyAxis(t *testing.T) {
	s, _ := unindexedFixture(t)
	s.setVectorProjectReady("ns", "proj")

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)

	paths := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		paths = append(paths, m.Path)
	}
	assert.Equal(t, []string{"indexed.md"}, paths)

	// It really would have led the lexical half had it been a candidate: the same BM25
	// ranking over the same corpus, with every file admitted, puts it first.
	stats, err := buildLexicalStats(mustProjectPath(t, s))
	require.NoError(t, err)
	ranked := lexicalRank(stats, "beacon", allFiles)
	require.NotEmpty(t, ranked)
	assert.Equal(t, "unindexed.md", ranked[0].Path,
		"the fixture is only meaningful if the excluded file would have ranked first")
}

// TestUnindexed_ExcludedWhileTheIndexIsStillBuilding: the notice is kept, and it is what
// distinguishes "this project has nothing on the topic" from "the indexer has not
// reached it yet". The results themselves contain only evaluated files either way.
func TestUnindexed_ExcludedWhileTheIndexIsStillBuilding(t *testing.T) {
	s, _ := unindexedFixture(t) // vectorProjectReady deliberately NOT set

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	assert.True(t, res.Degraded, "a partial index is announced")
	assert.NotEmpty(t, res.Notice)
	require.Len(t, res.Matches, 1)
	assert.Equal(t, "indexed.md", res.Matches[0].Path)
}

// TestUnindexed_NoIndexAtAllMeansNoCandidates: a project whose index has not been
// created holds nothing, so nothing has been evaluated and nothing is returned. The
// caller is told, by the same notice.
func TestUnindexed_NoIndexAtAllMeansNoCandidates(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	assert.Empty(t, res.Matches)
	assert.True(t, res.Degraded)
	assert.NotEmpty(t, res.Notice)
}

// TestUnindexed_NotConfiguredKeepsEveryFile: with no vector search configured there is
// no index to consult and no hybrid evaluation to speak of. That route is the
// documented exact + term fallback and it still returns what it always did — the rule
// governs what a hybrid search evaluates, and here nothing evaluates anything.
func TestUnindexed_NotConfiguredKeepsEveryFile(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "beacon here", nil)
	require.NoError(t, err)

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10)
	require.NoError(t, err)
	require.Len(t, res.Matches, 1)
	assert.Equal(t, "a.md", res.Matches[0].Path)
	assert.True(t, res.Degraded)
}

// TestIndexedPaths_ZeroChunkFileIsNotIndexed: a filemeta entry records a chunk COUNT,
// and a file that produced none has an entry with a count of zero. Holding no vector is
// not being indexed, whatever filemeta says.
func TestIndexedPaths_ZeroChunkFileIsNotIndexed(t *testing.T) {
	s, st := unindexedFixture(t)
	require.NoError(t, st.PutFileChunks("empty.md", []byte("empty.md"), nil))

	paths, err := st.IndexedPaths()
	require.NoError(t, err)
	assert.True(t, paths["indexed.md"])
	assert.False(t, paths["empty.md"], "a filemeta entry with zero chunks holds no vector")

	all, err := st.FilePaths()
	require.NoError(t, err)
	assert.True(t, all["empty.md"], "FilePaths does include it — which is why IndexedPaths exists")
	assert.False(t, s.indexedFilter(st)("empty.md"))
}

func mustProjectPath(t *testing.T, s *FSGitStorage) string {
	t.Helper()
	p, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	return p
}
