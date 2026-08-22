package storage

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNewlyWrittenFileIsFindableBySubstringAndByBM25 is the property 8cb435c broke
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
	s.setVectorProjectReady("ns", "proj")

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

// TestRerankJudgeIsAbsentByDefaultAndIsTheLastStage pins the pipeline's order at the
// seam: with no judge the fused order is the result, and with one installed the
// judge sees the fused ranking and its verdict is what the caller gets.
func TestRerankJudgeIsAbsentByDefaultAndIsTheLastStage(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	write := func(path, content string) {
		_, err := s.Write(ctx, "sess", "ns", "proj", path, content, nil)
		require.NoError(t, err)
	}
	write("a.md", "beacon beacon beacon and more beacon")
	write("b.md", "beacon appears here once")
	write("c.md", "beacon shows up in this one too")
	// Drained, and it has to be. This test asserts an EXACT order twice over, and a
	// document's position in the postings is its landed instant since the
	// one-module-decides-when directive — so between the write and the commit landing
	// a document sits at the unlanded key (the front of every range) and afterwards at
	// its own. A fixture that searched during that window would be asserting an order
	// that depends on how far the walworker had got.
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")

	emb := &scriptedEmbedder{dims: 4, vec: map[string][]float64{"beacon": {1, 0, 0, 0}}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: 4})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i, p := range []string{"a.md", "b.md", "c.md"} {
		v := []float64{0, 0, 0, 0}
		v[0] = 1 - float64(i)*0.1
		v[1] = float64(i) * 0.1
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0, document.Span{StartLine: 0, EndLine: 1}, v)}))
	}
	s.setVectorProjectReady("ns", "proj")

	require.Nil(t, s.rerankJudge(), "absent by default")
	before, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.Len(t, before.Matches, 3)

	// A judge that inverts the ranking it is given. Its verdict is the result, which
	// is what "the reranker is last" means.
	s.SetRerankJudge(judgeFunc(func(_ context.Context, _ string, passages []string) ([]float64, error) {
		out := make([]float64, len(passages))
		for i := range out {
			out[i] = float64(i)
		}
		return out, nil
	}))
	after, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	require.Len(t, after.Matches, 3)

	rev := make([]string, 0, 3)
	for i := len(before.Matches) - 1; i >= 0; i-- {
		rev = append(rev, before.Matches[i].Path)
	}
	got := make([]string, 0, 3)
	for _, m := range after.Matches {
		got = append(got, m.Path)
	}
	require.Equal(t, rev, got, "the judge saw the fused order and reversed it")

	// The scores REACHED the order. Not "a judge ran": the order the caller was handed
	// is the one the judge's numbers imply, position for position. That is what a
	// reranking stage being reached means, and it is what §5 of the 2026-08-22
	// directive asks this pin for.
	require.Equal(t, before.Matches[2].Path, after.Matches[0].Path,
		"the judge scored the last candidate highest, so the answer opens with it")

	// An absent endpoint is an absent judge and not a broken one. NewHTTPCrossEncoder
	// returns nil for an empty address, and that nil arrives here as no judge at all —
	// the property §2 of the directive requires be kept wherever the installation moved
	// to. The search still answers, in the order it had before any judge was installed.
	s.SetRerankJudge(librarian.NewHTTPCrossEncoder("", ""))
	require.Nil(t, s.rerankJudge(), "an empty rerank_url installs no judge")
	unjudged, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	plain := make([]string, 0, 3)
	for _, m := range unjudged.Matches {
		plain = append(plain, m.Path)
	}
	require.Equal(t, []string{before.Matches[0].Path, before.Matches[1].Path, before.Matches[2].Path}, plain)

	// A judge that refuses does not fail the search and does not empty it: the
	// caller keeps the order it had.
	s.SetRerankJudge(judgeFunc(func(context.Context, string, []string) ([]float64, error) {
		return nil, assert.AnError
	}))
	degraded, err := s.SearchFilesHybrid(ctx, "ns", "proj", "beacon", "content", 10, "", "")
	require.NoError(t, err)
	kept := make([]string, 0, 3)
	for _, m := range degraded.Matches {
		kept = append(kept, m.Path)
	}
	require.Equal(t, []string{before.Matches[0].Path, before.Matches[1].Path, before.Matches[2].Path}, kept)
}

// judgeFunc adapts a function to search.Judge.
type judgeFunc func(ctx context.Context, query string, passages []string) ([]float64, error)

func (f judgeFunc) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	return f(ctx, query, passages)
}
