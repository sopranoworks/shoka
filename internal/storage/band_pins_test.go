package storage

// The band is the caller's, and it is the only cosine cut the product makes
// (2026-09-04, open.md H). Through the door — SearchFilesHybrid, the same call
// search_files makes — a search at loose returns candidates a search at strong does not,
// normal sits between, a request that names no band is a request at normal, and a band
// that is none of the three is refused.

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// bandFixture is four documents at four cosines to the query "beacon" → [1,0,0,0]:
// 1.0, 0.6, 0.3 and 0.0 — one above every band's floor, one that only strong declines,
// one that only loose admits, and one at the bottom of the scale. None contains the
// query as a substring and none shares a term with it, so every row is the meaning
// half's and the band is the only thing deciding it.
func bandFixture(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	docs := []struct {
		path, content string
		vec           []float64
	}{
		{"on.md", "the very topic, restated in its own words", []float64{1, 0, 0, 0}},
		{"near.md", "a neighbouring matter, related but not the same", []float64{0.6, 0.8, 0, 0}},
		{"far.md", "a distant subject with a passing connection", []float64{0.3, 0.9539392, 0, 0}},
		{"off.md", "nothing whatsoever about anything nearby", []float64{0, 0, 0, 1}},
	}
	for _, d := range docs {
		_, err := s.Write(context.Background(), "sess", "ns", "proj", d.path, d.content, nil)
		require.NoError(t, err)
	}
	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	qv, err := vector.New([]float64{1, 0, 0, 0})
	require.NoError(t, err)
	for _, d := range docs {
		require.NoError(t, st.PutFileChunks(d.path, []byte(d.path),
			[]document.Chunk{mustStoredChunk(t, d.path, 0, document.Span{
				StartLine: 0, EndLine: 1, StartByte: 0, EndByte: len(d.content),
			}, d.vec)}))
		// FIXTURE: the cosine each document carries against the query, quoted before
		// any band is asked.
		dv, verr := vector.New(d.vec)
		require.NoError(t, verr)
		cos, cerr := vector.Cosine(qv, dv)
		require.NoError(t, cerr)
		t.Logf("FIXTURE %s cosine to the query: %.4f", d.path, cos)
	}
	s.concludeVectorPass("ns", "proj", 0)
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")
	markComplete(t, s)
	return s
}

func bandRows(t *testing.T, s *FSGitStorage, band string) []string {
	t.Helper()
	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "", band)
	require.NoError(t, err)
	require.False(t, res.Degraded, "the fixture must exercise the meaning half, not a degrade")
	paths := make([]string, 0, len(res.Matches))
	for _, m := range res.Matches {
		require.Equalf(t, "semantic", m.Match, "%s: every row here is the meaning half's, so the band is the only thing deciding it", m.Path)
		paths = append(paths, m.Path)
	}
	sort.Strings(paths)
	return paths
}

// TestABandIsTheCallersAndLooseAdmitsWhatStrongDoesNot: strong ⊂ normal ⊂ loose, strictly
// at each step on this fixture, through the door.
func TestABandIsTheCallersAndLooseAdmitsWhatStrongDoesNot(t *testing.T) {
	s := bandFixture(t)
	strong := bandRows(t, s, string(search.BandStrong))
	normal := bandRows(t, s, string(search.BandNormal))
	loose := bandRows(t, s, string(search.BandLoose))
	t.Logf("strong=%v normal=%v loose=%v", strong, normal, loose)

	require.Subset(t, normal, strong, "a document strong admits, normal admits")
	require.Subset(t, loose, normal, "a document normal admits, loose admits")
	require.Greater(t, len(normal), len(strong), "a search at normal returns a candidate a search at strong does not")
	require.Greater(t, len(loose), len(normal), "a search at loose returns a candidate a search at normal does not")
	require.Equal(t, []string{"far.md", "near.md", "off.md", "on.md"}, loose,
		"loose is as loose as it can be: every document the index holds is a candidate, and the seats bound it")
}

// TestARequestThatNamesNoBandIsARequestAtNormal: "" and "normal" are one request, byte for
// byte over the rows; and a band that is none of the three is refused rather than defaulted.
func TestARequestThatNamesNoBandIsARequestAtNormal(t *testing.T) {
	s := bandFixture(t)
	require.Equal(t, bandRows(t, s, string(search.BandNormal)), bandRows(t, s, ""),
		"a request that names no band gets normal")

	_, err := s.SearchFilesHybrid(context.Background(), "ns", "proj", "beacon", "content", 10, "", "", "stronk")
	require.ErrorIs(t, err, search.ErrBand, "a band that is none of the three is an error, never silently the default")
}
