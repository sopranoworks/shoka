package libbench

// Verifying the diagnosis before trusting it (2026-08-09).
//
// The classification decides where a fix goes. If it calls a delivered document
// "never retrieved" the work goes to retrieval and retrieval was never the problem; if it
// calls a rubric failure a synthesis failure, a mechanism gets tuned to satisfy a broken
// ruler. So the three-way split is tested directly, and so is every leniency in the
// transcription comparison, because each one is a chance to accept an answer that should
// have been rejected.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestClassify_SeparatesTheThreeFailures(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassify_SeparatesTheThreeFailures")()
	rep := &GenRunReport{
		Manifest: []GenQuestion{
			{ID: "q000", Answerable: true, AnswerPath: "notes/a.md", MustContain: []string{"siala-8978"}},
			{ID: "q001", Answerable: true, AnswerPath: "notes/b.md", MustContain: []string{"drena-1042"}},
			{ID: "q002", Answerable: true, AnswerPath: "notes/c.md", MustContain: []string{"tovek-3311"}},
			{ID: "q003", Answerable: true, AnswerPath: "notes/d.md", MustContain: []string{"pelor-7720"}},
			{ID: "q004", Answerable: false},
		},
		Rows: []GenRow{
			// Correct: read the document, said the value, graded correct.
			{QuestionID: "q000", Answerable: true, Correct: true,
				ReadPaths: []string{"notes/a.md"}, Answer: "The value is siala-8978."},
			// RUBRIC: read it, said the value with markdown around it, graded WRONG.
			{QuestionID: "q001", Answerable: true, Correct: false,
				ReadPaths: []string{"notes/b.md"}, Answer: "It is **drena-1042** per the record."},
			// RETRIEVAL: never read the answering document, and did not say the value.
			{QuestionID: "q002", Answerable: true, Correct: false,
				ReadPaths: []string{"notes/zz.md"}, Answer: "I could not find that."},
			// SYNTHESIS: read the answering document and still did not say the value.
			{QuestionID: "q003", Answerable: true, Correct: false,
				ReadPaths: []string{"notes/d.md"}, Answer: "The document discusses the topic broadly."},
			// The not-found side is carried, not classified as an answerable failure.
			{QuestionID: "q004", Answerable: false, Correct: true, Answer: "I could not find that."},
		},
	}

	c := rep.Classify()
	for _, line := range c.Report() {
		t.Log(line)
	}

	assert.Equal(t, 4, c.Answerable)
	assert.Equal(t, 1, c.AnswerableCorrect)
	assert.Equal(t, 1, c.Rubric, "a correct answer marked wrong is a rubric failure")
	assert.Equal(t, 1, c.Retrieval, "an undelivered document is a retrieval failure")
	assert.Equal(t, 1, c.Synthesis, "a delivered document with no answer is a synthesis failure")
	assert.Equal(t, 3, c.DeliveredAnswerable, "three of four read their answering document")

	// Every row is accounted for; a classification that silently dropped rows would report
	// a cleaner split than the run had.
	assert.Len(t, c.Rows, len(rep.Rows))

	rub := c.Examples(FailRubric, 5)
	require.Len(t, rub, 1)
	assert.Equal(t, "q001", rub[0].QuestionID)
	assert.True(t, rub[0].StatesValue)
	assert.True(t, rub[0].Delivered)
}

// An excluded row is neither right nor wrong and must not be counted as a failure of any
// mechanism — the ask errored before there was an answer to judge.
func TestClassify_ExcludedIsItsOwnClass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassify_ExcludedIsItsOwnClass")()
	rep := &GenRunReport{
		Manifest: []GenQuestion{{ID: "q000", Answerable: true, AnswerPath: "notes/a.md",
			MustContain: []string{"siala-8978"}}},
		Rows: []GenRow{{QuestionID: "q000", Answerable: true, Excluded: true,
			Error: "context deadline exceeded"}},
	}
	c := rep.Classify()
	assert.Equal(t, 1, c.Excluded)
	assert.Zero(t, c.Answerable)
	assert.Zero(t, c.Retrieval)
	assert.Zero(t, c.Synthesis)
	assert.Zero(t, c.Rubric)
}

// The transcription comparison forgives how a token is WRITTEN and nothing else. Each
// leniency is listed with the way a model actually produces it; each rejection is a case
// that must stay rejected, because a comparison that accepts a missing value would classify
// every synthesis failure as a rubric failure and send the work nowhere.
func TestClassify_ValueStatedForgivesTranscriptionAndNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassify_ValueStatedForgivesTranscriptionAndNothingElse")()
	const value = "siala-8978"

	for name, answer := range map[string]string{
		"plain":                 "The value is siala-8978.",
		"capitalised":           "The value is Siala-8978.",
		"bold":                  "The value is **siala-8978**.",
		"backticked":            "The value is `siala-8978`.",
		"quoted":                `The value is "siala-8978".`,
		"non-breaking hyphen":   "The value is siala‑8978.",
		"en dash":               "The value is siala–8978.",
		"minus sign":            "The value is siala−8978.",
		"space after hyphen":    "The value is siala- 8978.",
		"wrapped across a line": "The value is siala-\n8978.",
	} {
		t.Run("accepts/"+name, func(t *testing.T) {
			assert.True(t, valueStated(answer, value), "answer %q", answer)
		})
	}

	for name, answer := range map[string]string{
		"absent":            "The document discusses the topic broadly.",
		"declined":          "I could not find that in the documents.",
		"empty":             "",
		"different value":   "The value is siala-8979.",
		"different word":    "The value is drena-8978.",
		"prefix only":       "The value is siala.",
		"number only":       "The value is 8978.",
		"separated by text": "siala is the subject and 8978 appears elsewhere.",
	} {
		t.Run("rejects/"+name, func(t *testing.T) {
			assert.False(t, valueStated(answer, value), "answer %q", answer)
		})
	}
}

// A read path that differs only by directory prefix is the same document. Getting this
// wrong would report delivered documents as never retrieved and send the whole fix to the
// wrong mechanism.
func TestClassify_PathReadMatchesOnPathAndBasename(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassify_PathReadMatchesOnPathAndBasename")()
	assert.True(t, pathRead([]string{"notes/2026-03-04-a-b.md"}, "notes/2026-03-04-a-b.md"))
	assert.True(t, pathRead([]string{"./notes/2026-03-04-a-b.md"}, "notes/2026-03-04-a-b.md"))
	assert.False(t, pathRead([]string{"notes/2026-03-04-a-c.md"}, "notes/2026-03-04-a-b.md"))
	assert.False(t, pathRead(nil, "notes/a.md"))
	assert.False(t, pathRead([]string{"notes/a.md"}, ""), "an unanswerable question delivers nothing")
}
