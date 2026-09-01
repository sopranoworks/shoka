package librarian

import (
	"fmt"
	"strings"
)

// Lexical coverage.
//
// Which of a QUESTION's terms the corpus holds, and how informative the ones it holds
// are. It is a per-TERM statistic, because a count over the documents a search returned
// is a statement about the returned set rather than about the question, and it carries
// the ranker's own idf for the terms it names — see Uncovered for why.
//
// # It feeds the refusal
//
// searchExhaustion reads it. See notfound.go for what the loop does with it and how many
// searches it takes.
//
// # What it is NOT
//
// It is not evidence that a corpus lacks an answer. Three colloquial rephrasings of an
// ANSWERABLE question — "shoved aside", "chucked out", "how many tries" — return zero
// lexical hits while the semantic half returns the answering document. Coverage is a
// statement about the QUERY: whether the words searched for appear in this corpus, and
// whether they are words that corpus uses everywhere. That is why one uncovered search
// never refuses.
//
// # It does not vary with the ORDER, and that is load-bearing
//
// Nothing here reads a rank, a score, a limit or a returned document: it is a function of
// the query's terms and the corpus's df table. A reranker cannot move it, a wider fetch
// cannot move it, and a different limit cannot move it — which is what
// coverage_window_test.go pins and what makes this a signal a correctly-working ranking
// stage cannot defeat.

// SearchCoverage is one search's lexical coverage.
//
// Known distinguishes "measured" from "not measurable", and the distinction is the whole
// safety property. A corpus with no lexical half, or one whose lexical half degraded,
// must not report zero coverage — zero is byte-identical to the firing condition, so an
// absent input would look like the strongest possible positive signal.
type SearchCoverage struct {
	Covered int  // query TERMS that occur somewhere in the corpus
	Total   int  // query terms
	Known   bool // false ⇒ no measurement was possible; Covered/Total mean nothing

	// Present and Absent name the terms, so a refusal can be reconstructed from the
	// trace rather than re-derived. Bounded on the way in — a pathological query must
	// not put an unbounded list in a log line.
	Present []string
	Absent  []string

	// IDFPresent is the most informative term the corpus HOLDS. IDFHalf is what a term
	// occurring in HALF the corpus's documents would carry, and it is the BAR Uncovered
	// compares IDFPresent against. IDFAbsent is what a term the corpus does not hold at
	// all carries; it is carried because it is the natural top of a reader's scale,
	// and it is not the bar — see Uncovered for why.
	//
	// All three are on the corpus's own instrument, the same inverse document frequency
	// its ranker scores with. No second notion of importance is introduced and no number
	// is computed here: they arrive already measured.
	//
	// Zero IDFHalf means the bar was never computed — not that it is flat — and Uncovered
	// refuses to compare against it. On the real path it cannot be zero: it is log 2 for
	// every corpus size, including an empty one.
	IDFPresent float64
	IDFAbsent  float64
	IDFHalf    float64

	// IDFTop is what a term in exactly ONE document would carry — the ceiling for
	// anything this corpus holds — and Uncovered reads it to decide whether the bar is a
	// question this corpus can answer. On one or two documents no term can sit in a
	// minority, so nothing could clear IDFHalf and a "no" there is not an observation.
	IDFTop float64
}

// Uncovered reports that the corpus holds nothing this query is ABOUT: among the terms it
// does hold, none that MOST of the corpus does not use.
//
// # It used to read "NONE of the query's terms occur anywhere in the corpus"
//
// `Covered == 0` separates the two sides only for short queries: there every ANSWERABLE
// search has a term present and every unanswerable one has none, so it separates them by
// construction rather than by a margin.
//
// What it cannot survive is a query carrying FUNCTION WORDS, and what the query is
// belongs to the model, not to this rule. Asked verbatim, an UNANSWERABLE question
// usually has present terms — "the", "to", "and", "it", plus any content word every
// document of the corpus happens to carry — so `Covered == 0` is false for it and the
// loop answers confidently. A model that searches
// with the question as written defeats the rule without doing anything wrong. A detector
// a correctly-working caller defeats is built on the wrong signal.
//
// # IDFAbsent as the bar would be a SQUARE-ROOT LAW
//
// The comparison `2*IDFPresent <= IDFAbsent` reads as "the upper half of a scale
// whose top is what an absent term would score". The description is accurate and the
// arithmetic it hides is not what anyone would choose. idf(d) is log((N+1)/(d+0.5)), so
//
//	2*idf(d) > idf(0)   ==   (d+0.5)^2 < (N+1)/2
//
// — the corpus had to hold one of the query's terms in fewer than sqrt((N+1)/2)
// DOCUMENTS. **Halving a logarithm takes a square root of a count.** A real answering word
// sits at a fixed FRACTION of a corpus, whose idf tends to log(1/f), a constant, while
// idf(0) = log(2N+2) grows without bound — so the bar outran it as a project grew.
//
// So under that bar a project of about a hundred documents reports that it holds
// nothing a question is about, for a question it answers: a word that sits in about
// a tenth of the documents already falls short of it. Below FOUR documents the
// ceiling is under the floor and no query can be covered at all.
//
// # The bar is now what a term in HALF the documents would carry
//
// IDFHalf, computed by the producer from this corpus's own N on this corpus's own
// instrument. In document terms the rule reads:
//
//	the corpus holds one of the query's terms that MOST of its documents do not use
//
// — a majority, not a threshold. It is scale-free, which is the property the old bar
// lacked: the same question means the same thing at 4 documents and at 400.
//
// **Why this is not an idf cut**, which it resembles.
// An idf cut is a value CHOSEN to separate two observed populations, and its defect is
// being fitted to one corpus's df distribution. This bar is chosen by nothing: it is the
// corpus's own median document frequency, and it is computed where the df table lives. No
// number is written here or there — the value happens to be log 2 at every corpus size,
// which is a property of the formula and the reason the bar is scale-free, and it is
// stated as a fact rather than as a literal.
//
// The alternative rules do worse: "any absent" fires on almost every real query because
// one unusual word is normal, and "a majority absent" separates no better and needs a
// threshold.
//
// # This bar never refuses where log(2N+2)/2 would not
//
// A bar of log(2N+2)/2 is >= log 2 for every N >= 1 and equal at N = 1. So every search
// that bar would call covered, this one calls covered. It is a property of the formula
// and it is pinned (TestCoverage_TheNewBarNeverAddsARefusal).
//
// # And where the bar is not a question the corpus can answer, it is not asked
//
// A corpus of one or two documents has no minority for a term to sit in: nothing it holds
// could clear IDFHalf. A comparison whose "yes" is unreachable does not return "no", it
// returns nothing — the same hazard Known is carried for, and IDFHalf's own zero, arriving
// a third time. So the half applies only where IDFTop, the ceiling for any term this
// corpus HOLDS, itself clears the bar. Below that only "no term present at all" decides,
// which is what makes a two-document project answer questions about its own contents.
//
// # What it cannot do, said rather than hidden
//
// On three documents df is in {1,2,3} and a function word in one of them is
// indistinguishable from a content word in one of them; no rule reading only document
// frequency separates them. What makes that acceptable: a corpus no larger than the
// serving window is handed to the answerer WHOLE, so there is nothing left to search for
// and the refusal is the model's to make in its own words. The detector's premise — that
// more searching might find something — is false there.
//
// # It is a DISJUNCTION, and the first half is the old rule verbatim
//
// "No term present at all" is uncovered whatever the scale says. That half needs no idf,
// so it decides with no number invented for it.
//
// The second half needs the bar to have been MEASURED, which is why it asks IDFHalf to be
// positive. On the real path it always is: it is log 2 for any corpus including an empty
// one. Zero therefore means "nobody filled this in" — a hand-built value, an older
// producer, a wrapper that copied the counts and not the bar — and a comparison against a
// bar that was never computed must not be readable as the firing condition. That is the
// same hazard Known exists for, arriving through a field instead of through a capability.
//
// It is false when the coverage is not Known, so an unmeasurable search never counts as
// uncovered.
func (c SearchCoverage) Uncovered() bool {
	if !c.Known || c.Total == 0 {
		return false
	}
	if c.Covered == 0 {
		return true
	}
	if c.IDFHalf <= 0 || c.IDFTop <= c.IDFHalf {
		return false
	}
	return c.IDFPresent <= c.IDFHalf
}

// CoveredFraction is the share of the query's terms the corpus contains. It is what the
// trace reports so the distribution can be watched on a real corpus. It is NOT what the
// refusal reads: a share counts function words and content words alike, which is the
// property Uncovered had to stop depending on.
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
// If a corpus ever becomes shared
// between concurrent Asks, two in-flight searches would overwrite each other's coverage
// and each could read the other's. The symptom would not be a crash; it would be a WRONG
// REFUSAL once something acts on this. Anything that makes the corpus shared must move
// this to the return path first.
// # Anything that WRAPS a Corpus must forward this
//
// Optional-by-absence protects against a corpus that cannot measure being read as one
// that measured zero. It does nothing about a WRAPPER that cannot be asked, and that is
// the same absent input arriving from the other direction: a search observer that forwards
// BudgetedCorpus and not this records every search as "unmeasurable" — indistinguishable
// from a corpus with no lexical half. Nothing in the type system catches it; a wrapper
// that forwards one capability and forgets the other compiles and passes.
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
