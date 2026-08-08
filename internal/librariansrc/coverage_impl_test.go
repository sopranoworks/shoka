package librariansrc

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The lexical-coverage capability's arithmetic (2026-08-05, rewritten 2026-08-08 when the
// statistic changed).
//
// It used to count RETURNED DOCUMENTS carrying a BM25 score. BM25 admits a document when
// ANY single query term matches, so "helm shoka" read 10 of 10 covered in a corpus where
// "helm" appears nowhere — every one of those documents contained "shoka", and the
// informative half of the query was invisible. It now counts query TERMS that exist in the
// corpus at all, which answers the question the detector was always asking.

func TestCoverageOf_CountsTermsNotDocuments(t *testing.T) {
	got := coverageOf(storage.TermCoverage{
		Present: []string{"shoka"},
		Absent:  []string{"helm"},
		Known:   true,
	}, false)
	assert.True(t, got.Known)
	assert.Equal(t, 2, got.Total)
	assert.Equal(t, 1, got.Covered, "one of the two terms exists in the corpus")
	assert.InDelta(t, 0.5, got.CoveredFraction(), 1e-9)
	assert.False(t, got.Uncovered(), "a query with a term present is not uncovered")
	assert.Equal(t, []string{"helm"}, got.Absent, "and the trace names which term was missing")
}

// TestCoverageOf_UncoveredIsEveryTermAbsent pins the rule derived from the planted matrix:
// NONE present, not "a majority" and not "any".
func TestCoverageOf_UncoveredIsEveryTermAbsent(t *testing.T) {
	got := coverageOf(storage.TermCoverage{Absent: []string{"kubernetes", "helm"}, Known: true}, false)
	assert.True(t, got.Known)
	assert.Zero(t, got.Covered)
	assert.True(t, got.Uncovered())

	// One term present is enough to not fire.
	got = coverageOf(storage.TermCoverage{
		Present: []string{"shoka"}, Absent: []string{"kubernetes", "helm"}, Known: true,
	}, false)
	assert.False(t, got.Uncovered(), "one surviving term means the query is not foreign to the corpus")
}

// TestCoverageOf_DegradedIsUnknownNotUncovered is unchanged in intent: a degraded lexical
// half measures nothing, and absent input must never look like the firing condition.
func TestCoverageOf_DegradedIsUnknownNotUncovered(t *testing.T) {
	// The shape most likely to be mistaken for a real uncovered query: every term absent.
	got := coverageOf(storage.TermCoverage{Absent: []string{"a", "b"}, Known: true}, true)
	assert.False(t, got.Known, "a degraded index measures nothing")
	assert.False(t, got.Uncovered(), "and must never count as uncovered")
	assert.Equal(t, librarian.SearchCoverage{}, got, "the zero value, i.e. no observation")

	// And a coverage that was never measured stays unmeasured whatever the flag says.
	assert.Equal(t, librarian.SearchCoverage{}, coverageOf(storage.TermCoverage{}, false))
}

// TestCoverageOf_QueryWithNoTermsIsNotUncovered: a query that tokenizes to nothing had no
// terms to look for. Zero terms is its own condition.
func TestCoverageOf_QueryWithNoTermsIsNotUncovered(t *testing.T) {
	got := coverageOf(storage.TermCoverage{Known: true}, false)
	assert.True(t, got.Known)
	assert.Zero(t, got.Total)
	assert.False(t, got.Uncovered())
	assert.Zero(t, got.CoveredFraction())
}

// TestCoverageOf_TraceTermsAreBounded: naming the absent terms is what makes a refusal
// reconstructable, but a pathological query must not put an unbounded list in a log line.
func TestCoverageOf_TraceTermsAreBounded(t *testing.T) {
	many := make([]string, 100)
	for i := range many {
		many[i] = "t"
	}
	got := coverageOf(storage.TermCoverage{Absent: many, Known: true}, false)
	assert.Equal(t, 100, got.Total, "the COUNT is exact")
	assert.Len(t, got.Absent, coverageTermsInTrace, "only the naming is bounded")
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
