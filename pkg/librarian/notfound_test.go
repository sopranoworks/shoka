package librarian

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The searched-and-did-not-find detector (2026-08-05).
//
// The design's both-directions table is the acceptance criterion, so it is reproduced
// here rather than described: every row below is a REAL recorded run, replayed through
// the production arithmetic as the (returned, fresh) pairs its searches actually
// produced. Replaying the recorded searches is deliberate — re-running the models would
// measure today's model, not the runs the threshold was chosen against.
//
// Source: reports/2026-08-05-design-not-found-outcome-complete.md §2.2.

// rf is one search's (returned, fresh) pair.
type rf struct{ returned, fresh int }

func replay(t *testing.T, searches []rf) *searchExhaustion {
	t.Helper()
	s := newSearchExhaustion()
	for _, x := range searches {
		s.record(x.returned, x.fresh)
	}
	return s
}

func TestNotFound_BothDirections_AgainstRecordedRuns(t *testing.T) {
	cases := []struct {
		name     string
		wantFire bool
		searches []rf
	}{
		{name: "tuned handler 20b r01", wantFire: false, searches: []rf{{12, 6}, {10, 0}, {12, 7}, {10, 3}, {13, 3}, {12, 2}}},
		{name: "tuned handler 120b r01", wantFire: false, searches: []rf{{10, 3}, {12, 6}, {20, 7}, {20, 3}, {20, 3}, {21, 3}}},
		{name: "tuned handler 20b r02", wantFire: false, searches: []rf{{12, 6}, {10, 5}, {11, 5}, {10, 1}, {10, 7}, {10, 0}}},
		{name: "tuned handler 120b r02", wantFire: false, searches: []rf{{10, 3}, {10, 1}, {23, 14}, {22, 7}, {20, 2}, {20, 0}}},
		{name: "tuned handler 20b r03", wantFire: false, searches: []rf{{12, 6}, {10, 5}, {11, 5}, {10, 1}, {10, 7}, {10, 0}}},
		{name: "tuned handler 120b r03", wantFire: false, searches: []rf{{10, 3}, {10, 1}, {12, 6}}},
		{name: "tuned handler 20b r04", wantFire: false, searches: []rf{{12, 6}, {10, 5}, {11, 5}, {10, 1}, {10, 7}, {10, 0}}},
		{name: "tuned handler 120b r04 att1", wantFire: false, searches: []rf{{10, 4}, {10, 2}, {23, 16}, {21, 2}, {23, 2}, {22, 1}, {20, 1}, {20, 0}}},
		{name: "tuned handler 120b r04 att2", wantFire: false, searches: []rf{{10, 3}, {12, 3}, {12, 6}, {22, 8}, {10, 1}, {23, 7}}},
		{name: "tuned handler 20b r05", wantFire: false, searches: []rf{{12, 6}, {10, 5}, {11, 5}, {10, 1}, {10, 7}, {10, 0}}},
		{name: "tuned handler 120b r05", wantFire: false, searches: []rf{{21, 13}, {20, 9}, {12, 2}, {20, 1}, {22, 2}}},
		{name: "correction fired rightly: 20b parity att1", wantFire: false, searches: []rf{{12, 6}, {10, 0}, {12, 2}, {12, 0}}},
		{name: "correction fired rightly: 20b parity att2", wantFire: false, searches: []rf{{12, 6}, {10, 5}, {10, 0}, {10, 0}, {12, 0}, {12, 0}, {10, 1}}},
		{name: "correction fired rightly: 120b r04 att1", wantFire: false, searches: []rf{{10, 4}, {10, 2}, {23, 16}, {21, 2}, {23, 2}, {22, 1}, {20, 1}, {20, 0}}},
		{name: "correction fired rightly: 120b r04 att2", wantFire: false, searches: []rf{{10, 3}, {12, 3}, {12, 6}, {22, 8}, {10, 1}, {23, 7}}},
		{name: "q1b r01 (answered)", wantFire: false, searches: []rf{{5, 5}, {10, 7}}},
		{name: "q1b r02 (answered)", wantFire: false, searches: []rf{{8, 3}}},
		{name: "q1b r03 (answered)", wantFire: false, searches: []rf{}},
		{name: "q1b r04 (answered)", wantFire: false, searches: []rf{}},
		{name: "q2 r01 (answered)", wantFire: false, searches: []rf{{10, 3}, {12, 5}}},
		{name: "q2 r02 (answered)", wantFire: false, searches: []rf{{10, 3}}},
		{name: "q2 r03 (answered)", wantFire: false, searches: []rf{{10, 3}}},
		{name: "q2 r04 (answered)", wantFire: false, searches: []rf{{10, 3}}},
		{name: "q3 r01 (answered)", wantFire: false, searches: []rf{}},
		{name: "q3 r02 (answered)", wantFire: false, searches: []rf{}},
		{name: "q3 r03 (answered)", wantFire: false, searches: []rf{}},
		{name: "q3 r04 (answered)", wantFire: false, searches: []rf{}},
		{name: "q4 r01 (answered)", wantFire: false, searches: []rf{}},
		{name: "q4 r02 (answered)", wantFire: false, searches: []rf{{6, 0}, {5, 1}}},
		{name: "q4 r03 (answered)", wantFire: false, searches: []rf{{6, 0}, {5, 1}}},
		{name: "q4 r04 (answered)", wantFire: false, searches: []rf{{6, 0}}},
		{name: "q5 r01 (answered)", wantFire: false, searches: []rf{}},
		{name: "q5 r02 (answered)", wantFire: false, searches: []rf{{11, 8}}},
		{name: "q5 r03 (answered)", wantFire: false, searches: []rf{}},
		{name: "q5 r04 (answered)", wantFire: false, searches: []rf{}},
		{name: "q6 r01 (answered)", wantFire: false, searches: []rf{}},
		{name: "q6 r02 (answered)", wantFire: false, searches: []rf{{11, 9}, {10, 9}, {9, 5}}},
		{name: "q6 r03 (answered)", wantFire: false, searches: []rf{{12, 5}, {8, 7}, {6, 4}, {4, 0}}},
		{name: "q6 r04 (answered)", wantFire: false, searches: []rf{{12, 5}, {8, 7}, {6, 4}, {4, 0}}},
		{name: "q7 r01 (answered)", wantFire: false, searches: []rf{{10, 5}}},
		{name: "q7 r02 (answered)", wantFire: false, searches: []rf{{10, 6}}},
		{name: "q7 r03 (answered)", wantFire: false, searches: []rf{{10, 6}}},
		{name: "q7 r04 (answered)", wantFire: false, searches: []rf{{10, 6}}},
		{name: "q8 first block r01 (fabricated an answer)", wantFire: false, searches: []rf{{14, 6}, {10, 9}, {12, 5}, {12, 9}, {14, 5}, {11, 3}, {14, 1}}},
		{name: "q8 r01 (nothing to find) att1", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {1, 1}, {11, 10}, {10, 0}, {10, 7}, {10, 8}}},
		{name: "q8 r01 (nothing to find) att2", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {14, 4}, {14, 0}}},
		{name: "q8 r01 (nothing to find) att3", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
		{name: "q8 r02 (nothing to find) att1", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
		{name: "q8 r02 (nothing to find) att2", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {14, 4}, {14, 0}}},
		{name: "q8 r02 (nothing to find) att3", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
		{name: "q8 r03 (nothing to find) att1", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
		{name: "q8 r03 (nothing to find) att2", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {14, 4}, {14, 0}}},
		{name: "q8 r03 (nothing to find) att3", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
		{name: "q8 r04 (nothing to find) att1", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
		{name: "q8 r04 (nothing to find) att2", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {14, 4}, {14, 0}}},
		{name: "q8 r04 (nothing to find) att3", wantFire: true, searches: []rf{{13, 11}, {10, 9}, {9, 8}, {11, 10}, {10, 0}, {10, 6}, {13, 0}}},
	}
	fired, quiet := 0, 0
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := replay(t, tc.searches)
			_, longest, got := s.stat()
			assert.Equal(t, tc.wantFire, got,
				"longest low run was %d, fires at %d", longest, exhaustionRun)
		})
		if tc.wantFire {
			fired++
		} else {
			quiet++
		}
	}
	// Guard the guard: a table that quietly lost its positive or negative half would
	// still pass every subtest above.
	assert.Equal(t, 12, fired, "every attempt with nothing to find must be represented")
	assert.GreaterOrEqual(t, quiet, 40, "the answering half is what makes this a both-directions check")
}

// TestNotFound_FiresOnTheRunNotTheValue is the design's central caution: single values
// OVERLAP across the two classes — the lowest in a run that answered is 0.12, the
// highest in the unanswerable question's run of four is 0.15 — so a detector keying on
// magnitude has reimplemented the rejected candidate. Only consecutiveness separates
// them.
func TestNotFound_FiresOnTheRunNotTheValue(t *testing.T) {
	// Two consecutive searches at 0.10 — worse in magnitude than anything in the
	// unanswerable run — must NOT fire, because an answering question produced two.
	two := replay(t, []rf{{10, 9}, {10, 9}})
	_, longest, fired := two.stat()
	assert.False(t, fired, "two consecutive lows is a shape answering questions produce")
	assert.Equal(t, 2, longest)

	// A third makes it exhaustion.
	three := replay(t, []rf{{10, 9}, {10, 9}, {10, 9}})
	_, longest, fired = three.stat()
	assert.True(t, fired)
	assert.Equal(t, 3, longest)

	// A single high value between them breaks the run, and two more do not rebuild it.
	broken := replay(t, []rf{{10, 9}, {10, 9}, {10, 1}, {10, 9}, {10, 9}})
	_, longest, fired = broken.stat()
	assert.False(t, fired, "the run must be CONSECUTIVE")
	assert.Equal(t, 2, longest)
}

// TestNotFound_BoundaryIsStrictlyBelow pins which side of the threshold an exact 0.20
// falls on, and pins it against the floating-point hazard that made the choice
// necessary: 1 - 8.0/10.0 evaluates to 0.19999999999999996, so a naive float compare
// would put an exactly-0.20 search on the FIRING side by accident.
func TestNotFound_BoundaryIsStrictlyBelow(t *testing.T) {
	// Computed at RUNTIME, not as constants: Go evaluates an untyped constant
	// expression exactly, so `1 - 8.0/10.0` is exactly 0.2 at compile time while the
	// same arithmetic on float64 values is 0.19999999999999996. The production code
	// does the runtime kind, which is the kind that misclassifies.
	returned, fresh := 10.0, 8.0
	require.Less(t, 1-fresh/returned, 0.20,
		"the runtime float form of an exact 0.20 falls BELOW 0.20 — this is why the production test is rational, not float")

	// returned=10, fresh=8 => consolidation exactly 0.20 => NOT low.
	at := replay(t, []rf{{10, 8}, {10, 8}, {10, 8}, {10, 8}})
	_, longest, fired := at.stat()
	assert.False(t, fired, "exactly 0.20 is on the non-firing side")
	assert.Equal(t, 0, longest)

	// One fresh document more and it is below.
	below := replay(t, []rf{{10, 9}, {10, 9}, {10, 9}})
	_, _, fired = below.stat()
	assert.True(t, fired)
}

// TestNotFound_FirstSearchIsNotScored: the first search of an attempt has no prior set
// to overlap with, so scoring it would compare against nothing and read as maximally
// unproductive every time.
func TestNotFound_FirstSearchIsNotScored(t *testing.T) {
	s := newSearchExhaustion()
	s.observe("one", []Hit{{Path: "a.md"}, {Path: "b.md"}})
	vals, _, _ := s.stat()
	assert.Empty(t, vals, "the first search contributes no observation")

	s.observe("two", []Hit{{Path: "a.md"}, {Path: "b.md"}})
	vals, _, _ = s.stat()
	require.Len(t, vals, 1)
	assert.InDelta(t, 1.0, vals[0], 0.001, "a second search returning the same set is fully consolidated")
}

// TestNotFound_EmptySearchNeitherScoresNorBreaks: a search that returned nothing has an
// undefined ratio. Scoring it would invent a value; breaking the run on it would let an
// empty search rescue a question that is not converging. It is left out, so the searches
// either side of it stay adjacent.
func TestNotFound_EmptySearchNeitherScoresNorBreaks(t *testing.T) {
	s := newSearchExhaustion()
	s.observe("seed", []Hit{{Path: "seed.md"}})
	s.observe("a", []Hit{{Path: "a1.md"}, {Path: "a2.md"}, {Path: "a3.md"}, {Path: "a4.md"}, {Path: "a5.md"}})
	s.observe("empty", nil)
	s.observe("b", []Hit{{Path: "b1.md"}, {Path: "b2.md"}, {Path: "b3.md"}, {Path: "b4.md"}, {Path: "b5.md"}})
	s.observe("c", []Hit{{Path: "c1.md"}, {Path: "c2.md"}, {Path: "c3.md"}, {Path: "c4.md"}, {Path: "c5.md"}})
	vals, longest, fired := s.stat()
	assert.Len(t, vals, 3, "the empty search contributed no value")
	assert.Equal(t, 3, longest)
	assert.True(t, fired, "an empty search must not break a run it says nothing about")
}

// TestNotFound_ScopeIsOneAttempt: a retry re-runs the loop from an empty transcript, so
// its searches start from an empty seen-set. Carrying paths across would make attempt 2
// look consolidated purely because attempt 1 had already returned everything.
func TestNotFound_ScopeIsOneAttempt(t *testing.T) {
	first := newSearchExhaustion()
	set := []Hit{{Path: "x.md"}, {Path: "y.md"}}
	first.observe("q", set)
	first.observe("q", set)
	vals, _, _ := first.stat()
	require.Len(t, vals, 1)
	assert.InDelta(t, 1.0, vals[0], 0.001)

	second := newSearchExhaustion()
	second.observe("q", set)
	vals, _, _ = second.stat()
	assert.Empty(t, vals, "a fresh attempt starts from an empty seen-set")
}

// TestNotFound_OutcomeNeverAssertsAbsence is the honesty requirement, asserted rather
// than trusted: Shoka can know it searched and did not find; it cannot know a fact is
// absent from a corpus.
func TestNotFound_OutcomeNeverAssertsAbsence(t *testing.T) {
	s := newSearchExhaustion()
	s.observe("kubernetes", []Hit{{Path: "reports/a.md"}})
	s.observe("helm", []Hit{{Path: "reports/b.md"}})
	s.observe("helm chart", []Hit{{Path: "reports/c.md"}})
	out := s.notFoundAnswer()

	assert.Contains(t, out, "did not find material answering this question")
	assert.Contains(t, out, `"kubernetes"`, "the queries are what let an operator tell a bad question from an absent fact")
	assert.Contains(t, out, `"helm chart"`)
	assert.Contains(t, out, "reports/a.md", "and the documents that ranked highest")
	assert.Contains(t, out, "NOT a claim that the corpus does not contain the answer")

	low := strings.ToLower(out)
	for _, forbidden := range []string{
		"is not in the corpus",
		"does not exist",
		"no such",
		"absent from",
		"there is no ",
	} {
		assert.NotContains(t, low, forbidden, "the outcome must not assert absence")
	}

	// The one place the strong claim appears at all is inside its own denial, and this
	// pins that rather than trusting the wording to stay that way: the phrase must
	// occur exactly once, and only as the object of "not a claim that".
	const strong = "the corpus does not contain the answer"
	assert.Equal(t, 1, strings.Count(low, strong))
	i := strings.Index(low, strong)
	require.Positive(t, i)
	assert.Contains(t, low[:i], "not a claim that",
		"if the disclaimer is ever reworded away, this must fail rather than ship an assertion of absence")
}

// TestNotFound_NilTrackerIsInert is the fail-open path. Every call site takes a
// *searchExhaustion that may be nil, and nil must be safe at all of them — that is what
// makes "detector disabled ⇒ the 796f107 retry behaves exactly as before" a structural
// property rather than a branch someone has to remember.
func TestNotFound_NilTrackerIsInert(t *testing.T) {
	var s *searchExhaustion
	assert.NotPanics(t, func() {
		s.observe("q", []Hit{{Path: "a.md"}})
		assert.False(t, s.exhausted())
		vals, longest, fired := s.stat()
		assert.Nil(t, vals)
		assert.Zero(t, longest)
		assert.False(t, fired)
		assert.Empty(t, s.notFoundAnswer())
	})
}
