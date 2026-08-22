package librarian

import (
	"fmt"
	"strings"
)

// Lexical coverage, observing-only (2026-08-05).
//
// How many of the documents a search returned were in its LEXICAL (BM25) result set at
// all. Measured on the planted cases it separated the two sides at search one — zero on
// ten of ten in-scope unanswerable trials, full on ten of ten answerable ones — six times
// earlier than consolidation can speak, and it reaches the two classes consolidation is
// structurally blind to (no vocabulary overlap; a corpus below the search limit).
//
// # It now feeds the refusal
//
// It shipped observing-only first, deliberately: the consolidation statistic it replaced
// went live on 22 planted trials and was inert until a real question exposed that its
// threshold had been calibrated against a proxy. Coverage was measured across the planted
// matrix before anything was wired to it — longest uncovered run 0 for all ten ANSWERABLE
// trials, up to 3 on the unanswerable side — and only then did searchExhaustion start
// reading it. See notfound.go for the run length and why it is two rather than one.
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
	Covered int  // query TERMS that occur somewhere in the corpus
	Total   int  // query terms
	Known   bool // false ⇒ no measurement was possible; Covered/Total mean nothing

	// Present and Absent name the terms, so a refusal can be reconstructed from the
	// trace rather than re-derived. Bounded on the way in — a pathological query must
	// not put an unbounded list in a log line.
	Present []string
	Absent  []string
}

// Uncovered reports that NONE of the query's terms occur anywhere in the corpus.
//
// # Why "none", and not "a majority" or "any"
//
// Derived from the planted matrix rather than chosen (2026-08-08). On the ANSWERABLE side
// every search has at least one term present, so "none present" never fires there — which
// is the zero-false-refusal property, and it holds by construction rather than by a
// margin that a new corpus could eat. "Any absent" fires on almost every real query,
// answerable or not, because one unusual word is normal. "A majority absent" separates no
// better than "none" on this data and introduces a threshold with no measured support.
//
// It is false when the coverage is not Known, so an unmeasurable search never counts as
// uncovered.
func (c SearchCoverage) Uncovered() bool { return c.Known && c.Total > 0 && c.Covered == 0 }

// CoveredFraction is the share of the query's terms the corpus contains. It is what the
// trace reports so the distribution can be watched on a real corpus, and it is what a
// future rule would be derived from if "none" ever proves too strict.
func (c SearchCoverage) CoveredFraction() float64 {
	if !c.Known || c.Total == 0 {
		return 0
	}
	return float64(c.Covered) / float64(c.Total)
}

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

// LexicalCoverageWindow reported coverage over the first n results of the last search.
//
// It existed because the old statistic counted RETURNED DOCUMENTS, so its answer changed
// with how many the caller asked for — and the search tool widened its fetch when a
// reranker was configured, so the detector's verdict depended on the deployment. Both
// halves of that are gone: per-term coverage has no window, and the tool asks retrieval
// for the caller's limit and nothing else. Per-term coverage is a
// statement about the query and the corpus, so it has no window at all: the same terms are
// present or absent whatever the limit and whatever the ordering. The interface is kept so
// a corpus that still implements it is honoured, and n is now ignored by the production
// corpus, which is the correct answer rather than a stub.
type LexicalCoverageWindow interface {
	CoverageOfLastSearchTop(n int) SearchCoverage
}

// coverageOfLastSearch reads a corpus's coverage over the fixed window n, preferring the
// windowed capability and falling back to the whole result when the corpus cannot narrow
// it. A corpus with neither capability yields the zero value — Known false — which never
// extends an uncovered run.
func coverageOfLastSearch(c Corpus, n int) SearchCoverage {
	if w, ok := c.(LexicalCoverageWindow); ok {
		return w.CoverageOfLastSearchTop(n)
	}
	if lc, ok := c.(LexicalCoverage); ok {
		return lc.CoverageOfLastSearch()
	}
	return SearchCoverage{}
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
