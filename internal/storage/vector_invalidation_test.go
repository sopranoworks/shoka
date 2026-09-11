package storage

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func rebuilds(s *FSGitStorage) int64 {
	_, _, _, _, _, reb := s.VectorCounters()
	return reb
}

// buildProject reconciles once (synchronously) to build the chunk index.
func buildProject(t *testing.T, s *FSGitStorage) {
	t.Helper()
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "# Heading\nsome body content", nil)
	require.NoError(t, err)
	s.reconcileProjectVectors(context.Background(), "ns", "proj")
	require.NotNil(t, s.vectorForRead("ns", "proj"), "index should be built")
}

// TestVectorInvalidation_Rebuilds proves a change in each invalidating BuildCondition
// forces a rebuild at the next reconcile.
//
// It used to hold a third case — "similarity floor change does NOT rebuild", the one
// query-time-only key — and that case is RETIRED 2026-09-04 (open.md H) with its
// reason: the key no longer exists. The store holds no similarity floor; how far from
// the question a document may sit is the caller's band, carried in the question and
// never a build condition, which the compiler now says rather than a test.
func TestVectorInvalidation_Rebuilds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorInvalidation_Rebuilds")()
	cases := []struct {
		name        string
		newCfg      func(emb *fakeEmbedder) *VectorIndexConfig
		wantRebuild bool
	}{
		{"max_bytes change rebuilds", func(e *fakeEmbedder) *VectorIndexConfig {
			return &VectorIndexConfig{Embedder: e, Model: "test-model", Dimensions: 4, MaxInputTokens: 9000}
		}, true},
		{"model_identity change rebuilds", func(e *fakeEmbedder) *VectorIndexConfig {
			return &VectorIndexConfig{Embedder: e, Model: "test-model", Dimensions: 4, ModelIdentity: "pinned-different"}
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, emb := setupVectorStore(t)
			buildProject(t, s)
			base := rebuilds(s)

			s.SetVectorConfig(tc.newCfg(emb))
			s.reconcileProjectVectors(context.Background(), "ns", "proj")

			if tc.wantRebuild {
				assert.Greater(t, rebuilds(s), base, "expected a rebuild")
			} else {
				assert.Equal(t, base, rebuilds(s), "expected NO rebuild")
			}
		})
	}
}

// TestVectorInvalidation_Downgrade: a store whose schema is newer than the running
// code (or otherwise unreadable) is treated as a mismatch and rebuilt, not served.
func TestVectorInvalidation_Downgrade(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorInvalidation_Downgrade")()
	s, _ := setupVectorStore(t)
	// Plant a store with a newer schema version at the project's path.
	p := s.vectorPath("ns", "proj")
	st, err := vectorindex.Create(p, "ns", "proj", "test-model", 4)
	require.NoError(t, err)
	require.NoError(t, st.PutMeta(map[string]string{vectorindex.MetaSchemaVersion: "3"}))
	require.NoError(t, st.Close())

	_, err = s.Write(context.Background(), "sess", "ns", "proj", "a.md", "# H\nbody", nil)
	require.NoError(t, err)
	base := rebuilds(s)

	s.reconcileProjectVectors(context.Background(), "ns", "proj")

	assert.Greater(t, rebuilds(s), base, "a newer-schema store must be discarded and rebuilt")
	// The rebuilt store is readable (current schema) and has the file.
	st2 := s.vectorForRead("ns", "proj")
	require.NotNil(t, st2)
	_, found, _ := st2.FileHash("a.md")
	assert.True(t, found)
}

// TestVectorInvalidation_ContentHashStaleness: an unchanged file is NOT re-embedded
// on a sweep (its content hash matches); an edited file IS.
func TestVectorInvalidation_ContentHashStaleness(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorInvalidation_ContentHashStaleness")()
	s, emb := setupVectorStore(t)
	buildProject(t, s)
	callsAfterBuild := emb.callCount()

	// Reconcile again with no changes: the file's hash matches → no new embed.
	s.reconcileProjectVectors(context.Background(), "ns", "proj")
	assert.Equal(t, callsAfterBuild, emb.callCount(), "unchanged file must not be re-embedded")

	// Edit the file, then reconcile: hash differs → re-embed.
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "a.md", "# Heading\nDIFFERENT body now", nil)
	require.NoError(t, err)
	s.reconcileProjectVectors(context.Background(), "ns", "proj")
	assert.Greater(t, emb.callCount(), callsAfterBuild, "edited file must be re-embedded")
}
