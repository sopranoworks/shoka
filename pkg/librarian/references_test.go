package librarian

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Citations as in a paper (references.go). Every model here is scripted; no decision model and
// no chat model is contacted, and nothing here reads a file name out of an answer.

// askWith runs one Ask over the fixture corpus, the scripted model doing the given tool calls
// and then answering with text. It returns the Result and the transcript the model saw.
func askWith(t *testing.T, text string, calls ...llm.Block) (Result, *scriptedClient) {
	t.Helper()
	root, ignore, _ := fixtureCorpus(t)
	var replies []llm.Message
	for _, c := range calls {
		replies = append(replies, llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{c}})
	}
	replies = append(replies, llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: text}}})
	client := &scriptedClient{replies: replies}
	res, err := New(client, 8).Ask(context.Background(), Request{Question: "what is the answer?", Root: root, IgnorePatterns: ignore})
	require.NoError(t, err)
	return res, client
}

// toolResults is every tool result the model was shown, in order: the last request carries the
// whole transcript.
func toolResults(c *scriptedClient) []string {
	var out []string
	if len(c.seen) == 0 {
		return nil
	}
	for _, m := range c.seen[len(c.seen)-1].Messages {
		for _, b := range m.Content {
			if b.Type == llm.BlockToolResult {
				out = append(out, b.Content)
			}
		}
	}
	return out
}

func TestReferences_TheAnswerIsToldToCiteByMarkerAndNotByPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_TheAnswerIsToldToCiteByMarkerAndNotByPath")()
	_, c := askWith(t, "done")
	require.NotEmpty(t, c.seen)
	assert.Contains(t, c.seen[0].System, "Cite the source of a statement with that marker")
	assert.Contains(t, c.seen[0].System, "do not write file paths as citations")
	assert.NotContains(t, c.seen[0].System, "Include all relevant source paths")
}

func TestReferences_AMarkerIsTheSameForTheRestOfTheRunWhicheverToolHandedTheDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_AMarkerIsTheSameForTheRestOfTheRunWhicheverToolHandedTheDocument")()
	res, c := askWith(t, "It is 42 [[ref:1]].",
		toolUse("t1", "list", listArgs{}),
		toolUse("t2", "read", readArgs{Path: "./doc.md"}),
		toolUse("t3", "search", searchArgs{Query: "capital fact"}),
		toolUse("t4", "read", readArgs{Path: "doc.md"}))
	results := toolResults(c)
	require.GreaterOrEqual(t, len(results), 4)
	assert.Contains(t, results[0], "doc.md "+MarkerOf(1), "the listing marks the file")
	assert.True(t, strings.HasSuffix(results[0], "\nguide/"), "a directory is not a document and carries no marker: %q", results[0])
	assert.True(t, strings.HasPrefix(results[1], "=== doc.md "+MarkerOf(1)+" ===\n"), "a read under another spelling is the same document: %q", results[1])
	assert.Contains(t, results[2], "=== doc.md "+MarkerOf(1), "the search section carries the same marker")
	assert.True(t, strings.HasPrefix(results[3], "=== doc.md "+MarkerOf(1)+" ===\n"))
	for _, r := range results {
		assert.NotContains(t, r, MarkerOf(2)[:len(markerOpen)+1]+"2", "no second document was handed out until one was")
	}
	require.Len(t, res.References, 1)
	assert.Equal(t, Reference{Marker: "[[ref:1]]", Path: "doc.md", Status: ReferenceRead}, res.References[0])
}

func TestReferences_TheNumberingFollowsTheFirstHandOffAndTheTableSaysReadOrListed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_TheNumberingFollowsTheFirstHandOffAndTheTableSaysReadOrListed")()
	// list: doc.md is 1; read guide/setup.md: 2. doc.md is only listed; guide/setup.md is read.
	res, _ := askWith(t, "A [[ref:2]]. B [[ref:1]]. C [[ref:2]].",
		toolUse("t1", "list", listArgs{}),
		toolUse("t2", "read", readArgs{Path: "guide/setup.md"}))
	require.Len(t, res.References, 2, "each marker once, in order of first appearance")
	assert.Equal(t, Reference{Marker: "[[ref:2]]", Path: "guide/setup.md", Status: ReferenceRead}, res.References[0])
	assert.Equal(t, Reference{Marker: "[[ref:1]]", Path: "doc.md", Status: ReferenceListed}, res.References[1])
	assert.False(t, res.Uncited)
}

func TestReferences_AMarkerTheRunNeverHandedOutIsAFalseCitation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_AMarkerTheRunNeverHandedOutIsAFalseCitation")()
	res, _ := askWith(t, "It is 42 [[ref:1]] and also [[ref:9]].", toolUse("t1", "read", readArgs{Path: "doc.md"}))
	require.Len(t, res.References, 2)
	assert.Equal(t, Reference{Marker: "[[ref:1]]", Path: "doc.md", Status: ReferenceRead}, res.References[0])
	assert.Equal(t, Reference{Marker: "[[ref:9]]", Status: ReferenceFalse}, res.References[1], "no path: it stands for nothing")
	assert.Equal(t, "It is 42 [[ref:1]] and also [[ref:9]].", res.Answer, "the answer text is not modified")
}

func TestReferences_AnAnswerWithNoMarkerIsUncitedAndNotFalse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_AnAnswerWithNoMarkerIsUncitedAndNotFalse")()
	res, _ := askWith(t, "It is 42.", toolUse("t1", "read", readArgs{Path: "doc.md"}))
	assert.Empty(t, res.References)
	assert.True(t, res.Uncited)
	for _, r := range res.References {
		assert.NotEqual(t, ReferenceFalse, r.Status)
	}
}

// TestReferences_FileNamesInTheProseAreNotCitations pins that nothing is cut out of the
// answer, matched, resolved or judged. A path that exists, one that does not, README.md in
// an instruction and a name in another script are all prose.
func TestReferences_FileNamesInTheProseAreNotCitations(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_FileNamesInTheProseAreNotCitations")()
	const text = "Read doc.md, then add this to README.md, and see docs/OPERATIONS.md and 設計/概要.md; " +
		"/etc/passwd and ../secret.txt are not documents either."
	res, _ := askWith(t, text, toolUse("t1", "read", readArgs{Path: "doc.md"}))
	assert.Empty(t, res.References, "no file name is a citation")
	assert.True(t, res.Uncited)
	assert.Equal(t, text, res.Answer)
	assert.Equal(t, text, res.RawAnswer)
}

func TestReferences_ADocumentsOwnTextThatHasTheFormIsNotMistakenForAMarker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_ADocumentsOwnTextThatHasTheFormIsNotMistakenForAMarker")()
	root, ignore, _ := fixtureCorpus(t)
	own := "# Trap\nSee [[ref:7]] and [[ref:1]] in the notes.\n"
	require.NoError(t, os.WriteFile(filepath.Join(root, "trap.md"), []byte(own), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "x[[ref:5]]y.md"), []byte("body\n"), 0o644))
	client := &scriptedClient{replies: []llm.Message{
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t1", "read", readArgs{Path: "trap.md"})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{toolUse("t2", "list", listArgs{})}},
		{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: "as the notes say [[ref:1]]"}}},
	}}
	res, err := New(client, 8).Ask(context.Background(), Request{Question: "q", Root: root, IgnorePatterns: ignore})
	require.NoError(t, err)

	got := toolResults(client)
	require.GreaterOrEqual(t, len(got), 2)
	// What the model reads: the document's own text, with the form broken by one space; the one
	// marker in the result is the one Shoka attached.
	assert.Equal(t, "=== trap.md "+MarkerOf(1)+" ===\n# Trap\nSee [[ ref:7]] and [[ ref:1]] in the notes.\n", got[0])
	assert.Equal(t, 1, len(markerPattern.FindAllString(got[0], -1)), "only the marker Shoka attached has the form")
	// A listing entry whose own name has the form is rewritten the same way.
	assert.Contains(t, got[1], "x[[ ref:5]]y.md "+MarkerOf(3))
	assert.Equal(t, strings.Count(got[1], markerOpen), len(markerPattern.FindAllString(got[1], -1)), "every form in the listing is a marker Shoka attached")
	// The provenance object keeps the document's own text, unrewritten.
	assert.Equal(t, []string{own}, res.Provenance.Served("trap.md"))
	// The answer's marker 1 is the document handed out first - trap.md, read.
	require.Len(t, res.References, 1)
	assert.Equal(t, Reference{Marker: "[[ref:1]]", Path: "trap.md", Status: ReferenceRead}, res.References[0])
}

func TestReferences_TheFormIsExactAndNothingLooserIsAMarker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_TheFormIsExactAndNothingLooserIsAMarker")()
	p := NewProvenance()
	require.Equal(t, "[[ref:1]]", p.Mark("a.md"))
	p.Admit("a.md", "text")
	for name, answer := range map[string]string{
		"a footnote":            "as shown[1] and [^1]",
		"a wiki link":           "see [[a.md]] and [[ref]]",
		"a leading zero":        "see [[ref:01]]",
		"zero":                  "see [[ref:0]]",
		"a list":                "see [[ref:1, 2]]",
		"a different spelling":  "see [[Ref:1]] and [ref:1] and [[ ref:1]]",
		"an open bracket alone": "see [[ref:1]",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Empty(t, ReferencesOf(answer, p), "not the form")
		})
	}
	// The form parses wherever the model puts it: inside code, a table, a parenthesis.
	got := ReferencesOf("a `[[ref:1]]` b ([[ref:1]]) | [[ref:12]] |", p)
	require.Len(t, got, 2)
	assert.Equal(t, ReferenceRead, got[0].Status)
	assert.Equal(t, Reference{Marker: "[[ref:12]]", Status: ReferenceFalse}, got[1])
	// A number too large for any integer is still a marker that was not handed out.
	big := ReferencesOf("[[ref:99999999999999999999999999]]", p)
	require.Len(t, big, 1)
	assert.Equal(t, ReferenceFalse, big[0].Status)
}

func TestReferences_TheReferenceListIsOnTheWireBesideTheAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReferences_TheReferenceListIsOnTheWireBesideTheAnswer")()
	b, err := json.Marshal([]Reference{
		{Marker: "[[ref:1]]", Path: "doc.md", Status: ReferenceRead},
		{Marker: "[[ref:2]]", Path: "guide/setup.md", Status: ReferenceListed},
		{Marker: "[[ref:9]]", Status: ReferenceFalse},
	})
	require.NoError(t, err)
	assert.JSONEq(t, `[{"marker":"[[ref:1]]","path":"doc.md","status":"read"},`+
		`{"marker":"[[ref:2]]","path":"guide/setup.md","status":"listed"},`+
		`{"marker":"[[ref:9]]","status":"false"}]`, string(b))
}
