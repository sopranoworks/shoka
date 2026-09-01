package librariansrc

import (
	"math"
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
	})
	assert.True(t, got.Known)
	assert.Equal(t, 2, got.Total)
	assert.Equal(t, 1, got.Covered, "one of the two terms exists in the corpus")
	assert.InDelta(t, 0.5, got.CoveredFraction(), 1e-9)
	assert.False(t, got.Uncovered(), "a query with a term present is not uncovered")
	assert.Equal(t, []string{"helm"}, got.Absent, "and the trace names which term was missing")
}

// TestCoverageOf_UncoveredIsEveryTermAbsent pins the half of the rule derived from the
// planted matrix on 2026-08-08 and unchanged since: NONE present, not "a majority" and not
// "any". It needs no scale, which is why it is still the half the recorded trials replay
// on. The half added 2026-08-28 — a present term that carries no information is not
// coverage — is pinned in TestCoverageOf_CarriesTheScale.
func TestCoverageOf_UncoveredIsEveryTermAbsent(t *testing.T) {
	got := coverageOf(storage.TermCoverage{Absent: []string{"kubernetes", "helm"}, Known: true})
	assert.True(t, got.Known)
	assert.Zero(t, got.Covered)
	assert.True(t, got.Uncovered())

	// One term present is enough to not fire.
	got = coverageOf(storage.TermCoverage{
		Present: []string{"shoka"}, Absent: []string{"kubernetes", "helm"}, Known: true,
	})
	assert.False(t, got.Uncovered(), "one surviving term means the query is not foreign to the corpus")
}

// TestCoverageOf_UnmeasuredIsUnknownNotUncovered: absent input must never look like the
// firing condition.
//
// IT USED TO ASSERT MORE THAN THAT, and the extra part was wrong. Until 2026-08-28 this
// was TestCoverageOf_DegradedIsUnknownNotUncovered, and it pinned that a search whose
// answer was DEGRADED reports no coverage — the function took a second parameter,
// HybridSearchResult.Degraded, and blanked a fully measured TermCoverage whenever it was
// set. Degraded means the SEMANTIC derivation did not run; the term derivation, which is
// the one that measures coverage, ran and reported. So the assertion pinned a measurement
// being thrown away, and its consequence was that the not-found detector could never fire
// on the degrade route at all.
//
// What survives is the part that was always the point: a coverage that was never MEASURED
// (Known false) is the zero value and never counts as uncovered. That is the same
// distinction, read from the field that actually carries it.
func TestCoverageOf_UnmeasuredIsUnknownNotUncovered(t *testing.T) {
	// The shape most likely to be mistaken for a real uncovered query: every term absent,
	// and no measurement behind it.
	got := coverageOf(storage.TermCoverage{Absent: []string{"a", "b"}})
	assert.False(t, got.Known, "an unmeasured coverage measures nothing")
	assert.False(t, got.Uncovered(), "and must never count as uncovered")
	assert.Equal(t, librarian.SearchCoverage{}, got, "the zero value, i.e. no observation")

	assert.Equal(t, librarian.SearchCoverage{}, coverageOf(storage.TermCoverage{}))
}

// TestCoverageOf_CarriesTheScale: the idf figures cross the boundary, because the rule
// reads them and a coverage that arrives without them cannot be compared against anything.
//
// RE-PINNED 2026-09-02. It used to carry IDFPresent and IDFAbsent and to assert `Uncovered`
// off that pair, because IDFAbsent was the bar. The bar is IDFHalf now — the idf of this
// corpus's median document frequency, see pkg/librarian's SearchCoverage.Uncovered — so
// this asserts that the THIRD figure crosses too. Without it a coverage arrives at the rule
// with the rule's own reference missing, which is the hazard the other two are carried for.
func TestCoverageOf_CarriesTheScale(t *testing.T) {
	got := coverageOf(storage.TermCoverage{
		Present: []string{"the"}, Absent: []string{"kubernetes"}, Known: true,
		IDFPresent: 0.005, IDFAbsent: 5.308, IDFHalf: math.Ln2, IDFTop: 4.0,
	})
	assert.InDelta(t, 0.005, got.IDFPresent, 1e-9)
	assert.InDelta(t, 5.308, got.IDFAbsent, 1e-9)
	assert.InDelta(t, math.Ln2, got.IDFHalf, 1e-9)
	assert.True(t, got.Uncovered(),
		"one present term that every document carries is not a term the corpus tells "+
			"documents apart by, and the rule reads the bar rather than the count")

	// The same shape with an informative present term is NOT uncovered.
	got = coverageOf(storage.TermCoverage{
		Present: []string{"liveness"}, Absent: []string{"kubernetes"}, Known: true,
		IDFPresent: 4.220, IDFAbsent: 5.318, IDFHalf: math.Ln2, IDFTop: 4.220,
	})
	assert.False(t, got.Uncovered())

	// And the bar itself is what a coverage can arrive without: an older producer that
	// carried the two figures the rule USED to read leaves the rule nothing to compare.
	got = coverageOf(storage.TermCoverage{
		Present: []string{"the"}, Absent: []string{"kubernetes"}, Known: true,
		IDFPresent: 0.005, IDFAbsent: 5.308,
	})
	assert.False(t, got.Uncovered(),
		"no bar crossed the boundary, so there is nothing to compare against and an "+
			"absent measurement must never read as the firing condition")
}

// TestCoverageOf_QueryWithNoTermsIsNotUncovered: a query that tokenizes to nothing had no
// terms to look for. Zero terms is its own condition.
func TestCoverageOf_QueryWithNoTermsIsNotUncovered(t *testing.T) {
	got := coverageOf(storage.TermCoverage{Known: true})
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
	got := coverageOf(storage.TermCoverage{Absent: many, Known: true})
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
