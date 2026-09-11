package librariansrc

import (
	"math"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The lexical-coverage capability's arithmetic (2026-08-05, rewritten 2026-08-08 when the
// statistic changed).
//
// It used to count RETURNED DOCUMENTS carrying a BM25 score. BM25 admits a document when
// ANY single query term matches, so "helm shoka" read 10 of 10 covered in a corpus where
// "helm" appears nowhere — every one of those documents contained "shoka", and the
// informative half of the query was invisible. It counts query TERMS that exist in the
// corpus at all.
//
// # Every verdict assertion in this file went on 2026-09-09
//
// The predicate over this statistic is deleted (pkg/librarian/coverage.go), so what these
// pin is the TRANSLATION and nothing else: the counts, the named terms, the scale figures
// and the Known distinction crossing the boundary intact. Named one by one, because none is
// dropped in silence:
//
//   - **TestCoverageOf_UncoveredIsEveryTermAbsent** asserted `Uncovered()` true when every
//     term is absent and false when one survives. RETIRED as a verdict; re-pinned below on
//     the COUNTS, which is the fact that actually crosses.
//   - **TestCoverageOf_CarriesTheScale** asserted the verdict off IDFHalf three ways.
//     RE-PINNED on the carriage alone: the figures still cross, and nothing reads them.
//   - **TestCoverageOf_QueryWithNoTermsIsNotUncovered** asserted that Total 0 is not
//     uncovered. RETIRED; the shape it describes is pinned on Total and CoveredFraction.
//   - The `Uncovered()` line in **TestCoverageOf_CountsTermsNotDocuments** and in
//     **TestCoverageOf_UnmeasuredIsUnknownNotUncovered** went the same way; both tests keep
//     everything else they asserted, and the second keeps its whole point — an unmeasured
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

// TestCoverageOf_EveryTermAbsentIsCountedAndNamed. It was
// TestCoverageOf_UncoveredIsEveryTermAbsent, and it asserted the first half of the deleted
// rule — none present fires — plus that one surviving term does not. What is left is what
// crosses: the count, the naming, and that a measured search says so.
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
// RE-PINNED 2026-09-09, and it is now the only thing this asserts. It used to read the
// verdict off IDFHalf three ways — one present term every document carries is uncovered, an
// informative one is not, and a coverage arriving without the bar is neither. **Nothing
// reads any of the four now** (pkg/librarian/coverage.go): they are carried because they are
// the corpus's own measurement of the question's terms and a reader of the trace may want
// them. That they are still produced for no reader is on the record in open.md, not repaired
// here.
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
