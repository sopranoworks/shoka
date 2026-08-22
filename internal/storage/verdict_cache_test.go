package storage

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/document"
)

// verdictPinCorpus is eight documents, each its own passage, each with a stored vector on
// its own axis so the retrieval order is fixed and the whole corpus is retrieved. It is
// the same shape TestTheJudgesChoiceOpensTheAnswer builds, and for the same reason: what
// is under test is a stage of the ranking, so the fixture must reach the ranking through
// the door.
func verdictPinCorpus(t *testing.T) *FSGitStorage {
	t.Helper()
	const dims, docs = 10, 8
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()

	emb := &scriptedEmbedder{dims: dims, vec: map[string][]float64{
		pinRedundantQuery: pinConeVec(dims, 1, 1),
	}}
	s.SetVectorConfig(&VectorIndexConfig{Embedder: emb, Model: "test-model", Dimensions: dims})
	st, err := s.vectorFor("ns", "proj")
	require.NoError(t, err)
	for i := 0; i < docs; i++ {
		p := fmt.Sprintf("d%d.md", i)
		_, werr := s.Write(ctx, "sess", "ns", "proj", p, fmt.Sprintf("passage number %d, wholly its own", i), nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks(p, []byte(p),
			[]document.Chunk{mustStoredChunk(t, p, 0, document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(dims, 2+i, 0.95-0.05*float64(i)))}))
	}
	s.setVectorProjectReady("ns", "proj")
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")
	return s
}

// countingJudge is a judge that records how often it was asked and reverses what it is
// shown, so the order it produces cannot be reproduced by accident and a second ask would
// be visible in the answer if the verdict were not the same one.
type countingJudge struct {
	mu     sync.Mutex
	asked  int
	refuse bool
}

func (j *countingJudge) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	j.mu.Lock()
	j.asked++
	refuse := j.refuse
	j.mu.Unlock()
	if refuse {
		return nil, errPinJudge
	}
	out := make([]float64, len(passages))
	for i := range out {
		out[i] = float64(i)
	}
	return out, nil
}

func (j *countingJudge) count() int {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.asked
}

// TestTheJudgeIsNotAskedTwiceForOneQuestion is §5's pin, and it is at R across TWO DOOR
// CALLS — which is where it belongs and where 0968fe8's version could not be.
//
// That version pinned the same three cases from inside internal/storage/search, because
// that was where the cache was: in the question's field, which Ask opens and which the
// door opens once per search. So it could only assert that one field asked once, and the
// case that exists — a reading trajectory re-issuing a query, which is what
// pkg/librarian's own reranker cached for — was two fields and two asks.
//
// It is pinned from OUTSIDE the cache and cannot be otherwise: the memo has no accessor,
// no configuration, no statistic and no invalidation, so nothing can observe it except the
// judge, by not being called. What a consumer can observe is that the answer is the same
// either way, which is the correctness half and is asserted here too.
//
// BREAK AND RESTORE (2026-08-22 §5): with corpusFor giving the corpus back its per-search
// lifetime — `return &projectCorpus{s: s, namespace: namespace, project: projectName}`,
// which is what shipped at 0968fe8 — the second door call reaches the judge:
//
//	--- FAIL: TestTheJudgeIsNotAskedTwiceForOneQuestion/the_same_question_twice
//	    Error: Not equal: expected: 1 actual: 2
//	    Messages: the judge said what it had to say the first time, and the corpus it
//	              said it about is still here
func TestTheJudgeIsNotAskedTwiceForOneQuestion(t *testing.T) {
	ctx := context.Background()

	t.Run("the same question twice", func(t *testing.T) {
		s := verdictPinCorpus(t)
		j := &countingJudge{}
		s.SetRerankJudge(j)

		first, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)
		second, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)

		require.Equal(t, 1, j.count(),
			"the judge said what it had to say the first time, and the corpus it said it "+
				"about is still here")
		require.Equal(t, pinRows(first), pinRows(second),
			"and a hit is the same verdict: the second answer is the first one")
		// The verdict is the judge's and not the retrieval's, so the rows prove a
		// verdict was applied at all rather than a cache handing back an unjudged order.
		require.Equal(t, "d7.md", pinRows(first)[0],
			"the judge scored the retrieval's LAST document highest, so the answer opens with it")
	})

	t.Run("the same words over a different set", func(t *testing.T) {
		s := verdictPinCorpus(t)
		j := &countingJudge{}
		s.SetRerankJudge(j)

		_, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)

		// One more document, written and indexed between the two searches. The
		// question's words have not changed and the corpus is the same corpus; the
		// passages the judge would be shown have changed, so what it said before is not
		// a verdict about this.
		st, verr := s.vectorFor("ns", "proj")
		require.NoError(t, verr)
		_, werr := s.Write(ctx, "sess", "ns", "proj", "late.md", "a passage that arrived afterwards", nil)
		require.NoError(t, werr)
		require.NoError(t, st.PutFileChunks("late.md", []byte("late.md"),
			[]document.Chunk{mustStoredChunk(t, "late.md", 0, document.Span{StartLine: 0, EndLine: 1},
				pinConeVec(10, 3, 0.93))}))
		require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")

		res, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)
		require.Equal(t, 2, j.count(),
			"a verdict is over a SET; a different set is a different question to put")
		require.Contains(t, pinRows(res), "late.md")
	})

	t.Run("a refusal is not remembered as one", func(t *testing.T) {
		s := verdictPinCorpus(t)
		j := &countingJudge{refuse: true}
		// Installed ONCE: a second SetRerankJudge would drop the memo, which is a
		// different mechanism and would make this case prove nothing.
		s.SetRerankJudge(j)

		kept, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)
		require.Equal(t, "d0.md", pinRows(kept)[0], "the first search degraded and the fused order stood")

		j.mu.Lock()
		j.refuse = false
		j.mu.Unlock()

		judged, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)
		require.Equal(t, 2, j.count(),
			"an unreachable moment is not an outage lasting as long as the corpus: the "+
				"judge is asked again")
		require.Equal(t, "d7.md", pinRows(judged)[0], "and this time its verdict is the order")
	})

	t.Run("a different judge is a different function", func(t *testing.T) {
		s := verdictPinCorpus(t)
		first := &countingJudge{}
		s.SetRerankJudge(first)
		a, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)
		require.Equal(t, "d7.md", pinRows(a)[0])

		// The one event a verdict's key cannot carry: the judge itself. This one scores
		// everything alike, so its verdict is the retrieval order.
		s.SetRerankJudge(judgeFunc(func(_ context.Context, _ string, passages []string) ([]float64, error) {
			return make([]float64, len(passages)), nil
		}))
		b, err := s.SearchFilesHybrid(ctx, "ns", "proj", pinRedundantQuery, "content", 10, "", "")
		require.NoError(t, err)
		require.Equal(t, "d0.md", pinRows(b)[0],
			"the answer is the new judge's, not what the old one said about the same passages")
		require.Equal(t, 1, first.count(), "and the old judge was not asked again")
	})
}
