package librariansrc

// The corpus half of the question-anchored judged window (2026-08-10): each hybrid hit
// gains QuestionOffset — the start line of its best stored chunk against the QUESTION —
// looked up from vectors the index already holds. One question embedding per Corpus,
// cached across the searches of one Ask, and honest absence everywhere: no capability,
// no filter, or a failed embedding all leave every hit's QuestionOffset nil, so the
// reranker falls back to the anchors the hit already carried.

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// anchoringStub is a hybridStub that also answers BestChunkFor, recording the vector it
// was asked with so the test can assert the QUESTION was embedded, not the query.
type anchoringStub struct {
	hybridStub
	anchors map[string]int
	gotVecs [][]float64
}

func (a *anchoringStub) BestChunkFor(_, _, path string, q document.Query) (int, bool) {
	a.gotVecs = append(a.gotVecs, q.Vector().Values())
	start, ok := a.anchors[path]
	return start, ok
}

// countingEmbedder embeds to a fixed vector and counts calls, so the once-per-Ask cache
// is an assertion rather than a hope.
type countingEmbedder struct {
	calls int
	fail  bool
}

func (e *countingEmbedder) EmbedText(context.Context, string) (*vector.EvaluationVector, error) {
	e.calls++
	if e.fail {
		return nil, fmt.Errorf("embedding backend is down")
	}
	return vector.New([]float64{0.5, 0.5})
}

func anchorResult(paths ...string) storage.HybridSearchResult {
	var res storage.HybridSearchResult
	for _, p := range paths {
		res.Matches = append(res.Matches, storage.SearchMatch{Path: p, Match: "exact"})
	}
	return res
}

func TestQuestionAnchor_HitsCarryTheQuestionsBestChunk(t *testing.T) {
	stub := &anchoringStub{anchors: map[string]int{"a.md": 94, "b.md": 0}}
	stub.res = anchorResult("a.md", "b.md", "c.md")
	emb := &countingEmbedder{}
	c := NewCorpus(anchorStore(t), "ns", "proj").WithVectorSearch(stub).WithChunkFilter(emb, "the question")

	hits, err := c.Search(context.Background(), "the query", 10)
	require.NoError(t, err)
	require.Len(t, hits, 3)

	require.NotNil(t, hits[0].QuestionOffset)
	assert.Equal(t, 94, *hits[0].QuestionOffset)
	require.NotNil(t, hits[1].QuestionOffset, "line 0 is a position, not a sentinel")
	assert.Equal(t, 0, *hits[1].QuestionOffset)
	assert.Nil(t, hits[2].QuestionOffset, "a file without stored chunks keeps its existing anchors")

	assert.Equal(t, 1, emb.calls, "the question is embedded once, not per hit")

	// A second search on the same Corpus — the same Ask — reuses the cached vector.
	_, err = c.Search(context.Background(), "another query", 10)
	require.NoError(t, err)
	assert.Equal(t, 1, emb.calls, "one Ask, one question embedding, however many searches")
}

func TestQuestionAnchor_AbsenceLeavesEveryAnchorUntouched(t *testing.T) {
	base := func() *anchoringStub {
		s := &anchoringStub{anchors: map[string]int{"a.md": 94}}
		s.res = anchorResult("a.md")
		return s
	}

	t.Run("no chunk filter", func(t *testing.T) {
		stub := base()
		c := NewCorpus(anchorStore(t), "ns", "proj").WithVectorSearch(stub)
		hits, err := c.Search(context.Background(), "q", 10)
		require.NoError(t, err)
		assert.Nil(t, hits[0].QuestionOffset)
		assert.Empty(t, stub.gotVecs, "no question, no lookup")
	})

	t.Run("embedding fails, and fails once", func(t *testing.T) {
		stub := base()
		emb := &countingEmbedder{fail: true}
		c := NewCorpus(anchorStore(t), "ns", "proj").WithVectorSearch(stub).WithChunkFilter(emb, "the question")
		hits, err := c.Search(context.Background(), "q", 10)
		require.NoError(t, err, "an anchor is an enrichment; its failure must not fail the search")
		assert.Nil(t, hits[0].QuestionOffset)

		_, err = c.Search(context.Background(), "q2", 10)
		require.NoError(t, err)
		assert.Equal(t, 1, emb.calls, "a failed embedding is cached, not retried per search")
	})

	t.Run("searcher without the capability", func(t *testing.T) {
		stub := &hybridStub{}
		stub.res = anchorResult("a.md")
		emb := &countingEmbedder{}
		c := NewCorpus(anchorStore(t), "ns", "proj").WithVectorSearch(stub).WithChunkFilter(emb, "the question")
		hits, err := c.Search(context.Background(), "q", 10)
		require.NoError(t, err)
		assert.Nil(t, hits[0].QuestionOffset)
		assert.Equal(t, 0, emb.calls, "without an anchorer the question is not even embedded")
	})
}

// anchorStore is a real store with an empty project: the matches come from the stub, and
// populateModified simply finds no timestamps for paths that do not exist.
func anchorStore(t *testing.T) *storage.FSGitStorage {
	t.Helper()
	s := newStore(t)
	project(t, s, "ns", "proj")
	return s
}
