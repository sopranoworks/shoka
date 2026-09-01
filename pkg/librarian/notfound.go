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
// Which of a QUESTION's terms the corpus holds, and whether any it holds is a word that
// corpus uses to distinguish one document from another. It is available at the FIRST
// search, it is a property of the question and the corpus rather than of the returned set,
// and no ordering, limit or reranker can move it. See coverage.go for what it measures and
// SearchCoverage.Uncovered for the rule over one search.
//
// # The decision, in one sentence
//
// The loop declines when MORE THAN ONE of the attempt's measured searches found, among the
// terms its corpus holds, none that MOST of that corpus's documents do not use.
//
// The second clause was "none carrying more than half the information a term the corpus
// does not hold at all would carry" until 2026-09-02. That reading was a square-root law:
// it required a term in fewer than sqrt((N+1)/2) documents, so a real 113-document project
// declined a question it answers and a project of three or fewer declined everything. The
// bar is now this corpus's own median document frequency. See SearchCoverage.Uncovered for
// the measurement, and open.md item S for how it was found.
//
// It reads coverage and nothing else. The three other facts the answer carries were
// considered and are deliberately NOT read:
//
//   - TRUNCATED says the seats overflowed — that there was MORE, which is not whether
//     there was ANY. A question whose words the corpus does not use overflows nothing, and
//     a question whose words it does use is not refused whether or not it overflowed.
//   - SPREAD is the standard deviation of the answer's own rows' resemblance values. It is
//     a property of the returned set, so it is exactly the kind of signal a reordering can
//     move; and it is nil for a one-row answer, for a degraded answer and for rows with no
//     stored vectors — absent precisely where a refusal is hardest.
//   - THE SCORES are BM25's, which is corpus-relative: a bar on them is a constant fitted
//     to one corpus's term distribution, which is what the 2026-08-08 measurement rejected
//     an idf cut for. Coverage compares a question's terms against each other instead.
//
// A condition that reads more than it uses is a condition nobody can reason about, so
// those three are not read.
//
// # There is no RUN any more, and that is the point
//
// It used to fire on two CONSECUTIVE uncovered searches, counted in a pair of fields on
// this struct. Adjacency is a property of the SEQUENCE the model happened to produce, and
// nothing about the corpus changes between two searches — so a covered search sitting
// between two uncovered ones reset a counter for a reason that has nothing to do with
// whether the corpus holds the material. What is counted now is how many of the attempt's
// measured searches were uncovered, in any order, which is a statement about the set of
// questions asked.
//
// Replayed over the recorded planted matrix (notfound_test.go) the two agree exactly —
// twelve of twelve unanswerable trials fire and none of the ten answerable ones do — so
// nothing was traded for the simplification; what changed is that `nf-adjacent-cluster`,
// whose first search finds words and whose next two do not, is now decided by the two
// searches that found nothing rather than by their being neighbours.
//
// # Why MORE THAN ONE, and not one
//
// A single uncovered search does not mean the corpus lacks the answer. Three colloquial
// rephrasings of an ANSWERABLE question — "shoved aside", "chucked out", "how many tries"
// — return zero lexical hits while the semantic half returns the answering document
// (2026-08-05-design-first-search-signal §2). Coverage is a statement about the QUERY, so
// one query is one observation and not evidence about a corpus; requiring a second is what
// lets a badly-worded question recover by re-querying, which is what the loop does anyway.
// On the planted matrix one and two detect equally often, so the second is bought with no
// loss.
//
// It is written as a comparison rather than as a named constant because it is not a
// threshold to tune: it says that one observation is not evidence.
const (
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
//
// It holds the observations and no verdict: `fired`, `run` and `longest` were three
// derived fields kept in step by hand, and the decision is a fold over `obs` that costs
// nothing to recompute.
type searchExhaustion struct {
	mu      sync.Mutex
	queries []string         // every query issued, in order
	top     []string         // the highest-ranked path of each search, in order
	obs     []SearchCoverage // per-search coverage, in order
}

func newSearchExhaustion() *searchExhaustion { return &searchExhaustion{} }

// observe records one search: the query, the highest-ranked path, and the coverage.
//
// It records and decides nothing. Two kinds of observation say NOTHING and are counted as
// neither evidence by exhausted(), and both are load-bearing:
//
//   - a query with NO TERMS (Total 0). There was nothing to be covered or uncovered.
//   - an UNMEASURABLE search (Known false): a corpus with no lexical half, or one whose
//     index is degraded, or a wrapper that does not forward the capability. Absent input
//     must never look like the firing condition, which is the whole reason
//     LexicalCoverage is optional-by-absence rather than a field.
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
}

// verdict is the decision, over the observations and nothing else: how many searches said
// something, how many of those said the corpus holds nothing this question is about, and
// whether that is enough to decline.
func (s *searchExhaustion) verdict() (measured, uncovered int, fired bool) {
	for _, c := range s.obs {
		if !c.Known || c.Total == 0 {
			continue
		}
		measured++
		if c.Uncovered() {
			uncovered++
		}
	}
	return measured, uncovered, uncovered > 1
}

// exhausted reports whether the loop's searches have stopped finding anything.
func (s *searchExhaustion) exhausted() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _, fired := s.verdict()
	return fired
}

// stat returns the per-search coverage, how many of the measured searches were uncovered
// and whether that fired, for the log line emitted on EVERY question — including when
// coverage is full, so the distribution can be watched on a new corpus rather than assumed
// from this one.
func (s *searchExhaustion) stat() (obs []SearchCoverage, uncovered int, fired bool) {
	if s == nil {
		return nil, 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, uncovered, fired = s.verdict()
	return append([]SearchCoverage(nil), s.obs...), uncovered, fired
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
	b.WriteString("\nThose searches found no document containing any of the terms searched " +
		"for that this corpus uses to tell one document from another, which is what searching " +
		"a corpus that does not use those words looks like. If the question can be put in " +
		"this corpus's own vocabulary, asking again that way may find it. This states what " +
		"was searched and what was not found; it is NOT a claim that the corpus does not " +
		"contain the answer.")
	return b.String()
}
