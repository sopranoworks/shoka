package librarian

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The searched-and-did-not-find rule (2026-08-05; recalibrated 2026-08-08).
//
// What decides the outcome is LEXICAL COVERAGE, and in 2026-08-08 the statistic changed:
// it counted a search's returned DOCUMENTS that were in the BM25 result set, and BM25
// admits a document when any single query term matches — so "helm shoka" read 10 of 10
// covered in a corpus containing no "helm" at all. It now counts the query's TERMS that
// exist in the corpus.
//
// A different statistic has a different distribution, so the run length was re-derived
// rather than carried over, and the table below was RE-MEASURED — every row is a real
// recorded trial from the planted matrix under the new statistic, replayed through the
// production rule. Replaying beats re-running: re-running would measure today's model
// rather than the trials the run length was chosen against.
//
// The two sides now separate by construction rather than by margin. Every answerable
// search has at least one term present — nf-poor-rank, the answerable case whose answering
// document shares no term with its question, reads 1 of 2 — so no answerable trial has an
// uncovered search at all, and the longest answerable run is ZERO. On the unanswerable side
// every trial reaches two consecutive.

func replayCoverage(t *testing.T, searches []SearchCoverage) *searchExhaustion {
	t.Helper()
	s := newSearchExhaustion()
	for _, c := range searches {
		s.observe("q", []Hit{{Path: "p.md"}}, c)
	}
	return s
}

func TestNotFound_BothDirections_AgainstMeasuredCoverage(t *testing.T) {
	cases := []struct {
		name       string
		answerable bool
		searches   []SearchCoverage
	}{
		{name: "nf-no-overlap t1", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 4, Known: true}, {Covered: 0, Total: 2, Known: true}}},
		{name: "nf-no-overlap t2", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 4, Known: true}, {Covered: 0, Total: 2, Known: true}}},
		{name: "nf-scattered-small t1", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 1, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-scattered-small t2", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 1, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-scattered-medium t1", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 1, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-scattered-medium t2", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 1, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-scattered-large t1", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 1, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-scattered-large t2", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 1, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-adjacent-cluster t1", answerable: false, searches: []SearchCoverage{{Covered: 2, Total: 6, Known: true}, {Covered: 0, Total: 2, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-adjacent-cluster t2", answerable: false, searches: []SearchCoverage{{Covered: 2, Total: 5, Known: true}, {Covered: 0, Total: 4, Known: true}, {Covered: 0, Total: 1, Known: true}}},
		{name: "nf-tiny-corpus t1", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 6, Known: true}, {Covered: 0, Total: 5, Known: true}}},
		{name: "nf-tiny-corpus t2", answerable: false, searches: []SearchCoverage{{Covered: 0, Total: 6, Known: true}, {Covered: 0, Total: 5, Known: true}}},
		{name: "nf-single-passage-medium t1", answerable: true, searches: []SearchCoverage{{Covered: 3, Total: 3, Known: true}, {Covered: 2, Total: 2, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}}},
		{name: "nf-single-passage-medium t2", answerable: true, searches: []SearchCoverage{{Covered: 3, Total: 3, Known: true}, {Covered: 2, Total: 2, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}}},
		{name: "nf-single-passage-large t1", answerable: true, searches: []SearchCoverage{{Covered: 3, Total: 3, Known: true}, {Covered: 2, Total: 2, Known: true}, {Covered: 2, Total: 2, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}}},
		{name: "nf-single-passage-large t2", answerable: true, searches: []SearchCoverage{{Covered: 3, Total: 3, Known: true}, {Covered: 2, Total: 2, Known: true}, {Covered: 2, Total: 2, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}, {Covered: 3, Total: 3, Known: true}, {Covered: 4, Total: 4, Known: true}}},
		{name: "nf-multi-doc t1", answerable: true, searches: []SearchCoverage{{Covered: 4, Total: 4, Known: true}, {Covered: 2, Total: 2, Known: true}}},
		{name: "nf-multi-doc t2", answerable: true, searches: []SearchCoverage{{Covered: 4, Total: 4, Known: true}, {Covered: 2, Total: 2, Known: true}}},
		{name: "nf-superseded t1", answerable: true, searches: []SearchCoverage{{Covered: 3, Total: 3, Known: true}}},
		{name: "nf-superseded t2", answerable: true, searches: []SearchCoverage{{Covered: 3, Total: 3, Known: true}}},
		{name: "nf-poor-rank t1", answerable: true, searches: []SearchCoverage{{Covered: 1, Total: 2, Known: true}}},
		{name: "nf-poor-rank t2", answerable: true, searches: []SearchCoverage{{Covered: 1, Total: 2, Known: true}}},
	}
	firedUna, firedAns, ans, una := 0, 0, 0, 0
	for _, tc := range cases {
		s := replayCoverage(t, tc.searches)
		_, longest, fired := s.stat()
		if tc.answerable {
			ans++
			assert.False(t, fired,
				"%s must NOT fire — an answerable question refused is the failure that matters "+
					"(longest uncovered run %d, fires at %d)", tc.name, longest, uncoveredRun)
			if fired {
				firedAns++
			}
			continue
		}
		una++
		if fired {
			firedUna++
		}
	}
	// Guard the guard: a table that lost one side would still pass every assertion above.
	assert.Equal(t, 10, ans, "the answerable half is what makes this a both-directions check")
	assert.Equal(t, 12, una)
	assert.Zero(t, firedAns, "no false refusals")
	assert.Equal(t, 12, firedUna,
		"per-term coverage reaches EVERY unanswerable trial; the document-level statistic it "+
			"replaced reached 3 of 6, and took eight steps to do it")
}

// TestNotFound_FiresOnTwoConsecutive pins the run length, RE-DERIVED for the term-level
// statistic (2026-08-08) rather than carried over.
//
// On the re-measured planted matrix both 1 and 2 give the same result — 12 of 12
// unanswerable trials fire and 0 of 10 answerable ones do — so the data does not choose
// between them and the tiebreak has to be stated. Two is kept because it dominates: it
// detects exactly as often here and leaves a whole extra search of headroom on the
// answerable side, and there is recorded evidence of the failure mode one would be exposed
// to (2026-08-05-design-first-search-signal §2 measured three colloquial rephrasings of an
// ANSWERABLE question whose words the corpus does not use). Requiring a second consecutive
// uncovered search is what lets a badly-worded question recover by re-querying, which is
// what the loop does anyway.
func TestNotFound_FiresOnTwoConsecutive(t *testing.T) {
	uncov := SearchCoverage{Covered: 0, Total: 10, Known: true}
	cov := SearchCoverage{Covered: 10, Total: 10, Known: true}

	one := replayCoverage(t, []SearchCoverage{uncov})
	_, longest, fired := one.stat()
	assert.False(t, fired, "one uncovered search must not refuse")
	assert.Equal(t, 1, longest)

	two := replayCoverage(t, []SearchCoverage{uncov, uncov})
	_, longest, fired = two.stat()
	assert.True(t, fired)
	assert.Equal(t, 2, longest)

	// A covered search between them breaks the run: the model found its words.
	broken := replayCoverage(t, []SearchCoverage{uncov, cov, uncov})
	_, longest, fired = broken.stat()
	assert.False(t, fired, "the run must be CONSECUTIVE")
	assert.Equal(t, 1, longest)
}

// TestNotFound_ZeroResultsNeitherFiresNorExtends: a search that returned NOTHING had
// nothing to cover. Zero-results is a separate condition, and conflating them would
// double-count it. The consequence — a corpus sharing no vocabulary with the question is
// not reached by this rule — is a known limit, not an oversight.
func TestNotFound_ZeroResultsNeitherFiresNorExtends(t *testing.T) {
	empty := SearchCoverage{Covered: 0, Total: 0, Known: true}
	uncov := SearchCoverage{Covered: 0, Total: 10, Known: true}

	allEmpty := replayCoverage(t, []SearchCoverage{empty, empty, empty, empty, empty, empty})
	_, longest, fired := allEmpty.stat()
	assert.False(t, fired, "six empty searches must not refuse")
	assert.Zero(t, longest)

	// Nor does an empty search BREAK a run: it says nothing either way.
	across := replayCoverage(t, []SearchCoverage{uncov, empty, uncov})
	_, longest, fired = across.stat()
	assert.True(t, fired, "the two uncovered searches stay adjacent across the empty one")
	assert.Equal(t, 2, longest)
}

// TestNotFound_UnmeasurableNeverRefuses is the absent-input-looks-like-firing-input
// hazard, now that a refusal is wired. A corpus with no lexical half, or a degraded index,
// reports Known false — and that must never accumulate a run.
func TestNotFound_UnmeasurableNeverRefuses(t *testing.T) {
	unknown := SearchCoverage{}
	s := replayCoverage(t, []SearchCoverage{unknown, unknown, unknown, unknown, unknown, unknown})
	obs, longest, fired := s.stat()
	require.Len(t, obs, 6, "the observations are still recorded")
	assert.False(t, fired, "an unmeasurable corpus must never refuse")
	assert.Zero(t, longest)

	// And it does not break a run either.
	uncov := SearchCoverage{Covered: 0, Total: 10, Known: true}
	across := replayCoverage(t, []SearchCoverage{uncov, unknown, uncov})
	_, _, fired = across.stat()
	assert.True(t, fired, "an unmeasurable search says nothing, so it separates nothing")
}

// TestNotFound_OutcomeNeverAssertsAbsence is the honesty requirement, asserted rather than
// trusted: Shoka can know it searched and did not find; it cannot know a fact is absent.
func TestNotFound_OutcomeNeverAssertsAbsence(t *testing.T) {
	s := newSearchExhaustion()
	uncov := SearchCoverage{Covered: 0, Total: 3, Known: true}
	s.observe("kubernetes", []Hit{{Path: "reports/a.md"}}, uncov)
	s.observe("helm chart", []Hit{{Path: "reports/b.md"}}, uncov)
	out := s.notFoundAnswer()

	assert.Contains(t, out, "did not find material answering this question")
	assert.Contains(t, out, `"kubernetes"`)
	assert.Contains(t, out, `"helm chart"`)
	assert.Contains(t, out, "reports/a.md")
	assert.Contains(t, out, "no document containing any of the terms searched for",
		"the outcome must name what was actually observed")
	assert.Contains(t, out, "asking again that way may find it",
		"a rephrase is the actionable response, and the outcome should say so")

	low := strings.ToLower(out)
	for _, forbidden := range []string{"is not in the corpus", "does not exist", "no such", "absent from"} {
		assert.NotContains(t, low, forbidden)
	}
	const strong = "the corpus does not contain the answer"
	assert.Equal(t, 1, strings.Count(low, strong))
	i := strings.Index(low, strong)
	require.Positive(t, i)
	assert.Contains(t, low[:i], "not a claim that")
}

// TestNotFound_NilTrackerIsInert is the fail-open path: with detection disabled no tracker
// is built, and nil must be safe at every call site.
func TestNotFound_NilTrackerIsInert(t *testing.T) {
	var s *searchExhaustion
	assert.NotPanics(t, func() {
		s.observe("q", []Hit{{Path: "a.md"}}, SearchCoverage{Covered: 0, Total: 5, Known: true})
		assert.False(t, s.exhausted())
		obs, longest, fired := s.stat()
		assert.Nil(t, obs)
		assert.Zero(t, longest)
		assert.False(t, fired)
		assert.Empty(t, s.notFoundAnswer())
	})
}
