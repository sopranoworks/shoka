package librarian

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The searched-and-did-not-find outcome (2026-08-05; the rule over lexical coverage
// DELETED 2026-09-09).
//
// # What this file used to hold, and where each pin went
//
// Seven of its eight tests pinned `SearchCoverage.Uncovered` and `searchExhaustion`, and
// both are deleted. None is dropped in silence — each is named here with what it asserted
// and why that assertion is no longer a thing to hold:
//
//   - **TestNotFound_BothDirections_AgainstMeasuredCoverage** replayed 22 recorded planted
//     trials through the production rule and asserted that all 12 unanswerable ones fired
//     and none of the 10 answerable ones did. RETIRED: there is no rule to replay them
//     through. The trials themselves are not retired — they are the planted matrix, and
//     `2026-09-08-no-candidates-is-no-candidates.md` §5 records that they must be replayed
//     against the new stopping rule.
//   - **TestNotFound_FiresOnTwoUncoveredInAnyOrder** asserted that two uncovered searches
//     decide it wherever they sit and that one does not. RETIRED with the cross-search rule.
//     Its successor is a rule about the LOOP's reading rather than about a corpus:
//     `TestServed_EmptySearchesNeedARunOfTwo` in served_test.go.
//   - **TestNotFound_ATermlessQueryIsNeitherEvidence** asserted that a query that tokenized
//     to nothing (Total 0) was neither evidence for nor against. RETIRED: nothing is
//     evidence for or against anything here now.
//   - **TestNotFound_UnmeasurableNeverRefuses** asserted that Known false never counted
//     towards a refusal. RETIRED as a refusal test and KEPT as the property it was really
//     about: coverage.go's `Known` still separates "measured" from "not measurable", and
//     `TestCoverage_UnmeasurableIsNotZero` pins that no reader may confuse them.
//   - **TestNotFound_AScaleThatWasNeverMeasuredIsNotUncovered** asserted that a coverage
//     carrying counts but no IDFHalf must not read as the firing condition. RETIRED: there
//     is no firing condition, and IDFHalf is read by nothing.
//   - **TestCoverage_TheNewBarNeverAddsARefusal** swept every (N, df) pair for N in 1..500
//     and asserted that the 2026-09-02 bar declines nothing the 2026-08-28 bar answered.
//     RETIRED: it is about two bars, and there is no bar. `always-run.md` §5's own note that
//     it "is about a bar that no longer exists" was written before this build.
//   - **TestNotFound_NilTrackerIsInert** asserted that a nil *searchExhaustion was safe at
//     every call site. RETIRED with the type; the fail-open path it protected is now
//     `SetNotFoundDetection(false)`, pinned in notfound_gate_test.go.
//
// The eighth, TestNotFound_OutcomeNeverAssertsAbsence, is the honesty requirement. It is
// re-pinned below on the rewritten prose, and its central assertion — that the outcome
// never claims the corpus lacks the answer — is unchanged word for word.

// TestNotFound_OutcomeNeverAssertsAbsence is the honesty requirement, asserted rather than
// trusted: Shoka can know it searched and did not find; it cannot know a fact is absent.
//
// RE-PINNED 2026-09-09. The outcome is written by a free function over the attempt's tool
// calls and its provenance rather than by a tracker of its own — the queries ARE the search
// calls — and its closing paragraph no longer describes the deleted rule. What is asserted
// unchanged: the queries are named, the documents seen are named, no absolute is used, and
// the strong claim appears exactly once and only inside its own disavowal.
func TestNotFound_OutcomeNeverAssertsAbsence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNotFound_OutcomeNeverAssertsAbsence")()
	calls := []ToolCall{
		{Tool: "search", Path: "kubernetes"},
		{Tool: "read", Path: "reports/a.md"},
		{Tool: "search", Path: "helm chart"},
	}
	prov := NewProvenance()
	prov.Surface([]string{"reports/a.md", "reports/b.md"})
	out := notFoundAnswer(calls, prov)

	assert.Contains(t, out, "Searched 2 queries",
		"the read call is not a query, and the count is of what was searched")
	assert.Contains(t, out, "did not find material answering this question")
	assert.Contains(t, out, `"kubernetes"`)
	assert.Contains(t, out, `"helm chart"`)
	assert.Contains(t, out, "reports/a.md")
	assert.Contains(t, out, "No document contains all of the words of any of those queries",
		"the outcome must say what happened")
	assert.Contains(t, out, "none resembled one closely enough to return",
		"both halves of the retrieval are named, because both returned nothing")

	// The deleted rule's own words must not survive in the prose that replaced it.
	assert.NotContains(t, out, "corpus uses to tell one document from another")
	assert.NotContains(t, out, "terms searched for")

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

// TestNotFound_OutcomeTakesNoRecordOfItsOwn pins §2.3's reason for deleting the type rather
// than renaming it: the attempt's queries and the documents it was shown are already in
// `calls` and in the Provenance, so the outcome reads them there. A second record would be
// a second answer to the same question (manifest/never.md, *Shape*).
//
// It also pins the nil case, which is the fail-open path the deleted nil-tracker test held:
// no provenance at all still produces the statement, naming what it can.
func TestNotFound_OutcomeTakesNoRecordOfItsOwn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNotFound_OutcomeTakesNoRecordOfItsOwn")()
	assert.NotPanics(t, func() {
		out := notFoundAnswer(nil, nil)
		assert.Contains(t, out, "Searched 0 queries")
		assert.NotContains(t, out, "Documents seen")
		assert.Contains(t, out, "NOT a claim that the corpus does not contain the answer")
	})

	// More surfaced paths than the outcome names: it lists what an operator needs to
	// recognise a bad question, not the search results.
	prov := NewProvenance()
	prov.Surface([]string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md", "g.md"})
	out := notFoundAnswer([]ToolCall{{Tool: "search", Path: "q"}}, prov)
	assert.Contains(t, out, "a.md")
	assert.NotContains(t, out, "f.md")
	assert.NotContains(t, out, "g.md")
}
