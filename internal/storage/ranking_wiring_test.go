package storage

import (
	"context"
	"iter"
	"slices"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/document"
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"time"
)

// axis returns a unit vector along one axis, so every path in these tests has a
// distinct, valid vector and nothing is rejected for a reason the test is not about.
func axis(dims, i int) []float64 {
	v := make([]float64, dims)
	v[i] = 1
	return v
}

func f64(v float64) *float64 { return &v }

// TestTheTwoOrderingsAgreeOnTheSameRankings is what the old equivalence assertion
// became.
//
// It used to compare two IMPLEMENTATIONS of reciprocal-rank fusion — ranking.RRF over
// candidate sets, and storage's own fuseRRF over path lists — because there were two,
// and a damping constant or a tie-break drifting apart in one of them would have made
// the live path and the degraded path order the same evidence differently. There is
// one implementation now (Candidates.rrf), so that comparison would be a thing
// asserted against itself, and it is gone.
//
// What is left is not tautological and is worth more: the two ORDERINGS still exist.
// OrderHybrid derives two rankings from a merged set's score columns; the live path
// orders by the halves' own fused output through orderByRanking. Those are different
// functions over different inputs, sharing only the fusion, and they must agree on the
// same evidence — otherwise a search and its degraded counterpart would disagree about
// what outranks what.
//
// The fixture is deliberately awkward: entries ranked by one axis only, entries ranked
// by both, and a pair that ties on the fused score so the path tie-break has to decide.
func TestTheTwoOrderingsAgreeOnTheSameRankings(t *testing.T) {
	merged := []SearchMatch{
		{Path: "both-high.md", Similarity: f64(0.90), Lexical: f64(3.0)},
		{Path: "sem-only.md", Similarity: f64(0.95)},
		{Path: "lex-only.md", Lexical: f64(9.0)},
		{Path: "both-low.md", Similarity: f64(0.10), Lexical: f64(0.5)},
		{Path: "sem-mid.md", Similarity: f64(0.50)},
		{Path: "lex-mid.md", Lexical: f64(4.0)},
	}

	simOrder := rankedPaths(merged, func(m SearchMatch) (float64, bool) {
		if m.Similarity == nil {
			return 0, false
		}
		return *m.Similarity, true
	})
	lexOrder := rankedPaths(merged, func(m SearchMatch) (float64, bool) {
		if m.Lexical == nil {
			return 0, false
		}
		return *m.Lexical, true
	})

	const dims = 8
	idx := map[string]int{}
	for i, m := range merged {
		idx[m.Path] = i
	}
	// The two rankings are built through the path's own gate, which is the only way a
	// candidate comes to exist: a question is raised of a corpus, and the retrievals'
	// findings are seated in their own order. The evaluation is not what ranks anything
	// here — RRF fuses by RANK, and the rank is the order these are seated in, which is
	// each retrieval's own.
	corpus := &wiringCorpus{}
	half := func(order []string) search.C {
		found := make([]search.Retrieved, 0, len(order))
		for _, p := range order {
			ev, verr := vector.New(axis(dims, idx[p]))
			require.NoError(t, verr)
			part, perr := document.NewStoredChunk(document.NewFileRef(p), 0, document.Span{}, ev, "")
			require.NoError(t, perr)
			found = append(found, search.Retrieved{At: part, Score: float64(len(order) - len(found))})
		}
		corpus.found = found
		q, err := search.Ask(corpus, "a question", "content", search.ModeHybrid, 0, "", "")
		require.NoError(t, err)
		c, err := q.ToClex()
		require.NoError(t, err)
		return c
	}
	sem, lex := half(simOrder), half(lexOrder)

	want := make([]string, 0, len(merged))
	for _, m := range OrderHybrid(merged) {
		want = append(want, m.Path)
	}
	fused, err := sem.RRF(lex)
	require.NoError(t, err)
	require.Equal(t, want, fused.Keys())

	// And the whole search path agrees: orderByRanking over rows in the fused
	// ranking's own order reproduces the order OrderHybrid derives from the score
	// columns. The rows are put in that order because that is how the answer is built
	// — one walk over one set, the ranking first — and the ordering reads the count
	// rather than joining anything back.
	rows := make([]SearchMatch, 0, len(merged))
	at := make(map[string]SearchMatch, len(merged))
	for _, m := range merged {
		at[m.Path] = m
	}
	for _, k := range fused.Keys() {
		rows = append(rows, at[k])
	}
	got := make([]string, 0, len(merged))
	for _, m := range orderByRanking(rows, fused.Len()) {
		got = append(got, m.Path)
	}
	require.Equal(t, want, got)
}

// wiringCorpus is a corpus that retrieves exactly what a test tells it to, so this
// test's subject is the two ORDERINGS and not a store. Both halves are raised of the
// SAME corpus value and the same phrase, which is what makes them one field — two
// fields' candidates never meet, and RRF is where that is decided.
type wiringCorpus struct{ found []search.Retrieved }

func (c *wiringCorpus) Open() (search.Identity, error) {
	return search.Identity{Namespace: "ns", Project: "wiring", Dir: "/wiring"}, nil
}
func (c *wiringCorpus) Phrase(search.Q) (iter.Seq[search.Retrieved], error) {
	return func(func(search.Retrieved) bool) {}, nil
}
func (c *wiringCorpus) Embedding(context.Context, search.Q) (*vector.EvaluationVector, error) {
	return nil, nil
}
func (c *wiringCorpus) Terms(search.Q) iter.Seq[search.Retrieved] { return slices.Values(c.found) }
func (c *wiringCorpus) Meanings(context.Context, search.Q) (iter.Seq[document.Chunk], error) {
	return func(func(document.Chunk) bool) {}, nil
}
func (c *wiringCorpus) Locate(_ search.Q, at document.Chunk) (document.Chunk, error) {
	return at, nil
}
func (c *wiringCorpus) Judge() search.Judge { return nil }
func (c *wiringCorpus) Compare(a, b *document.FileRef) int {
	ad, _ := a.Date()
	bd, _ := b.Date()
	if ad == bd {
		return 0
	}
	if ad > bd {
		return -1
	}
	return 1
}

// TestNewlyWrittenFileIsFindableBySubstringAndByBM25 is the property 8cb435c broke
// and this design must not break again, asserted rather than argued.
//
// The vector index is CONFIGURED, POPULATED and READY — the exact condition under
// which the removed admission rule used to fire — and two files are written and
// never embedded. One contains the query as a literal phrase; the other contains its
// terms but not the phrase. Both must reach the caller: the substring half and the
// BM25 half read the working tree, and docs/contracts/mcp-v1.md:509-510 says a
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
