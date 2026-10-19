package storage

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/require"
)

// What a caller sees when the query's vector is unusable.
//
// # The fault these pin
//
// storage.cosineSimilarity took two raw slices and had no way to say "not comparable"
// other than returning a number, so it returned 0 — and that 0 reached the caller as a
// measured Similarity on every exact match. A zero cosine is a true and useful answer
// (orthogonal vectors), which is precisely why it must not also mean "this comparison did
// not happen". It is the same shape as the unread zero chunk and the (float64, bool) this
// series removed: one value carrying two meanings, one of them fabricated.
//
// These assert the fix at the CALLER's level — what SearchFilesHybrid returns — and not
// merely that an error appears somewhere inside the ranking.

// brokenEmbedder answers with a vector of a chosen shape. It stands for every way a
// backend can answer successfully and uselessly: a truncated response, a model swapped
// underneath, a proxy returning an empty array.
//
// The constructor inside the interface's contract now decides what those answers
// become: an empty or all-zero vector cannot BE a *vector.EvaluationVector, so those
// rows reach the search as an embed error — the same degrade, decided where the value
// would have been made. A wrong-width vector is perfectly constructible (width is a
// property of the pair) and still fails at every comparison; (nil, nil) is still the
// interface-permitted answer nothing shipped produces.
type brokenEmbedder struct {
	values []float64
	nilVec bool
}

func (e *brokenEmbedder) Embed(context.Context, string) (*vector.EvaluationVector, error) {
	if e.nilVec {
		return nil, nil
	}
	return vector.New(e.values)
}

// malformedQueryFixture is a project with one embedded file, so a similarity IS available
// for any query that can be compared — which is what makes its absence meaningful.
func malformedQueryFixture(t *testing.T, emb llm.Embedder) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "sess", "ns", "proj", "beacon.md",
		"the beacon harbour was rebuilt last spring", nil)
	require.NoError(t, err)

	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("beacon.md", []byte("beacon.md"),
		[]document.Chunk{mustStoredChunk(t, "beacon.md", 0,
			document.Span{StartLine: 0, EndLine: 1, StartByte: 0, EndByte: 42},
			[]float64{1, 0, 0, 0})}))
	s.concludeVectorPass("ns", "proj", 0, 0)
	return s
}

// TestAMalformedQueryReportsAbsenceNotZero is §3's requirement at the caller's level.
//
// Each case is a query vector that cannot be compared to what the store holds. In every
// one the file must still be RETURNED — the substring and BM25 halves need no vector, and
// the contract says a substring match is never dropped — and it must carry NO similarity.
// A nil Similarity is a distinguishable absence; a *float64 pointing at 0.0 is a
// measurement that never happened.
func TestAMalformedQueryReportsAbsenceNotZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAMalformedQueryReportsAbsenceNotZero")()
	for _, tc := range []struct {
		name string
		emb  llm.Embedder
		// degraded says whether the fault is visible before the scan (the query has no
		// vector at all) or only at the comparison (it has one, of the wrong width).
		degraded bool
	}{
		{"a vector of the wrong width", &brokenEmbedder{values: []float64{1, 0}}, false},
		{"an empty vector", &brokenEmbedder{values: []float64{}}, true},
		{"an all-zero vector", &brokenEmbedder{values: []float64{0, 0, 0, 0}}, true},
		{"no vector at all", &brokenEmbedder{nilVec: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := malformedQueryFixture(t, tc.emb)

			res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
				"beacon harbour", "content", 10, "", "")
			require.NoError(t, err, "a malformed query must not fail the search")

			byPath := map[string]SearchMatch{}
			for _, m := range res.Matches {
				byPath[m.Path] = m
			}
			require.Contains(t, byPath, "beacon.md",
				"the substring and term halves need no vector; the file is still found")

			for _, m := range res.Matches {
				require.Nil(t, m.Similarity,
					"%s carries a similarity for a comparison that could not be made — "+
						"a fabricated 0.0 is what this test exists to forbid", m.Path)
				require.Nil(t, m.ChunkOffset,
					"%s names a chunk chosen by a comparison that did not happen", m.Path)
			}
			require.NotNil(t, byPath["beacon.md"].Lexical,
				"BM25 is unaffected: it needs no vector and still scored the file")

			if tc.degraded {
				require.True(t, res.Degraded,
					"a query with no usable vector is a degraded search, and says so")
				require.NotEmpty(t, res.Notice)
			}
		})
	}
}

// TestAComparableQueryStillReportsAGenuineZero is the other half, and the reason the
// first one is not simply "never report zero".
//
// A query orthogonal to the only stored chunk has a similarity, and it is 0.0. That must
// come back as a measured 0.0 — present, not nil — or the fix would have replaced one
// wrong answer with another.
func TestAComparableQueryStillReportsAGenuineZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAComparableQueryStillReportsAGenuineZero")()
	s := malformedQueryFixture(t, &brokenEmbedder{values: []float64{0, 1, 0, 0}})

	res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
		"beacon harbour", "content", 10, "", "")
	require.NoError(t, err)

	var found bool
	for _, m := range res.Matches {
		if m.Path != "beacon.md" {
			continue
		}
		found = true
		require.NotNil(t, m.Similarity,
			"the vectors are comparable and orthogonal; that is a measurement, not an absence")
		require.InDelta(t, 0.0, *m.Similarity, 1e-12)
	}
	require.True(t, found)
}

// TestANilEmbeddingVectorDoesNotPanic pins the crash the preceding read found.
//
// The embedder's answer was dereferenced at its first use with nothing between it and the
// embed call, so an Embedder returning (nil, nil) — which the interface permits and
// neither shipped implementation does — took the search down. Naming the query at the
// seam is what removed it: there is now exactly one place the pointer is read, and it
// checks.
func TestANilEmbeddingVectorDoesNotPanic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestANilEmbeddingVectorDoesNotPanic")()
	s := malformedQueryFixture(t, &brokenEmbedder{nilVec: true})

	require.NotPanics(t, func() {
		res, err := s.SearchFilesHybrid(context.Background(), "ns", "proj",
			"beacon harbour", "content", 10, "", "")
		require.NoError(t, err)
		require.True(t, res.Degraded)
		require.NotEmpty(t, res.Matches, "the halves that need no vector still answer")
	})
}
