package librarian

import (
	"fmt"
	"strings"
	"sync"
)

// Lexical coverage, observing-only (2026-08-05).
//
// How many of the documents a search returned were in its LEXICAL (BM25) result set at
// all. Measured on the planted cases it separated the two sides at search one — zero on
// ten of ten in-scope unanswerable trials, full on ten of ten answerable ones — six times
// earlier than consolidation can speak, and it reaches the two classes consolidation is
// structurally blind to (no vocabulary overlap; a corpus below the search limit).
//
// # Nothing refuses on it
//
// This records and logs. No behaviour depends on it, by design and not by omission. The
// consolidation detector shipped ACTIVE on 22 planted trials and was inert for two weeks
// before a real question exposed that its threshold had been calibrated against a proxy
// statistic. The order is reversed here deliberately: collect the real-corpus
// distribution first, decide the rule second.
//
// # What it is NOT
//
// It is not evidence that a corpus lacks an answer. `2026-08-05-design-first-search-signal`
// §2 measured three colloquial rephrasings of an ANSWERABLE question — "shoved aside",
// "chucked out", "how many tries" — that return zero lexical hits while the semantic half
// returns the answering document. Coverage is a statement about the QUERY: whether the
// words searched for appear in this corpus. That is why the design refuses only on a RUN
// of uncovered searches, and why this directive wires no refusal at all.

// SearchCoverage is one search's lexical coverage.
//
// Known distinguishes "measured" from "not measurable", and the distinction is the whole
// safety property. A corpus with no lexical half, or one whose lexical half degraded,
// must not report zero coverage — zero is byte-identical to the firing condition, so an
// absent input would look like the strongest possible positive signal. That defect class
// has appeared twice in this work already (`/api/show` reporting an architectural window
// as a served one; a `Hit` field that would be false for every corpus without BM25).
type SearchCoverage struct {
	Covered int  // returned documents that were in the BM25 result set
	Total   int  // returned documents
	Known   bool // false ⇒ no measurement was possible; Covered/Total mean nothing
}

// Uncovered reports whether this search found nothing lexically. It is false when the
// coverage is not Known, so an unmeasurable search never counts as uncovered.
func (c SearchCoverage) Uncovered() bool { return c.Known && c.Total > 0 && c.Covered == 0 }

// LexicalCoverage is an OPTIONAL capability a Corpus may implement to report how much of
// its last search was lexically matched. It follows the pattern the codebase already uses
// for BudgetedCorpus, ContextWindower and HybridSearcher: the consumer type-asserts, and
// a corpus that does not implement it yields NO signal rather than a false one.
//
// Optional-by-absence is the point. A field on Hit would be left false by every corpus
// without a lexical half — fsCorpus, and any embedder-less deployment — so those would
// report every search uncovered, which is exactly the condition a refusal would key on.
// A consumer that cannot ask must get nothing, not a positive.
//
// # The per-search-state wart, stated because it is a real constraint
//
// This holds state on the CORPUS: the coverage of the search it most recently performed.
// That is acceptable only because the librarian drives one corpus per Ask — unlike the
// client, which Librarian shares across concurrent Asks, and which is why 6e9fdfc put
// llm.Overflow on the response rather than on the client. If a corpus ever becomes shared
// between concurrent Asks, two in-flight searches would overwrite each other's coverage
// and each could read the other's. The symptom would not be a crash; it would be a WRONG
// REFUSAL once something acts on this. Anything that makes the corpus shared must move
// this to the return path first.
// # Anything that WRAPS a Corpus must forward this
//
// Optional-by-absence protects against a corpus that cannot measure being read as one
// that measured zero. It does nothing about a WRAPPER that cannot be asked, and that is
// the same absent input arriving from the other direction. This was not hypothetical: the
// bench's own search observer forwarded BudgetedCorpus and not this, and every search in
// the planted matrix recorded "unmeasurable" — indistinguishable from a corpus with no
// lexical half. Nothing in the type system catches it; a wrapper that forwards one
// capability and forgets the other compiles and passes.
type LexicalCoverage interface {
	// CoverageOfLastSearch reports the coverage of the most recent Search call.
	CoverageOfLastSearch() SearchCoverage
}

// coverageLog accumulates one attempt's coverage observations.
//
// Per attempt rather than per Ask, matching how the consolidation tracker is scoped, so
// the two describe the same span and a reader comparing them is comparing like with like.
//
// A nil *coverageLog is valid and inert at every call site, which is what lets the tool
// layer take one unconditionally.
type coverageLog struct {
	mu   sync.Mutex
	obs  []SearchCoverage
	run  int // current consecutive-uncovered run
	best int // longest consecutive-uncovered run seen
}

func newCoverageLog() *coverageLog { return &coverageLog{} }

// observe records one search. An unmeasurable search (Known false) does not extend an
// uncovered run and does not break one: it says nothing, so it must not be read as
// either. The searches on each side of it stay adjacent.
func (l *coverageLog) observe(c SearchCoverage) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.obs = append(l.obs, c)
	if !c.Known {
		return
	}
	if c.Uncovered() {
		l.run++
		if l.run > l.best {
			l.best = l.run
		}
		return
	}
	l.run = 0
}

// stat returns the observations and the longest uncovered run. The run is RECORDED, not
// acted on — recording it is what makes the real-corpus distribution collectable without
// shipping a refusal.
func (l *coverageLog) stat() ([]SearchCoverage, int) {
	if l == nil {
		return nil, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]SearchCoverage(nil), l.obs...), l.best
}

// formatCoverage renders the per-search counts for the log line, in order, as
// covered/total. An unmeasurable search renders as "?" rather than "0/0", so a reader
// collecting the distribution can tell "nothing lexically matched" from "no measurement
// was possible" — the same distinction Known carries in the type.
func formatCoverage(cov []SearchCoverage) string {
	if len(cov) == 0 {
		return "-"
	}
	parts := make([]string, len(cov))
	for i, c := range cov {
		if !c.Known {
			parts[i] = "?"
			continue
		}
		parts[i] = fmt.Sprintf("%d/%d", c.Covered, c.Total)
	}
	return strings.Join(parts, " ")
}

// countUncovered counts searches that returned results of which NONE were lexically
// matched. Unmeasurable searches are not counted, for the same reason they do not extend
// a run: they say nothing.
func countUncovered(cov []SearchCoverage) int {
	n := 0
	for _, c := range cov {
		if c.Uncovered() {
			n++
		}
	}
	return n
}
