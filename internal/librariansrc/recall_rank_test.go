package librariansrc

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func sim(v float64) *float64 { return &v }

func paths(hits []librarian.Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Path
	}
	return out
}

// TestSearch_TheAdapterCarriesTheAnswerUntouched is C2 in miniature, and it is the case
// the 2026-08-04 diagnosis measured on the real corpus: 71 lexical matches filled the
// merged list and every semantic hit was discarded — including the answering document,
// which the ranker had already placed 4th at 0.6141.
//
// The merge that made that inevitable is gone from this adapter, and so is the BOUND. The
// librarian's context window still bounds the answer, but the bound is part of the
// QUESTION now (search.Q.BoundingTheAnswer, reached through SearchFilesForAnswer), so the
// cut happens where the ranking is and the guarantee that goes with it — the newest
// document keeps the last place — is one rule in one place
// (search.C.keptAdditions, pinned by TestTheAnswerKeepsTheNewestDocumentWhenItCuts).
//
// What is left for this test is what is left for the adapter: it passes the caller's
// number to the door and hands back what the door answered, in that order, having
// removed nothing. The fake here IS the door, so what it returns is what the adapter must
// return.
func TestSearch_TheAdapterCarriesTheAnswerUntouched(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_TheAdapterCarriesTheAnswerUntouched")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	rows := []storage.SearchMatch{
		{Path: "answer.md", Match: "semantic", Similarity: sim(0.61), Offset: 3, Snippet: "the answer"},
	}
	for i := 0; i < 12; i++ {
		p := fmt.Sprintf("bulk-%02d.md", i)
		write(t, s, "ns", "proj", p, "common keyword appears here")
		rows = append(rows, storage.SearchMatch{Path: p, Match: "exact", Snippet: "common keyword"})
	}
	write(t, s, "ns", "proj", "answer.md", "nothing lexical in common at all")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	hs := &fakeAnswerer{res: answered(rows...)}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "common keyword", 10)
	require.NoError(t, err)

	assert.Equal(t, 10, hs.gotLimit, "the caller's number reaches the door unchanged")
	require.Len(t, hits, len(rows), "the adapter removes nothing from what the door answered")
	want := make([]string, 0, len(rows))
	for _, r := range rows {
		want = append(want, r.Path)
	}
	assert.Equal(t, want, paths(hits), "and re-orders nothing either")
	assert.Equal(t, "answer.md", hits[0].Path,
		"the row the path ranked first is still first")
}

// TestSearch_AutoReadSetIsThePathsTopThree is C3. The search tool reads the first three
// entries of whatever Search returns; with the path's ranked answer read through
// unchanged, that IS the top three by score. Before, the first three were always lexical
// whenever the lexical half was non-empty, however poorly they scored.
func TestSearch_AutoReadSetIsThePathsTopThree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_AutoReadSetIsThePathsTopThree")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	for _, p := range []string{"lex-a.md", "lex-b.md", "lex-c.md", "sem-hi.md"} {
		write(t, s, "ns", "proj", p, "beacon here")
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	hs := &fakeAnswerer{res: answered(
		storage.SearchMatch{Path: "sem-hi.md", Match: "semantic", Similarity: sim(0.88), Snippet: "no overlap"},
		storage.SearchMatch{Path: "lex-b.md", Match: "both", Similarity: sim(0.71), Snippet: "beacon here too"},
		storage.SearchMatch{Path: "lex-a.md", Match: "exact", Snippet: "beacon here"},
		storage.SearchMatch{Path: "lex-c.md", Match: "exact", Snippet: "beacon again"},
	)}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "beacon", 10)
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(hits), 3)

	assert.Equal(t, []string{"sem-hi.md", "lex-b.md", "lex-a.md"}, paths(hits)[:3],
		"the auto-read set is the answer's own leading three")
	// The unscored rows are NOT dropped: an exact match the semantic scan did not
	// return stays visible rather than being assumed irrelevant.
	assert.Subset(t, paths(hits), []string{"lex-a.md", "lex-c.md"})
}

// TestSearch_AsksThePathForTheAnswer: one call answers the search, the caller's limit
// reaches it unchanged, and what comes back is read rather than rebuilt.
//
// Its predecessor also asserted that the adapter did not ALSO run its own merge, which
// it could do because a stub could be both kinds of searcher at once. There is one kind
// now — see HybridSearcher — so that half of it is a compile-time fact and the assertion
// that stood in for it is gone.
func TestSearch_AsksThePathForTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_AsksThePathForTheAnswer")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "doc.md", "beacon here")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	hs := &fakeAnswerer{res: answered(
		storage.SearchMatch{Path: "semantic.md", Match: "semantic", Similarity: sim(0.9), Offset: 42, Snippet: "the matched\nspan"},
		storage.SearchMatch{Path: "doc.md", Match: "exact", Similarity: sim(0.5), Offset: 7, Snippet: "beacon here"},
	)}
	corpus := NewCorpus(s, "ns", "proj").WithVectorSearch(hs)

	hits, err := corpus.Search(context.Background(), "beacon", 6)
	require.NoError(t, err)
	assert.Equal(t, 1, hs.calls, "one call answers the search")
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
// too, where the empty snippet arrives from the path rather than from a span this
// adapter read itself.
func TestSearch_HybridSemanticHitWithNoSpan_KeepsTheHonestZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearch_HybridSemanticHitWithNoSpan_KeepsTheHonestZero")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	write(t, s, "ns", "proj", "doc.md", "content")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	hs := &fakeAnswerer{res: answered(
		storage.SearchMatch{Path: "unreadable.md", Match: "semantic", Similarity: sim(0.8), Offset: 99, Snippet: ""},
	)}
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
	defer testspan.Open(t, testspan.Assert, "TestSearch_RecencyGuaranteeSurvivesRanking")()
	s := newStore(t)
	project(t, s, "ns", "proj")
	for i := 0; i < 6; i++ {
		write(t, s, "ns", "proj", fmt.Sprintf("2026-01-%02d-old.md", i+1), "shared keyword")
	}
	write(t, s, "ns", "proj", "2026-07-30-corrective.md", "shared keyword, and this one reverses the others")
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	corpus := NewCorpus(s, "ns", "proj") // no vector searcher: pure lexical, all unscored
	hits, err := corpus.Search(context.Background(), "shared keyword", 3)
	require.NoError(t, err)
	require.Len(t, hits, 3)
	assert.Contains(t, paths(hits), "2026-07-30-corrective.md",
		"the newest dated match must survive truncation")
}
