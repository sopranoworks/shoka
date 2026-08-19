package librariansrc

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// hybridStub implements BOTH VectorSearcher and HybridSearcher so the preference
// between them can be asserted directly.
type hybridStub struct {
	fakeVectorSearcher
	res         storage.HybridSearchResult
	err         error
	hybridCalls int
	gotLimit    int
}

func (h *hybridStub) SearchFilesHybrid(_ context.Context, _, _, _, _ string, limit int, _, _ string) (storage.HybridSearchResult, error) {
	h.hybridCalls++
	h.gotLimit = limit
	return h.res, h.err
}

func sim(v float64) *float64 { return &v }

func paths(hits []librarian.Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Path
	}
	return out
}

// TestSearch_LexicalVolumeCannotEvictSemantic is C2 in miniature, and it is the
// case the 2026-08-04 diagnosis measured on the real corpus: 71 lexical matches
// filled the merged list and every semantic hit was discarded — including the
// answering document, which the ranker had already placed 4th at 0.6141.
//
// Concatenating the halves and truncating makes this inevitable whenever the
// lexical half alone reaches the limit. Ranking them together makes it impossible.
func TestSearch_LexicalVolumeCannotEvictSemantic(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	// Twelve lexical matches for a limit of ten: the semantic hit cannot fit unless
	// it is ranked against them rather than appended after them.
	for i := 0; i < 12; i++ {
		write(t, s, "ns", "proj", fmt.Sprintf("bulk-%02d.md", i), "common keyword appears here")
	}
	write(t, s, "ns", "proj", "answer.md", "nothing lexical in common at all")
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	vec := &fakeVectorSearcher{results: []storage.VectorSearchResult{
		{Path: "answer.md", Similarity: 0.61, StartLine: 3, EndLine: 4},
	}}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(vec)

	hits, err := corpus.Search(context.Background(), "common keyword", 10)
	require.NoError(t, err)
	require.Len(t, hits, 10)

	assert.Contains(t, paths(hits), "answer.md",
		"a scored semantic hit must not be evicted by unranked lexical volume")
	assert.Equal(t, "answer.md", hits[0].Path,
		"the only scored hit ranks above every unscored lexical one")
}

// TestSearch_SemanticHalfIsBoundedAfterMerging is C1: the semantic half used to be
// cut to a fixed 5 BEFORE the merge saw anything, so a hit at semantic rank 6+
// could not reach the model however well it scored against the lexical half. The
// bound now belongs to the merged list.
func TestSearch_SemanticHalfIsBoundedAfterMerging(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "only.md", "unrelated text")
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	results := make([]storage.VectorSearchResult, 0, 8)
	for i := 0; i < 8; i++ {
		results = append(results, storage.VectorSearchResult{
			Path:       fmt.Sprintf("sem-%02d.md", i),
			Similarity: 0.9 - float64(i)/100,
		})
	}
	vec := &fakeVectorSearcher{results: results}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(vec)

	hits, err := corpus.Search(context.Background(), "zzz no lexical overlap", 10)
	require.NoError(t, err)
	assert.Contains(t, paths(hits), "sem-05.md", "the 6th semantic hit must be reachable")
	assert.Contains(t, paths(hits), "sem-07.md", "the 8th semantic hit must be reachable")
}

// TestSearch_AutoReadSetIsTheTopThreeByScore is C3. The search tool reads the first
// three entries of whatever Search returns; with a ranked list that IS the top
// three by score, so the fix lands without touching pkg/librarian. Before, the
// first three were always lexical whenever the lexical half was non-empty, however
// poorly they scored.
func TestSearch_AutoReadSetIsTheTopThreeByScore(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "lex-a.md", "beacon here")
	write(t, s, "ns", "proj", "lex-b.md", "beacon here too")
	write(t, s, "ns", "proj", "lex-c.md", "beacon again")
	write(t, s, "ns", "proj", "sem-hi.md", "no overlap")
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	vec := &fakeVectorSearcher{results: []storage.VectorSearchResult{
		{Path: "sem-hi.md", Similarity: 0.88},
		{Path: "lex-b.md", Similarity: 0.71}, // lexical AND semantic
	}}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(vec)

	hits, err := corpus.Search(context.Background(), "beacon", 10)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(hits), 3)

	assert.Equal(t, []string{"sem-hi.md", "lex-b.md"}, paths(hits)[:2],
		"scored hits lead, best first — these are the ones auto-read")
	// The unscored lexical hits keep their walk order behind the scored ones, and
	// are NOT dropped: an exact match that the semantic scan did not return stays
	// visible rather than being assumed irrelevant.
	assert.Subset(t, paths(hits), []string{"lex-a.md", "lex-c.md"})
}

// TestSearch_PrefersTheSharedHybridRanker: when the searcher can run both halves
// itself (production — *storage.FSGitStorage), Search must use that one
// implementation rather than doing its own merge, and must pass its own limit
// through so the semantic bound is not silently smaller.
func TestSearch_PrefersTheSharedHybridRanker(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "doc.md", "beacon here")
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	hs := &hybridStub{res: storage.HybridSearchResult{Answer: storage.Answer{Matches: []storage.SearchMatch{
		{Path: "semantic.md", Match: "semantic", Similarity: sim(0.9), Offset: 42, Snippet: "the matched\nspan"},
		{Path: "doc.md", Match: "exact", Similarity: sim(0.5), Offset: 7, Snippet: "beacon here"},
	}}}}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "beacon", 6)
	require.NoError(t, err)
	assert.Equal(t, 1, hs.hybridCalls, "the shared ranker must be used")
	assert.False(t, hs.called, "the corpus must not also run its own merge")
	assert.Equal(t, 6, hs.gotLimit, "the caller's limit reaches the semantic bound")

	require.Len(t, hits, 2)
	assert.Equal(t, []string{"semantic.md", "doc.md"}, paths(hits))

	// R1 survives the consolidation: a semantic hit keeps the matched chunk's line,
	// and its excerpt stays on ONE line because "Other results" renders one hit per
	// line — an embedded newline would read as two results.
	assert.Equal(t, 42, hits[0].Offset)
	assert.Equal(t, "the matched span", hits[0].Snippet)
	// An exact hit is passed through untouched.
	assert.Equal(t, 7, hits[1].Offset)
	assert.Equal(t, "beacon here", hits[1].Snippet)
}

// TestSearch_HybridSemanticHitWithNoSpan_KeepsTheHonestZero: the R1 rule that an
// unplaceable semantic hit gets no invented position must hold on the shared path
// too, where the empty snippet arrives from storage rather than from vectorHit.
func TestSearch_HybridSemanticHitWithNoSpan_KeepsTheHonestZero(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "doc.md", "content")
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	hs := &hybridStub{res: storage.HybridSearchResult{Answer: storage.Answer{Matches: []storage.SearchMatch{
		{Path: "unreadable.md", Match: "semantic", Similarity: sim(0.8), Offset: 99, Snippet: ""},
	}}}}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "anything", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, 0, hits[0].Offset, "no readable span ⇒ no position claim")
	assert.Equal(t, "(semantic match)", hits[0].Snippet)
}

// TestSearch_RecencyGuaranteeSurvivesRanking: the bounded recency slot exists
// because a corrective document that ranks below the cut must still reach the
// model. Reordering by score must not quietly remove that guarantee — it now
// applies to the ranked list rather than to the walk-order one.
func TestSearch_RecencyGuaranteeSurvivesRanking(t *testing.T) {
	s := newStore(t)
	project(t, s, "ns", "proj")
	for i := 0; i < 6; i++ {
		write(t, s, "ns", "proj", fmt.Sprintf("2026-01-%02d-old.md", i+1), "shared keyword")
	}
	write(t, s, "ns", "proj", "2026-07-30-corrective.md", "shared keyword, and this one reverses the others")
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	corpus := NewCorpus(s, "ns", "proj") // no vector searcher: pure lexical, all unscored
	hits, err := corpus.Search(context.Background(), "shared keyword", 3)
	require.NoError(t, err)
	require.Len(t, hits, 3)
	assert.Contains(t, paths(hits), "2026-07-30-corrective.md",
		"the newest dated match must survive truncation")
}
