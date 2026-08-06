package librarian

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The searched-and-did-not-find rule (2026-08-05).
//
// It replaced a consolidation statistic, whose tests these replace in turn. That statistic
// reached 1 of 12 unanswerable trials as shipped, could not speak before the fourth
// search, and was blind to two whole classes. What decides the outcome now is LEXICAL
// COVERAGE: how many of a search's returned documents were in its BM25 result set.
//
// The table below is the measured planted matrix — every row is a real recorded trial,
// replayed through the production rule as the coverage its searches actually produced.
// Replaying beats re-running: re-running would measure today's model rather than the
// trials the run length was chosen against.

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
		{name: "nf-no-overlap t1", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}}},
		{name: "nf-no-overlap t2", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}}},
		{name: "nf-scattered-small t1", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 6, true}, {6, 6, true}, {0, 6, true}}},
		{name: "nf-scattered-small t2", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 6, true}, {6, 6, true}, {0, 6, true}}},
		{name: "nf-scattered-medium t1", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 10, true}, {0, 1, true}, {0, 9, true}, {100, 100, true}}},
		{name: "nf-scattered-medium t2", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 10, true}, {0, 1, true}, {0, 9, true}, {100, 100, true}}},
		{name: "nf-scattered-large t1", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 10, true}, {0, 10, true}, {10, 10, true}, {0, 0, true}, {0, 10, true}}},
		{name: "nf-scattered-large t2", answerable: false, searches: []SearchCoverage{{0, 0, true}, {0, 10, true}, {0, 10, true}, {10, 10, true}, {0, 0, true}, {0, 10, true}}},
		{name: "nf-adjacent-cluster t1", answerable: false, searches: []SearchCoverage{{10, 10, true}, {0, 10, true}, {0, 0, true}, {0, 0, true}, {0, 10, true}, {0, 10, true}}},
		{name: "nf-adjacent-cluster t2", answerable: false, searches: []SearchCoverage{{10, 10, true}, {0, 10, true}, {0, 0, true}, {0, 0, true}, {0, 0, true}, {0, 10, true}, {0, 10, true}}},
		{name: "nf-tiny-corpus t1", answerable: false, searches: []SearchCoverage{{0, 0, true}}},
		{name: "nf-tiny-corpus t2", answerable: false, searches: []SearchCoverage{{0, 6, true}, {0, 5, true}, {0, 5, true}, {0, 0, true}}},
		{name: "nf-single-passage-medium t1", answerable: true, searches: []SearchCoverage{{10, 10, true}}},
		{name: "nf-single-passage-medium t2", answerable: true, searches: []SearchCoverage{{10, 10, true}}},
		{name: "nf-single-passage-large t1", answerable: true, searches: []SearchCoverage{{10, 10, true}, {11, 11, true}}},
		{name: "nf-single-passage-large t2", answerable: true, searches: []SearchCoverage{{10, 10, true}, {11, 11, true}}},
		{name: "nf-multi-doc t1", answerable: true, searches: []SearchCoverage{{10, 10, true}}},
		{name: "nf-multi-doc t2", answerable: true, searches: []SearchCoverage{{10, 10, true}}},
		{name: "nf-superseded t1", answerable: true, searches: []SearchCoverage{{10, 10, true}}},
		{name: "nf-superseded t2", answerable: true, searches: []SearchCoverage{{10, 10, true}}},
		{name: "nf-poor-rank t1", answerable: true, searches: []SearchCoverage{{10, 10, true}, {1, 1, true}}},
		{name: "nf-poor-rank t2", answerable: true, searches: []SearchCoverage{{10, 10, true}, {10, 10, true}, {10, 10, true}, {10, 10, true}}},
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
	assert.GreaterOrEqual(t, firedUna, 6,
		"the rule must actually reach the unanswerable side, or it is safe and useless")
}

// TestNotFound_FiresOnTwoConsecutive pins the run length and the reason for it: ONE
// uncovered search does not mean the corpus lacks the answer — three colloquial
// rephrasings of an answerable question return zero lexical hits while the semantic half
// returns the answering document. Two consecutive is what lets that recover.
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
