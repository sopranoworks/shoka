package librarian

import (
	"math"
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
// A different statistic has a different distribution, so the rule was re-derived rather
// than carried over, and the table below was RE-MEASURED — every row is a real recorded
// trial from the planted matrix under the new statistic, replayed through the production
// rule. Replaying beats re-running: re-running would measure today's model rather than the
// trials the rule was chosen against.
//
// The two sides separate by construction rather than by margin. Every answerable search
// has at least one term present — nf-poor-rank, the answerable case whose answering
// document shares no term with its question, reads 1 of 2 — so no answerable trial has an
// uncovered search at all. On the unanswerable side every trial has two.
//
// # The RUN went, on 2026-08-28, and this table is why it cost nothing
//
// The rule used to require two CONSECUTIVE uncovered searches; it now requires two, in any
// order. These rows are the evidence that the change trades nothing: replayed through the
// new rule the verdicts are identical, twelve of twelve and none of ten, and the only row
// where adjacency was ever doing work is nf-adjacent-cluster — whose first search finds
// words and whose next two do not, so it fires either way. See notfound.go for why
// adjacency was the wrong shape.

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
		_, uncovered, fired := s.stat()
		if tc.answerable {
			ans++
			assert.False(t, fired,
				"%s must NOT fire — an answerable question refused is the failure that matters "+
					"(uncovered searches %d, fires above 1)", tc.name, uncovered)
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

// TestNotFound_FiresOnTwoUncoveredInAnyOrder pins how many searches it takes, and pins
// that ADJACENCY is not part of it.
//
// # How many: more than one
//
// On the re-measured planted matrix both 1 and 2 give the same result — 12 of 12
// unanswerable trials fire and 0 of 10 answerable ones do — so the data does not choose
// between them and the tiebreak has to be stated. Two is kept because it dominates: it
// detects exactly as often here and leaves a whole extra search of headroom on the
// answerable side, and there is recorded evidence of the failure mode one would be exposed
// to (2026-08-05-design-first-search-signal §2 measured three colloquial rephrasings of an
// ANSWERABLE question whose words the corpus does not use). Requiring a second uncovered
// search is what lets a badly-worded question recover by re-querying, which is what the
// loop does anyway.
//
// # THE LAST CASE CHANGED ITS VERDICT, deliberately (2026-08-28)
//
// It used to be called TestNotFound_FiresOnTwoConsecutive, and it asserted that a covered
// search BETWEEN two uncovered ones prevents the refusal — "the run must be CONSECUTIVE".
// That was wrong, and it was wrong about what the observations are: nothing about the
// corpus changes between two searches, so a search that found words says the corpus holds
// those words and says nothing whatever about the two searches that found none. Adjacency
// is a property of the order the model happened to ask in, and the whole point of reading
// coverage is that the decision is not a property of an order.
//
// The case is re-pinned with the opposite assertion rather than deleted, because the
// sequence it describes is exactly the one the change is about.
func TestNotFound_FiresOnTwoUncoveredInAnyOrder(t *testing.T) {
	uncov := SearchCoverage{Covered: 0, Total: 10, Known: true}
	cov := SearchCoverage{Covered: 10, Total: 10, Known: true}

	one := replayCoverage(t, []SearchCoverage{uncov})
	_, uncovered, fired := one.stat()
	assert.False(t, fired, "one uncovered search must not refuse")
	assert.Equal(t, 1, uncovered)

	two := replayCoverage(t, []SearchCoverage{uncov, uncov})
	_, uncovered, fired = two.stat()
	assert.True(t, fired)
	assert.Equal(t, 2, uncovered)

	// A covered search between them is not a reprieve: it says the corpus holds the
	// words THAT search used, and nothing about the two that found none.
	split := replayCoverage(t, []SearchCoverage{uncov, cov, uncov})
	_, uncovered, fired = split.stat()
	assert.True(t, fired, "two uncovered searches decide it wherever they sit")
	assert.Equal(t, 2, uncovered)

	// And one uncovered search does not become two by being surrounded.
	single := replayCoverage(t, []SearchCoverage{cov, uncov, cov})
	_, uncovered, fired = single.stat()
	assert.False(t, fired)
	assert.Equal(t, 1, uncovered)
}

// TestNotFound_ATermlessQueryIsNeitherEvidence: a query with NO TERMS had nothing to be
// covered or uncovered. Total is the query's term count, so Total 0 is a query that
// tokenized to nothing — not, as this test's comment said until 2026-08-28, "a search that
// returned nothing", which is what Total counted before the statistic became per-term on
// 2026-08-08 and is a description this file carried for twenty days after it stopped being
// true.
func TestNotFound_ATermlessQueryIsNeitherEvidence(t *testing.T) {
	empty := SearchCoverage{Covered: 0, Total: 0, Known: true}
	uncov := SearchCoverage{Covered: 0, Total: 10, Known: true}

	allEmpty := replayCoverage(t, []SearchCoverage{empty, empty, empty, empty, empty, empty})
	_, uncovered, fired := allEmpty.stat()
	assert.False(t, fired, "six termless queries must not refuse")
	assert.Zero(t, uncovered)

	// Nor does one count against the two that did say something.
	across := replayCoverage(t, []SearchCoverage{uncov, empty, uncov})
	_, uncovered, fired = across.stat()
	assert.True(t, fired, "the two uncovered searches decide it")
	assert.Equal(t, 2, uncovered)
}

// TestNotFound_UnmeasurableNeverRefuses is the absent-input-looks-like-firing-input
// hazard, now that a refusal is wired. A corpus with no lexical half, or a wrapper that
// does not forward the capability, reports Known false — and that must never be counted.
func TestNotFound_UnmeasurableNeverRefuses(t *testing.T) {
	unknown := SearchCoverage{}
	s := replayCoverage(t, []SearchCoverage{unknown, unknown, unknown, unknown, unknown, unknown})
	obs, uncovered, fired := s.stat()
	require.Len(t, obs, 6, "the observations are still recorded")
	assert.False(t, fired, "an unmeasurable corpus must never refuse")
	assert.Zero(t, uncovered)

	// And it does not count against the two that said something either.
	uncov := SearchCoverage{Covered: 0, Total: 10, Known: true}
	across := replayCoverage(t, []SearchCoverage{uncov, unknown, uncov})
	_, _, fired = across.stat()
	assert.True(t, fired, "an unmeasurable search says nothing, so it decides nothing")
}

// TestNotFound_AScaleThatWasNeverMeasuredIsNotUncovered is the same hazard arriving through
// a FIELD rather than through the capability: a coverage carrying terms but no idf — a
// hand-built value, an older producer, a wrapper that copied the counts and not the bar
// — must not read as "the corpus holds nothing informative".
//
// RE-PINNED 2026-09-02. It used to build the "with the scale" half as
// `{IDFPresent: 0.005, IDFAbsent: 5.308}` and read the absence of IDFAbsent as the missing
// measurement, because the bar WAS IDFAbsent. The bar is IDFHalf now — see
// SearchCoverage.Uncovered for why the old one was a square-root law — so a value carrying
// IDFAbsent and no IDFHalf is exactly the "older producer" this test is about, and the
// hazard it guards is unchanged: an absent bar must never read as the firing condition.
func TestNotFound_AScaleThatWasNeverMeasuredIsNotUncovered(t *testing.T) {
	noScale := SearchCoverage{Covered: 2, Total: 5, Known: true}
	assert.False(t, noScale.Uncovered(), "there is no bar to compare against")

	// A producer that carried the old reference and not the new one is the same absence.
	oldProducer := SearchCoverage{Covered: 2, Total: 5, Known: true, IDFPresent: 0.005, IDFAbsent: 5.308}
	assert.False(t, oldProducer.Uncovered(),
		"IDFAbsent is no longer the bar, and a coverage without IDFHalf carries no bar at all")

	s := replayCoverage(t, []SearchCoverage{noScale, noScale, noScale})
	_, uncovered, fired := s.stat()
	assert.False(t, fired)
	assert.Zero(t, uncovered)

	// The same shape WITH the bar, and the corpus holding only a word it uses
	// everywhere, is uncovered — this is the half added on 2026-08-28.
	scaled := SearchCoverage{Covered: 2, Total: 5, Known: true,
		IDFPresent: 0.005, IDFAbsent: 5.308, IDFHalf: math.Ln2, IDFTop: 4.0}
	assert.True(t, scaled.Uncovered())
	two := replayCoverage(t, []SearchCoverage{scaled, scaled})
	_, uncovered, fired = two.stat()
	assert.True(t, fired)
	assert.Equal(t, 2, uncovered)
}

// TestCoverage_TheNewBarNeverAddsARefusal is the safety property of the 2026-09-02 change,
// asserted rather than argued: every search the OLD bar called covered, the new one calls
// covered, so no question that was answered becomes declined.
//
// The old bar was log(2N+2)/2 and the new one is log 2, and log(2N+2)/2 >= log 2 for every
// N >= 1 with equality at N = 1 — so the implication holds for every corpus size and not
// only for the ones a fixture happens to build. The sweep runs the two predicates against
// each other over every size and over every document frequency that size admits, which is
// the whole input space of the comparison.
func TestCoverage_TheNewBarNeverAddsARefusal(t *testing.T) {
	idf := func(n int, df float64) float64 { return math.Log(1 + (float64(n)-df+0.5)/(df+0.5)) }
	strictlyLooser := 0
	for n := 1; n <= 500; n++ {
		half := idf(n, float64(n)/2)
		absent := idf(n, 0)
		top := idf(n, 1)
		for df := 1; df <= n; df++ {
			present := idf(n, float64(df))
			c := SearchCoverage{Covered: 1, Total: 2, Known: true,
				IDFPresent: present, IDFAbsent: absent, IDFHalf: half, IDFTop: top}
			oldUncovered := 2*present <= absent
			if !c.Uncovered() {
				continue
			}
			require.Truef(t, oldUncovered,
				"N=%d df=%d: the new bar declines a search the old one answered", n, df)
		}
		// And the two are not the same predicate, which a green above would also allow.
		for df := 1; df <= n; df++ {
			present := idf(n, float64(df))
			if 2*present <= absent && present > half {
				strictlyLooser++
			}
		}
	}
	assert.Positive(t, strictlyLooser,
		"the two bars must actually differ somewhere, or this test asserts nothing")
	t.Logf("(N, df) pairs the old bar declined and the new one answers: %d, over N in 1..500",
		strictlyLooser)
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
		obs, uncovered, fired := s.stat()
		assert.Nil(t, obs)
		assert.Zero(t, uncovered)
		assert.False(t, fired)
		assert.Empty(t, s.notFoundAnswer())
	})
}
