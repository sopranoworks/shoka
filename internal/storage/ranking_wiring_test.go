package storage

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewlyWrittenFileIsFindableBySubstringAndByBM25 is the property e18b6d7 broke
// and this design must not break again, asserted rather than argued.
//
// The vector index is CONFIGURED, POPULATED and READY — the exact condition under
// which the removed admission rule used to fire — and two files are written and
// never embedded. One contains the query as a literal phrase; the other contains its
// terms but not the phrase. Both must reach the caller: the substring half and the
// BM25 half read the working tree, and docs/contracts/mcp-v1.md#clause-search-superset says a
// substring match is never dropped.
//
// What Add refuses is what enters the RANKING. Neither fresh file carries a vector,
// so neither is a ranking candidate, and both are ranked by nothing and sort after
// the ranked material — present, labelled, and carrying no invented similarity.
func TestNewlyWrittenFileIsFindableBySubstringAndByBM25(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewlyWrittenFileIsFindableBySubstringAndByBM25")()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("indexed.md", "the lighthouse keeper trims the lamp at dusk")
	write("fresh-phrase.md", "the beacon harbour was rebuilt last spring")
	write("fresh-terms.md", "a harbour without any lamp, and a separate beacon elsewhere")

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon harbour": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})

	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	require.NoError(t, st.PutFileChunks("indexed.md", []byte("indexed.md"),
		[]document.Chunk{mustStoredChunk(t, "beacon.md", 0, document.Span{StartLine: 0, EndLine: 1}, []float64{1, 0, 0, 0})}))
	// fresh-phrase.md and fresh-terms.md: deliberately never embedded.
	s.concludeVectorPass("ns", "proj", 0, 0)

	res, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon harbour", "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded)

	byPath := map[string]SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
	}

	require.Contains(t, byPath, "fresh-phrase.md",
		"a file written seconds ago contains the query as a literal phrase and must be found by substring")
	assert.Equal(t, "exact", byPath["fresh-phrase.md"].Match)

	require.Contains(t, byPath, "fresh-terms.md",
		"it contains no literal phrase, so only BM25 can find it — and BM25 reads the working tree")
	assert.Equal(t, "lexical", byPath["fresh-terms.md"].Match)
	require.NotNil(t, byPath["fresh-terms.md"].Lexical)
	assert.Greater(t, *byPath["fresh-terms.md"].Lexical, 0.0)

	// Neither carries a similarity: "no vector yet" is never dressed up as a
	// measured 0.0.
	assert.Nil(t, byPath["fresh-phrase.md"].Similarity)
	assert.Nil(t, byPath["fresh-terms.md"].Similarity)

	// And the indexed file is still ranked, so the fixture is exercising the live
	// route rather than a degrade.
	require.Contains(t, byPath, "indexed.md")
	require.NotNil(t, byPath["indexed.md"].Similarity)
}

// TestRerankJudgeIsAbsentByDefaultAndIsTheLastStage was here, and it is gone
// (2026-08-22 §1e). It asserted that a judge installed on the store reverses the fused
// order, that an empty rerank_url installs no judge, and that a refusal keeps the caller's
// order. All three are kept — and the case the directive asks for is added, which a
// reversal cannot make: a document the RETRIEVAL puts last and the judge scores highest
// is raised to just behind place one (it opened the answer until 2026-10-19). See
// TestTheJudgesChoiceIsRaisedBehindPlaceOne in rows_pins_test.go.

// judgeFunc adapts a function to search.Passages — the ranking SERVICE's seam, a query
// and passages in and a score per passage out.
//
// It used to adapt one to search.Judge, when that was the same shape. The stage's seam is
// the candidates now (search.Judge, Rank over []Candidate), and a stand-in for a ranking
// service is a stand-in for a SERVICE: it is installed the way a real one is, through
// search.Sending, which is the one place a set becomes the request such a service takes.
type judgeFunc func(ctx context.Context, query string, passages []string) ([]float64, error)

func (f judgeFunc) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	return f(ctx, query, passages)
}
