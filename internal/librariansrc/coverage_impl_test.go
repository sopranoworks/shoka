package librariansrc

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The lexical-coverage capability's arithmetic (2026-08-05).
//
// storage.SearchMatch.Lexical is set ONLY when the path is in the BM25 result map, so nil
// means the document contains none of the query's terms. That is different from a score of
// zero — a term occurring in every document has idf 0 and legitimately scores zero while
// still being present — and counting entries rather than reading the maximum is what keeps
// the two apart. Reading the maximum is the mistake 00f1c10 §1.2 had to re-measure.

func lex(v float64) *float64 { return &v }

func TestCoverageOf_CountsEntriesNotScores(t *testing.T) {
	ms := []storage.SearchMatch{
		{Path: "a.md", Lexical: lex(12.5)},
		{Path: "b.md", Lexical: lex(0)}, // present, idf 0 — COVERED
		{Path: "c.md"},                  // absent from the BM25 map — not covered
	}
	got := coverageOf(ms, false)
	assert.True(t, got.Known)
	assert.Equal(t, 3, got.Total)
	assert.Equal(t, 2, got.Covered, "a zero score is a MATCH; only nil is an absence")
	assert.False(t, got.Uncovered())
}

func TestCoverageOf_UncoveredIsAllNil(t *testing.T) {
	got := coverageOf([]storage.SearchMatch{{Path: "a.md"}, {Path: "b.md"}}, false)
	assert.True(t, got.Known)
	assert.Equal(t, 0, got.Covered)
	assert.True(t, got.Uncovered())
}

// TestCoverageOf_DegradedIsUnknownNotUncovered is §1.4's decision, and the reason for it:
// a degraded lexical half returns fewer BM25 entries than it should, so a low count would
// read as an uncovered query when it is really an unavailable index. Reporting UNKNOWN is
// the same choice as not implementing the capability at all — absent input must not look
// like a positive signal.
func TestCoverageOf_DegradedIsUnknownNotUncovered(t *testing.T) {
	// Even with matches present and NONE lexically covered — the shape most likely to be
	// mistaken for a real uncovered query — degraded must report nothing.
	got := coverageOf([]storage.SearchMatch{{Path: "a.md"}, {Path: "b.md"}}, true)
	assert.False(t, got.Known, "a degraded index measures nothing")
	assert.False(t, got.Uncovered(), "and must never count as uncovered")
	assert.Equal(t, librarian.SearchCoverage{}, got, "the zero value, i.e. no observation")
}

// TestCoverageOf_EmptyResultIsNotUncovered: a search that returned nothing had nothing to
// cover. Zero results is its own condition; conflating them would double-count it.
func TestCoverageOf_EmptyResultIsNotUncovered(t *testing.T) {
	got := coverageOf(nil, false)
	assert.True(t, got.Known)
	assert.Zero(t, got.Total)
	assert.False(t, got.Uncovered())
}

// TestCorpus_ImplementsTheCapability pins that the Shoka corpus satisfies the optional
// interface — the whole design rests on this one asserting and fsCorpus not.
func TestCorpus_ImplementsTheCapability(t *testing.T) {
	var c librarian.Corpus = NewCorpus(nil, "ns", "proj")
	_, ok := c.(librarian.LexicalCoverage)
	assert.True(t, ok)
}

// TestCorpus_CoverageResetsBetweenSearches: only the hybrid path can measure coverage, so
// a fulltext-only or degraded search must not report the PREVIOUS search's result. A stale
// positive is worse than no signal.
func TestCorpus_CoverageResetsBetweenSearches(t *testing.T) {
	c := NewCorpus(nil, "ns", "proj")
	c.noteCoverage(librarian.SearchCoverage{Covered: 9, Total: 10, Known: true})
	assert.True(t, c.CoverageOfLastSearch().Known)

	c.noteCoverage(librarian.SearchCoverage{})
	assert.False(t, c.CoverageOfLastSearch().Known, "reset to unmeasurable, not left stale")
}
