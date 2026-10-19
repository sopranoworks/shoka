package librariansrc

import (
	"context"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeAnswerer is a searcher that ANSWERS, which is the only kind this adapter has:
// it hands back a whole storage.HybridSearchResult, exactly as the path does.
//
// It replaced a fake that returned a semantic HALF, for which the adapter used to run
// the lexical half and merge the two itself. That merge is gone, so a fake of a half
// has nothing to be a half OF — and a test injecting one would be exercising a route no
// deployment ever took.
type fakeAnswerer struct {
	res       storage.HybridSearchResult
	err       error
	calls     int
	gotLimit  int
	gotPlaces int
	gotServed []string
	// gotBand is the band the corpus asked the door at — the caller's word, carried
	// (2026-09-04, open.md BB). Recorded here so a test that has something to say about
	// it asks the fake rather than a second fake.
	gotBand search.Band
}

func (f *fakeAnswerer) SearchFilesForAnswer(_ context.Context, _, _, _, _ string, limit int, _, _ string, band search.Band, places int, alreadyRead []string) (storage.HybridSearchResult, error) {
	f.calls++
	f.gotLimit = limit
	f.gotPlaces, f.gotServed = places, alreadyRead
	f.gotBand = band
	return f.res, f.err
}

// answered is a path's answer, as the rows it holds. The rows are given in the order the
// path ranked them, because that IS the answer's order and the adapter must not have one
// of its own.
func answered(ms ...storage.SearchMatch) storage.HybridSearchResult {
	return storage.HybridSearchResult{Answer: storage.Answer{Matches: ms}}
}

func TestSearch_WithoutVector_FulltextOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_WithoutVector_FulltextOnly")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "readme.md", "hello world from the readme file")
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}

	corpus := NewCorpus(s, "ns", "proj")
	// No vector searcher attached

	hits, err := corpus.Search(context.Background(), "hello world", 10)
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "readme.md", hits[0].Path)
}

// TestSearch_ReadsWhatThePathAnswered: with a searcher attached, ONE call answers the
// whole search and every row of it reaches the librarian. There is no second half run
// here and nothing to merge — a document no substring walk could have found reaches the
// model because the ANSWER holds it, not because this adapter put it there.
//
// The dedup this test's predecessor also covered (a file found by both halves appearing
// once) is the gate's and is pinned where the merge happens:
// pkg/search/exact_test.go's TestThenIsTheGatesOwnMerge.
func TestSearch_ReadsWhatThePathAnswered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_ReadsWhatThePathAnswered")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "a.md", "hello world exact match")
	write(t, s, "ns", "proj", "b.md", "totally different content no keyword overlap")
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}

	hs := &fakeAnswerer{res: answered(
		storage.SearchMatch{Path: "b.md", Match: "semantic", Similarity: sim(0.85), Snippet: "no overlap"},
		storage.SearchMatch{Path: "a.md", Match: "both", Similarity: sim(0.70), Snippet: "hello world exact match"},
	)}

	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)
	hits, err := corpus.Search(context.Background(), "hello world", 10)
	require.NoError(t, err)
	assert.Equal(t, 1, hs.calls, "one call answers the search")

	assert.Equal(t, []string{"b.md", "a.md"}, paths(hits),
		"the answer's order is the answer's; nothing here re-ranks it")
}

// TestSearch_ADegradedAnswerIsStillAnAnswer: the semantic backend being unavailable
// must not make the librarian's search fail or return nothing. The path degrades rather
// than failing — the answer is the exact and term matches, with Degraded set — and this
// adapter reads it like any other answer.
//
// Its predecessor asserted the same guarantee against the deleted route, where an
// unavailable vector searcher was caught here and the lexical half returned alone. The
// guarantee is the path's now, and this is what it looks like from the reader's side.
//
// # Re-pinned 2026-08-30, on the coverage half
//
// Until `ead5b163` (2026-08-29) this test also asserted that a degraded search reports
// UNKNOWN coverage "whatever its answer's Terms say". That was wrong, and `ead5b163` said
// why when it changed the adapter: Degraded means the SEMANTIC derivation did not run, and
// the TERM derivation — the one that measures coverage — ran and measured. Discarding a
// measurement it had made the not-found detector structurally inert wherever the vector
// half is absent (an embedder-less deployment, an unreadable index, the degrade route).
// `manifest/always-hold.md` §2f records the rule and re-pins the adapter's own test
// (`TestCoverageOf_DegradedIsUnknownNotUncovered` → `TestCoverageOf_UnmeasuredIsUnknownNotUncovered`);
// this reader-side pin was left asserting the old rule and has been red since that commit,
// found while running the ordinary suite for `2026-08-29-bound-the-concurrency.md`. It now
// asserts the rule: a degraded answer whose Terms were measured (`Known`) carries that
// measurement through, and one whose Terms were NOT measured still reports unknown.
func TestSearch_ADegradedAnswerIsStillAnAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_ADegradedAnswerIsStillAnAnswer")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "x.md", "findable content here")
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}

	hs := &fakeAnswerer{res: storage.HybridSearchResult{
		Answer: storage.Answer{
			Matches: []storage.SearchMatch{{Path: "x.md", Match: "exact", Snippet: "findable content here"}},
			Terms:   storage.TermCoverage{Present: []string{"findable"}, Known: true},
		},
		Degraded: true,
		Notice:   "Semantic search backend is unavailable; returning exact and term matches only.",
	}}

	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)
	hits, err := corpus.Search(context.Background(), "findable content", 10)
	require.NoError(t, err, "a degraded search must not propagate as a failure")
	require.Len(t, hits, 1)
	assert.Equal(t, "x.md", hits[0].Path)
	cov := corpus.CoverageOfLastSearch()
	assert.True(t, cov.Known,
		"a degraded search whose term half was MEASURED carries the measurement: degradation "+
			"is the semantic derivation not running, and coverage is the term derivation's (ead5b163)")
	assert.Equal(t, []string{"findable"}, cov.Present, "the measured terms come through as measured")

	// And the other direction, so the rule is pinned from both sides: a degraded answer
	// whose Terms were NOT measured is unknown, never uncovered.
	hs.res.Answer.Terms = storage.TermCoverage{}
	_, err = corpus.Search(context.Background(), "findable content", 10)
	require.NoError(t, err)
	assert.False(t, corpus.CoverageOfLastSearch().Known,
		"unmeasured coverage is UNKNOWN — the refusal must never fire on a measurement that was not taken")
}

// TestSearch_ResultLimit: the librarian's own bound, which is the one thing this adapter
// still applies to an answer — it has a context window to fit and the path does not.
// TestSearch_ResultLimit is now about where the limit is APPLIED, which is the door.
func TestSearch_ResultLimit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_ResultLimit")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	for i := 0; i < 5; i++ {
		write(t, s, "ns", "proj", fmt.Sprintf("file%d.md", i), "common keyword")
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL drain")
	}

	rows := make([]storage.SearchMatch, 0, 5)
	for i := 0; i < 5; i++ {
		rows = append(rows, storage.SearchMatch{
			Path: fmt.Sprintf("file%d.md", i), Match: "exact", Snippet: "common keyword",
		})
	}
	hs := &fakeAnswerer{res: answered(rows...)}

	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)
	hits, err := corpus.Search(context.Background(), "common keyword", 3)
	require.NoError(t, err)
	// The limit is the PATH's to apply — it is part of the question
	// (search.Q.BoundingTheAnswer) — so what this asserts is that it arrives there
	// unchanged and that the adapter hands back what came out. A fake door that answers
	// five rows to a limit of three is a door that ignored its instruction, and the
	// adapter repairing that would be the adapter deciding what an answer offers.
	assert.Equal(t, 3, hs.gotLimit, "the caller's limit reaches the path unchanged")
	assert.Len(t, hits, len(hs.res.Matches), "and the adapter returns what the path answered")
}
