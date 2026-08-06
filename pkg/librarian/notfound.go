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
// Asking the model to say "not found" asks it to distinguish ABSENT from
// NOT-LOOKED-HARD-ENOUGH, and the observed failure is a model that keeps looking. It is
// not even a question of trusting it: across all 30 round-trips of the recorded failure
// the model emitted no text at all between tool calls. There was no verbal signal to read.
//
// # What is observed instead: LEXICAL COVERAGE
//
// How many of the documents a search returned were in its BM25 result set at all. A
// consolidation statistic came first and was replaced: it reached 1 of 12 unanswerable
// trials as shipped, could not speak before the fourth search, and was structurally blind
// to two whole classes. Coverage is available at the FIRST search and separates the
// planted cases far better — measured across them, the longest run of consecutive
// uncovered searches was 0 for all ten ANSWERABLE trials and up to 3 on the unanswerable
// side.
//
// # Why a RUN of two, and not one
//
// A single uncovered search does not mean the corpus lacks the answer. Three colloquial
// rephrasings of an ANSWERABLE question — "shoved aside", "chucked out", "how many tries"
// — return zero lexical hits while the semantic half returns the answering document
// (2026-08-05-design-first-search-signal §2). Coverage is a statement about the QUERY:
// whether the words searched for appear in this corpus. Requiring a second consecutive
// uncovered search is what lets a badly-phrased question recover by re-querying, which is
// what the loop does anyway.
const (
	// uncoveredRun is how many consecutive uncovered searches constitute exhaustion.
	// Two costs ~1.5s more than one and is what makes a poorly-worded question
	// survivable; the extra trial that one would catch is not worth a false refusal.
	uncoveredRun = 2

	// notFoundMaxPaths bounds how many highest-ranked paths the outcome names. The
	// point is to let an operator recognise a bad question, not to reproduce the
	// search results.
	notFoundMaxPaths = 5
)

// searchExhaustion accumulates one attempt's coverage observations and decides when the
// loop has stopped finding anything.
//
// Scope is per attempt, deliberately: a retry re-runs the whole loop from an empty
// transcript, and its searches are a fresh sequence.
//
// A nil *searchExhaustion is valid and inert — every method is nil-safe and exhausted()
// reports false. That is the fail-open path: with detection absent, the loop and the
// budget retry behave exactly as they did before this existed.
type searchExhaustion struct {
	mu      sync.Mutex
	queries []string         // every query issued, in order
	top     []string         // the highest-ranked path of each search, in order
	obs     []SearchCoverage // per-search coverage, in order
	run     int              // current consecutive-uncovered run
	longest int              // longest consecutive-uncovered run seen
	fired   bool
}

func newSearchExhaustion() *searchExhaustion { return &searchExhaustion{} }

// observe records one search: the query, the highest-ranked path, and the coverage.
//
// Two cases record coverage but must NOT extend a run, and both are load-bearing:
//
//   - a search that returned NOTHING (Total 0). There was nothing to cover, and
//     zero-results is a separate condition; conflating them would double-count it. The
//     consequence is that a corpus sharing no vocabulary with the question — where every
//     search comes back empty — is not reached by this rule at all.
//   - an UNMEASURABLE search (Known false): a corpus with no lexical half, or one whose
//     index is degraded. Absent input must never look like the firing condition, which is
//     the whole reason LexicalCoverage is optional-by-absence rather than a field.
//
// Neither breaks a run either. They say nothing, so they must not be read as either
// evidence; the searches on each side stay adjacent.
func (s *searchExhaustion) observe(query string, returned []Hit, cov SearchCoverage) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	s.queries = append(s.queries, query)
	s.obs = append(s.obs, cov)
	if len(returned) > 0 {
		s.top = append(s.top, returned[0].Path)
	}
	if !cov.Known || cov.Total == 0 {
		return
	}
	if cov.Uncovered() {
		s.run++
		if s.run > s.longest {
			s.longest = s.run
		}
		if s.run >= uncoveredRun {
			s.fired = true
		}
		return
	}
	s.run = 0
}

// exhausted reports whether the loop's searches have stopped finding anything.
func (s *searchExhaustion) exhausted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fired
}

// stat returns the per-search coverage, the longest uncovered run and whether it fired,
// for the log line emitted on EVERY question — including when coverage is full, so the
// distribution can be watched on a new corpus rather than assumed from this one.
func (s *searchExhaustion) stat() (obs []SearchCoverage, longest int, fired bool) {
	if s == nil {
		return nil, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]SearchCoverage(nil), s.obs...), s.longest, s.fired
}

// notFoundAnswer is the outcome text.
//
// It asserts ONLY what was searched and what was not found. Shoka cannot know that a fact
// is absent from a corpus — it can know that it searched and did not find it — and those
// are different statements, of which only the weaker one is true. The closing sentence
// says so explicitly rather than leaving a reader to infer the stronger claim.
//
// The queries are listed because they are what lets an operator tell a bad question from
// an absent fact: seeing the terms one would have used oneself says the corpus has
// nothing; seeing unrelated terms says the loop misread the question — and since the
// stopping condition is precisely that those terms did not appear, naming them is the
// most actionable thing the outcome can carry.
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
	b.WriteString("\nThe last searches returned no document containing any of the terms " +
		"searched for, which is what searching a corpus that does not use those words looks " +
		"like. If the question can be put in this corpus's own vocabulary, asking again that " +
		"way may find it. This states what was searched and what was not found; it is NOT a " +
		"claim that the corpus does not contain the answer.")
	return b.String()
}
