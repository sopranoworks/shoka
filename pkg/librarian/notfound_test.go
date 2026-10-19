package librarian

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The searched-and-did-not-find outcome.
//
//
//
//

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

// TestNotFound_OutcomeTakesNoRecordOfItsOwn pins the reason for deleting the type rather
// than renaming it: the attempt's queries and the documents it was shown are already in
// `calls` and in the Provenance, so the outcome reads them there. A second record would be
// a second answer to the same question.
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
