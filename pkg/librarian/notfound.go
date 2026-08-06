package librarian

import (
	"fmt"
	"strings"
	"sync"
)

// Searched-and-did-not-find (2026-08-05).
//
// The loop could not conclude that it had looked enough, so a question the corpus does
// not answer cost 8 steps, 32 tool calls and a forced final — three times over, because
// 796f107's budget correction read the resulting empty answer as "too much context" and
// retried at 65,536 and then 32,768. 11m26s and ~30 round-trips to return an error.
// Shrinking a window cannot make an absent fact present.
//
// # Why the model is not asked
//
// Asking the model "say not-found if you cannot find it" asks it to distinguish ABSENT
// from NOT-LOOKED-HARD-ENOUGH, which it has no basis to do — and the observed failure is
// precisely a model that keeps looking. It is not even a question of trusting it: across
// all 30 round-trips of the recorded failure the model emitted ZERO text between tool
// calls. There was no verbal signal to read.
//
// # What is observed instead
//
// CONSOLIDATION: per search after the first, the fraction of the returned set the loop
// had already seen in this attempt. A question whose answer exists pulls successive
// searches onto one cluster of documents and consolidation climbs; a question with
// nothing to find leaves the ranker returning the top-k of unrelated material, fresh
// every time, and consolidation stays flat near zero.
//
//	tuned question (8 steps, answers correctly)   0.50 0.50 0.55 0.90 0.30 1.00
//	q6 (answers correctly)                        0.58 0.12 0.33 1.00
//	the unanswerable question                     0.15 0.10 0.11 0.09 …
//
// # Why a RUN and not a value
//
// Single values OVERLAP: the lowest in a run that answered is 0.12, the highest in the
// unanswerable question's run of four is 0.15. A threshold on magnitude alone does not
// separate the classes and would not survive a new corpus. What separates them is that
// an answering question produces at most TWO consecutive unproductive searches while the
// unanswerable one produces four. Measured across 20 tuned-question attempts, 28
// answering runs on two corpora, and 12 unanswerable attempts: longest run below 0.20
// was ≤2 everywhere something was found, and 4 on every attempt where nothing was.
//
// See reports/2026-08-05-design-not-found-outcome-complete.md §2.2 for the full
// both-directions table, which notFoundFixtureTable in the tests reproduces.
const (
	// consolidationNum/consolidationDen express the threshold as a RATIONAL so the
	// boundary is exact. 1 - fresh/returned < 20/100 is evaluated as
	// fresh*100 > 80*returned in integers: the float form of, say, 1 - 8/10 is
	// 0.19999999999999996, which would put a value that is exactly 0.20 on the
	// firing side by accident. The boundary is resolved as STRICTLY BELOW — a
	// consolidation of exactly 0.20 does NOT count as low — because a detector whose
	// false positive is a wrongly-refused answer should require the evidence to be
	// strictly worse than the threshold, not merely equal to it.
	consolidationNum = 20
	consolidationDen = 100

	// exhaustionRun is how many consecutive low searches constitute exhaustion.
	exhaustionRun = 3

	// notFoundMaxPaths bounds how many highest-ranked paths the outcome names. The
	// point is to let an operator recognise a bad question, not to reproduce the
	// search results.
	notFoundMaxPaths = 5
)

// searchExhaustion accumulates the consolidation statistic for ONE attempt.
//
// Scope is per attempt, deliberately: a retry re-runs the whole loop from an empty
// transcript, so its searches start from an empty seen-set too, and carrying the
// previous attempt's paths over would make the second attempt look consolidated purely
// because the first had already returned everything.
//
// A nil *searchExhaustion is valid and inert — every method is nil-safe and fired()
// reports false. That is the fail-open path: with the detector absent, the budget retry
// behaves exactly as 796f107 left it.
type searchExhaustion struct {
	mu      sync.Mutex
	seen    map[string]bool
	queries []string  // every query issued, in order
	top     []string  // the highest-ranked path of each search, in order
	vals    []float64 // consolidation per scored search, for logging
	scored  int       // searches that produced an observation
	run     int       // current consecutive-low run
	longest int       // longest consecutive-low run seen
	fired   bool
}

func newSearchExhaustion() *searchExhaustion {
	return &searchExhaustion{seen: make(map[string]bool)}
}

// observe records one search's returned set — the ranked list as trimmed for the model,
// which is exactly what the model gets to consolidate on.
//
// Two cases record no observation and neither breaks a run:
//
//   - the FIRST search of the attempt, which has no prior set to overlap with;
//   - a search that returned NOTHING, where the ratio is undefined. It is left out
//     rather than scored as zero, because scoring it would be inventing a value; the
//     searches on either side of it stay adjacent, so a run is not broken by one.
func (s *searchExhaustion) observe(query string, returned []Hit) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.queries = append(s.queries, query)
	if len(returned) == 0 {
		return
	}
	s.top = append(s.top, returned[0].Path)

	fresh := 0
	for _, h := range returned {
		if !s.seen[h.Path] {
			fresh++
		}
	}
	first := s.scored == 0 && len(s.seen) == 0
	for _, h := range returned {
		s.seen[h.Path] = true
	}
	if first {
		return
	}
	s.record(len(returned), fresh)
}

// record is the arithmetic, separated from the path bookkeeping so the recorded runs can
// be replayed through it directly as (returned, fresh) pairs.
func (s *searchExhaustion) record(returned, fresh int) {
	if returned <= 0 {
		return
	}
	s.scored++
	s.vals = append(s.vals, 1-float64(fresh)/float64(returned))
	if fresh*consolidationDen > (consolidationDen-consolidationNum)*returned {
		s.run++
		if s.run > s.longest {
			s.longest = s.run
		}
		if s.run >= exhaustionRun {
			s.fired = true
		}
		return
	}
	s.run = 0
}

// exhausted reports whether the loop has stopped converging on anything.
func (s *searchExhaustion) exhausted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fired
}

// stat returns the values, the longest low run and whether it fired, for the log line
// that is emitted on EVERY question — including when it does not fire, so the margin
// between the classes can be watched on a new corpus instead of assumed from this one.
func (s *searchExhaustion) stat() (vals []float64, longest int, fired bool) {
	if s == nil {
		return nil, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]float64(nil), s.vals...), s.longest, s.fired
}

// formatConsolidation renders the per-search values for the log line. Two decimals is
// the resolution the threshold is stated at; more would suggest a precision the
// statistic does not have.
func formatConsolidation(vals []float64) string {
	if len(vals) == 0 {
		return "-"
	}
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = fmt.Sprintf("%.2f", v)
	}
	return strings.Join(parts, " ")
}

// notFoundAnswer is the outcome text.
//
// It asserts ONLY what was searched and what was not found. Shoka cannot know that a
// fact is absent from a corpus — it can know that it searched and did not find it — and
// those are different statements, of which only the weaker one is true. The closing
// sentence says so explicitly rather than leaving a reader to infer the stronger claim.
//
// The queries are listed because they are what lets an operator tell a bad question from
// an absent fact: seeing the terms one would have used oneself says the corpus has
// nothing; seeing unrelated terms says the loop misread the question.
func (s *searchExhaustion) notFoundAnswer() string {
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	var b strings.Builder
	fmt.Fprintf(&b, "Searched %d queries and did not find material answering this question.\n\n",
		len(s.queries))
	if len(s.queries) > 0 {
		b.WriteString("Queries issued: ")
		for i, q := range s.queries {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%q", q)
		}
		b.WriteString("\n")
	}
	if len(s.top) > 0 {
		seen := make(map[string]bool, len(s.top))
		var paths []string
		for _, p := range s.top {
			if !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
			if len(paths) == notFoundMaxPaths {
				break
			}
		}
		fmt.Fprintf(&b, "Highest-ranked documents seen: %s\n", strings.Join(paths, ", "))
	}
	b.WriteString("\nEach of those searches returned material the previous ones had not, " +
		"which is what searching a corpus that does not hold the answer looks like. " +
		"This states what was searched and what was not found; it is NOT a claim that " +
		"the corpus does not contain the answer.")
	return b.String()
}
