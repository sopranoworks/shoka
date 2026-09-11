package librarian

import (
	"fmt"
	"strings"
)

// Searched-and-did-not-find (2026-08-05; the predicate deleted 2026-09-09).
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
// That is still true, and it is now the ONLY reason the model is not asked. It used to be
// joined by a second one — that a predicate over lexical coverage could tell the two apart
// — and it could not.
//
// # What was observed instead, and why it is gone
//
// LEXICAL COVERAGE: which of a QUESTION's terms the corpus holds, and whether any it holds
// is a word that corpus uses to distinguish one document from another. The loop declined
// when MORE THAN ONE of an attempt's measured searches said the corpus held nothing the
// query was about.
//
// Measured on the product, 2026-09-09, over 425 documents every one of which is about
// Shoka: `What is Shoka?` was declined. The model issued the query `Shoka` twice, each
// search returned twenty documents, and the reader was told that two queries were searched
// and no material answering the question was found. A second question declined on
// `Covered == 0` because the model twice searched a bare word this corpus does not hold —
// with twenty rows in hand from three other searches that were covered.
//
// Both of those are the same defect. **The predicate reads the query the model issued, not
// the question the reader asked**, and a model decomposes a question into single words. A
// word the corpus does not hold is then a fact about the QUERY. Six directives of
// surface-list work could not narrow this, because the surface list is also a fact about
// the query.
//
// # What stops the loop now
//
// `servedMemo.converged` — a search that offered no document the loop had not already been
// given, with an empty search counted and a run of two (served.go). That is not a verdict
// about the corpus: it is the loop having read what there is. Where it converges on
// NOTHING ADMITTED, there is nothing to synthesise from, the backend is not asked, and
// Shoka writes the statement below. Nothing decides not-found from a statistic about
// terms.

const (
	// notFoundMaxPaths bounds how many paths the outcome names. The point is to let an
	// operator recognise a bad question, not to reproduce the search results.
	notFoundMaxPaths = 5

	// searchToolName is the tool whose calls are the queries this outcome lists. The
	// queries are not recorded twice: `calls` already holds every dispatch, with the
	// query in Path (loop.go appends it from searchDispatch's toolResult), so the
	// attempt's queries ARE its search tool calls.
	searchToolName = "search"
)

// notFoundAnswer is the outcome text, written by Shoka on the one path that produces it:
// retrieval converged with nothing admitted, so the backend was never asked.
//
// It asserts ONLY what was searched and what was not found. Shoka cannot know that a fact
// is absent from a corpus — it can know that it searched and did not find it — and those
// are different statements, of which only the weaker one is true. The closing sentence
// says so explicitly rather than leaving a reader to infer the stronger claim, and it is
// the one sentence carried unchanged out of the version that described the deleted rule.
//
// The queries are listed because they are what lets an operator tell a bad question from
// an absent fact: seeing the terms one would have used oneself says the corpus has
// nothing; seeing unrelated terms says the loop misread the question.
//
// It takes the attempt's tool calls and its provenance, and holds no record of its own —
// the queries are the search calls and the documents seen are what retrieval surfaced.
func notFoundAnswer(calls []ToolCall, prov *Provenance) string {
	var queries []string
	for _, c := range calls {
		if c.Tool == searchToolName && c.Path != "" {
			queries = append(queries, c.Path)
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Searched %d queries and did not find material answering this question.\n\n",
		len(queries))
	if len(queries) > 0 {
		b.WriteString("Queries issued: ")
		for i, q := range queries {
			if i > 0 {
				b.WriteString(", ")
			}
			fmt.Fprintf(&b, "%q", q)
		}
		b.WriteString("\n")
	}
	if seen := prov.SurfacedPaths(); len(seen) > 0 {
		if len(seen) > notFoundMaxPaths {
			seen = seen[:notFoundMaxPaths]
		}
		fmt.Fprintf(&b, "Documents seen: %s\n", strings.Join(seen, ", "))
	}
	b.WriteString("\nNo document contains all of the words of any of those queries, and none " +
		"resembled one closely enough to return. This states what was searched and what was " +
		"not found; it is NOT a claim that the corpus does not contain the answer.")
	return b.String()
}
