package librariansrc

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The lexical-coverage capability's arithmetic.
//
// It counts query TERMS that exist in the corpus at all, not RETURNED DOCUMENTS carrying a
// BM25 score. BM25 admits a document when ANY single query term matches, so by documents
// "helm shoka" would read 10 of 10 covered in a corpus where "helm" appears nowhere —
// every one of those documents contains "shoka", and the informative half of the query
// would be invisible.
//
// # No verdict is asserted in this file
//
// The predicate over this statistic is deleted (pkg/librarian/coverage.go), so what these
// pin is the TRANSLATION and nothing else: the counts, the named terms, the scale figures
// and the Known distinction crossing the boundary intact. Named one by one, because none is
// dropped in silence:
//
//   - A query with every term absent, and one with a term surviving, are pinned on the
//     COUNTS, which is the fact that actually crosses.
//   - **TestCoverageOf_CarriesTheScale** is about carriage alone: the figures cross, and
//     nothing reads them.
//   - A query with no terms (Total 0) is pinned on Total and CoveredFraction.
//   - **TestCoverageOf_UnmeasuredIsUnknownNotUncovered** holds that an unmeasured
//     coverage is the zero value and is not a measurement of zero.

func TestCoverageOf_CountsTermsNotDocuments(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageOf_CountsTermsNotDocuments")()
	got := coverageOf(storage.TermCoverage{
		Present: []string{"shoka"},
		Absent:  []string{"helm"},
		Known:   true,
	})
	assert.True(t, got.Known)
	assert.Equal(t, 2, got.Total)
	assert.Equal(t, 1, got.Covered, "one of the two terms exists in the corpus")
	assert.InDelta(t, 0.5, got.CoveredFraction(), 1e-9)
	assert.Equal(t, []string{"helm"}, got.Absent, "and the trace names which term was missing")
}

// TestCoverageOf_EveryTermAbsentIsCountedAndNamed pins what crosses when no term is
// present: the count, the naming, and that a measured search says so.
func TestCoverageOf_EveryTermAbsentIsCountedAndNamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageOf_EveryTermAbsentIsCountedAndNamed")()
	got := coverageOf(storage.TermCoverage{Absent: []string{"kubernetes", "helm"}, Known: true})
	assert.True(t, got.Known)
	assert.Zero(t, got.Covered)
	assert.Equal(t, 2, got.Total)
	assert.Equal(t, []string{"kubernetes", "helm"}, got.Absent)

	got = coverageOf(storage.TermCoverage{
		Present: []string{"shoka"}, Absent: []string{"kubernetes", "helm"}, Known: true,
	})
	assert.Equal(t, 1, got.Covered)
	assert.Equal(t, 3, got.Total)
}

// TestCoverageOf_UnmeasuredIsUnknownNotUncovered: absent input must never look like the
// firing condition.
//
// A DEGRADED answer still reports its coverage. Degraded means the SEMANTIC derivation
// did not run; the term derivation, which is the one that measures coverage, ran and
// reported. Blanking a measured TermCoverage on Degraded would throw the measurement
// away, and the not-found detector could never fire on the degrade route at all.
//
// What survives is the part that was always the point: a coverage that was never MEASURED
// (Known false) is the zero value and never counts as uncovered. That is the same
// distinction, read from the field that actually carries it.
func TestCoverageOf_UnmeasuredIsUnknownNotUncovered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageOf_UnmeasuredIsUnknownNotUncovered")()
	// The shape most likely to be mistaken for a real uncovered query: every term absent,
	// and no measurement behind it.
	got := coverageOf(storage.TermCoverage{Absent: []string{"a", "b"}})
	assert.False(t, got.Known, "an unmeasured coverage measures nothing")
	assert.Equal(t, librarian.SearchCoverage{}, got, "the zero value, i.e. no observation")

	assert.Equal(t, librarian.SearchCoverage{}, coverageOf(storage.TermCoverage{}))
}

// TestCoverageOf_CarriesTheScale: the four idf figures cross the boundary intact.
//
// It asserts only that the four IDF figures are carried across the boundary. **Nothing reads
// any of the four** (pkg/librarian/coverage.go): they are carried because they are the
// corpus's own measurement of the question's terms and a reader of the trace may want them.
func TestCoverageOf_CarriesTheScale(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageOf_CarriesTheScale")()
	got := coverageOf(storage.TermCoverage{
		Present: []string{"the"}, Absent: []string{"kubernetes"}, Known: true,
		IDFPresent: 0.005, IDFAbsent: 5.308, IDFHalf: math.Ln2, IDFTop: 4.0,
	})
	assert.InDelta(t, 0.005, got.IDFPresent, 1e-9)
	assert.InDelta(t, 5.308, got.IDFAbsent, 1e-9)
	assert.InDelta(t, math.Ln2, got.IDFHalf, 1e-9)
	assert.InDelta(t, 4.0, got.IDFTop, 1e-9)

	// A producer that carries none of them is not an error and not a signal: the counts
	// are what they are, and the figures are zero.
	got = coverageOf(storage.TermCoverage{
		Present: []string{"the"}, Absent: []string{"kubernetes"}, Known: true,
	})
	assert.True(t, got.Known)
	assert.Equal(t, 1, got.Covered)
	assert.Zero(t, got.IDFHalf)
}

// TestCoverageOf_QueryWithNoTermsMeasuresNothing: a query that tokenizes to nothing had no
// terms to look for. Zero terms is its own condition, and CoveredFraction refuses to divide
// by it.
func TestCoverageOf_QueryWithNoTermsMeasuresNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageOf_QueryWithNoTermsMeasuresNothing")()
	got := coverageOf(storage.TermCoverage{Known: true})
	assert.True(t, got.Known)
	assert.Zero(t, got.Total)
	assert.Zero(t, got.CoveredFraction())
}

// TestCoverageOf_TraceTermsAreBounded: naming the absent terms is what makes an observation
// readable against the question, but a pathological query must not put an unbounded list in
// a log line.
func TestCoverageOf_TraceTermsAreBounded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageOf_TraceTermsAreBounded")()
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
	defer testspan.Open(t, testspan.Assert, "TestCorpus_ImplementsTheCapability")()
	var c librarian.Corpus = NewCorpus(nil, "ns", "proj")
	_, ok := c.(librarian.LexicalCoverage)
	assert.True(t, ok)
}

// TestCorpus_CoverageResetsBetweenSearches: only the hybrid path can measure coverage, so
// a fulltext-only or degraded search must not report the PREVIOUS search's result. A stale
// positive is worse than no signal.
func TestCorpus_CoverageResetsBetweenSearches(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorpus_CoverageResetsBetweenSearches")()
	c := NewCorpus(nil, "ns", "proj")
	c.noteCoverage(librarian.SearchCoverage{Covered: 9, Total: 10, Known: true})
	assert.True(t, c.CoverageOfLastSearch().Known)

	c.noteCoverage(librarian.SearchCoverage{})
	assert.False(t, c.CoverageOfLastSearch().Known, "reset to unmeasurable, not left stale")
}
