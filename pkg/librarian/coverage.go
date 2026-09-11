package librarian

import (
	"fmt"
	"strings"
)

// Lexical coverage (2026-08-05; the statistic re-derived 2026-08-08, the rule over it
// 2026-08-28, and the rule DELETED 2026-09-09).
//
// Which of a QUESTION's terms the corpus holds, and how informative the ones it holds
// are. It began as how many of the documents a search returned were in its BM25 result
// set, became a per-TERM statistic when that proved to be a statement about the returned
// set rather than about the question, and carried the ranker's own idf for the terms it
// names once a rule was written over it.
//
// # NOTHING DECIDES ON IT
//
// It fed a refusal from 2026-08-08 to 2026-09-09. `Uncovered` reported that the corpus held
// nothing a query was about — no term present at all, or none the majority of the corpus
// does not use — and the loop declined when more than one of an attempt's measured searches
// said so.
//
// Measured on the product, 2026-09-09: asked `What is Shoka?` over 425 documents every one
// of which holds `shoka`, the loop searched `Shoka`, twice, got twenty documents each time,
// and the reader was told that nothing answering the question was found. The rule reads the
// QUERY THE MODEL ISSUED, and a model decomposes a question into single words, so a
// one-word query whose word the corpus does not hold made `Covered == 0` a fact about the
// query. Both halves are deleted, and the removal is not replaced by a smaller version of
// itself: nothing decides not-found from a statistic about terms — not df, not idf, not a
// count of covered terms, not a bar. What stops the loop is served.go's `converged`, and an
// empty retrieval states itself.
//
// # What is left is OBSERVATION
//
// `Covered`/`Total` are the log line's (`formatCoverage`) and `CoveredFraction` is the
// trace's, and no branch anywhere reads either. `Known` is still load-bearing for the
// reason it always was — a search that could not be measured must not look like a search
// that found nothing — and it now guards an observation rather than a verdict.
//
// # It does not vary with the ORDER, and that stays true
//
// Nothing here reads a rank, a score, a limit or a returned document: it is a function of
// the query's terms and the corpus's df table. A reranker cannot move it, a wider fetch
// cannot move it, and a different limit cannot move it — which is what
// coverage_window_test.go pins. It was the property that made this a signal a
// correctly-working ranking stage could not defeat; it is now the property that makes the
// observation comparable between two runs.

// SearchCoverage is one search's lexical coverage.
//
// Known distinguishes "measured" from "not measurable", and the distinction is the whole
// safety property. A corpus with no lexical half, or one whose lexical half degraded,
// must not report zero coverage — zero is byte-identical to what a rule over this would
// fire on, so an absent input would look like the strongest possible positive signal. That
// defect class has appeared twice in this work already (`/api/show` reporting an
// architectural window as a served one; a `Hit` field that would be false for every corpus
// without BM25). No rule reads this any more, and Known is kept at full strength anyway:
// the hazard is about what a reader of the observation may conclude, and a reader is what
// this now has.
type SearchCoverage struct {
	Covered int  // query TERMS that occur somewhere in the corpus
	Total   int  // query terms
	Known   bool // false ⇒ no measurement was possible; Covered/Total mean nothing

	// Present and Absent name the terms, so a log line can be read against the question
	// rather than re-derived. Bounded on the way in — a pathological query must not put
	// an unbounded list in a log line.
	Present []string
	Absent  []string

	// IDFPresent is the most informative term the corpus HOLDS. IDFHalf is what a term
	// occurring in HALF the corpus's documents would carry. IDFAbsent is what a term the
	// corpus does not hold at all carries, and IDFTop what a term in exactly ONE document
	// would carry.
	//
	// **All four are read by nothing since 2026-09-09.** IDFHalf was the BAR the deleted
	// `Uncovered` compared IDFPresent against, IDFTop decided whether that bar was a
	// question the corpus could answer, and IDFAbsent had already stopped deciding on
	// 2026-09-02 (open.md item S). They are produced and carried as observation; no branch
	// in either module reads them, and none may be written.
	//
	// All four are on the corpus's own instrument, the same inverse document frequency
	// its ranker scores with. No second notion of importance is introduced and no number
	// is computed here: they arrive already measured.
	IDFPresent float64
	IDFAbsent  float64
	IDFHalf    float64
	IDFTop     float64
}

// CoveredFraction is the share of the query's terms the corpus contains. It is what the
// trace reports so the distribution can be watched on a real corpus. It decides nothing,
// and neither does anything else here.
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
// report every search uncovered, which is exactly the condition a rule over this would key
// on. A consumer that cannot ask must get nothing, not a positive.
//
// # The per-search-state wart, stated because it is a real constraint
//
// This holds state on the CORPUS: the coverage of the search it most recently performed.
// That is acceptable only because the librarian drives one corpus per Ask — unlike the
// client, which Librarian shares across concurrent Asks, and which is why 6e9fdfc put
// llm.Overflow on the response rather than on the client. If a corpus ever becomes shared
// between concurrent Asks, two in-flight searches would overwrite each other's coverage
// and each could read the other's. The symptom would not be a crash; it would be a trace
// and a log line attributing one question's terms to another's search. Anything that makes
// the corpus shared must move this to the return path first.
//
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
// reranker was configured, so a verdict over it depended on the deployment. Both halves of
// that are gone: per-term coverage has no window, and the tool asks retrieval for the
// caller's limit and nothing else. Per-term coverage is a statement about the query and the
// corpus, so it has no window at all: the same terms are present or absent whatever the
// limit and whatever the ordering. The interface is kept so a corpus that still implements
// it is honoured, and n is now ignored by the production corpus, which is the correct
// answer rather than a stub.
type LexicalCoverageWindow interface {
	CoverageOfLastSearchTop(n int) SearchCoverage
}

// coverageOfLastSearch reads a corpus's coverage over the fixed window n, preferring the
// windowed capability and falling back to the whole result when the corpus cannot narrow
// it. A corpus with neither capability yields the zero value — Known false — which is
// recorded as "no measurement was possible" and read as nothing.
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
