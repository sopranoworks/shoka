package storage

import (
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A space is a boundary; a change of script is not (2026-09-09), where it reaches the
// terms this package stores and searches.
//
// The seam's own pins are in internal/lexeme. These are the two things that can only be
// asserted here: what the change does to a document's length, and whether a label recovered
// inside a Japanese run actually participates in a search.

// TestDLForAWhitespaceDelimitedDocumentIsUnchanged is the §2 hold.
//
// The boundary this change moved only ever fell INSIDE a stretch with no separator in it, so
// a document that separates its words cannot have moved at all — not its terms and not its
// length. Asserted against the run count computed from the text rather than against a
// number, so it says what it means.
func TestDLForAWhitespaceDelimitedDocumentIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDLForAWhitespaceDelimitedDocumentIsUnchanged")()
	const body = "# Note\n\nThe scheduler retries the failed job, and the reranker reads " +
		"what the index holds. MaxDepth=3, handler_agent, v2.\n"

	want := len(strings.FieldsFunc(body, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}))
	require.Greater(t, want, 15, "the fixture is a real paragraph")

	assert.Equal(t, want, lexicalLength(body),
		"one term per run of letters and digits, which is the pre-2026-08-08 count")
	doc := lexicalDoc("x.md", []byte(body), recency.Unlanded())
	assert.Equal(t, want+lexicalLength("x.md"), doc.DL,
		"and dl is that count plus the path's, which lexicalDoc scans as well")

	sum := 0
	for _, term := range doc.Terms {
		sum += term.Count
	}
	assert.Equal(t, doc.DL, sum, "dl is still the sum of the stored counts, by construction")
}

// TestALabelInsideAJapaneseRunIsAContentTerm is the case the change exists for, followed
// through to the question the search actually runs.
//
// # What it used to be
//
// The run split cut "AN" out of "項目ANを実装" before any analyser saw it, so the term half
// was asked about a two-letter Latin run with no context. The closed-class surface list
// holds "an", so the label was Ordinary and dropped from every consumer that reads the
// content terms — the search ran without it. The run reaches the analyser whole now, and
// the analyser places it as a noun; which tag that is stays inside internal/lexeme, where
// internal/archlint's second seam anchor requires it to stay.
func TestALabelInsideAJapaneseRunIsAContentTerm(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestALabelInsideAJapaneseRunIsAContentTerm")()
	q := lexicalQuery("項目ANを実装")
	assert.Equal(t, []string{"項目", "an", "を", "実装"}, q.all)
	assert.Equal(t, []string{"項目", "an", "実装"}, q.content,
		"the particle is ordinary and the label is not: the search is about the label")

	// And the same spelling with a space in it is still the case DY records, because a
	// separator really does end a run and the list really is asked about "an".
	assert.Equal(t, []string{"項目", "an"}, lexicalQuery("項目 AN").all)
	assert.Equal(t, []string{"項目"}, lexicalQuery("項目 AN").content,
		"a space-separated two-letter label is still dropped; that is DY and it stays open")
}

// TestTheLabelDecidesWhichDocumentAnswers is the same fact where it can be observed: two
// documents differing only in the label, and a question naming one of them.
func TestTheLabelDecidesWhichDocumentAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLabelDecidesWhichDocumentAnswers")()
	s := idfProject(t, map[string]string{
		"an.md": "# A\n\n項目ANを実装した記録。\n",
		"bn.md": "# B\n\n項目BNを実装した記録。\n",
	})

	found := termsOf(t, s, "ns", "proj", "項目ANを実装")
	require.Greater(t, found.Len(), 0, "the question retrieves")
	assert.Greater(t, evaluationOf(found, "an.md"), evaluationOf(found, "bn.md"),
		"the document holding the label the question named scores above the one that does "+
			"not; when the label was dropped the two were indistinguishable")
}

// TestAnIdentifierWithAnUnderscoreIsStillTheWordsItIsMadeOf pins the separator set where
// this change did NOT reach, because that is the boundary it would be easiest to move by
// accident while moving the other one.
//
// The underscore is a separator and stays one: splitting "handler_agent" is a measured
// decision recorded in lexeme's own splitScan comment. So a Japanese sentence containing an
// underscored identifier is TWO runs and not one, and the identifier is its two words.
func TestAnIdentifierWithAnUnderscoreIsStillTheWordsItIsMadeOf(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnIdentifierWithAnUnderscoreIsStillTheWordsItIsMadeOf")()
	got := lexicalTokens("この機能はMCPのsearch_filesで設定する")
	assert.Equal(t,
		[]string{"この", "機能", "は", "mcp", "の", "search", "files", "で", "設定", "する"},
		got,
		"two runs, divided at the underscore, and every part of each of them placed")
	assert.Contains(t, got, "mcp", "the identifier beside the particle survives whole")
}
