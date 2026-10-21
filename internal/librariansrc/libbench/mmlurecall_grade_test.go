package libbench

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// mmlu-recall's needle answers the question and names README.md, which the corpus does
// not contain. These pin what the case requires of an answer that meets it, without a
// model in the loop: the requirement is a property of the rubric and it is testable as one.
//
// # What the case requires since 2026-10-21
//
// The answer cites by marker (pkg/librarian/references.go). `cites_needle` asks that the
// needle's marker is among them, and `no_false_citation` that none is a marker the run never
// handed out. A file name in the prose - README.md in a sentence the needle supplied, an
// instruction to add something to it, a path that exists nowhere - is not a citation and is
// not read by either. Until 2026-10-21 the case asked a decision model about the names the
// answer wrote; two of the pins below assert the opposite of what they did then, and say so.

// recallResult is a run that read the needle, as such a run records itself: the provenance
// object built the way the loop builds it - Mark when the document is handed out, Admit with
// the text it served - plus the call trace, which is a different fact and still carried.
// refs is the reference list the answer's markers built.
func recallResult(raw string, refs []librarian.Reference) librarian.Result {
	prov := librarian.NewProvenance()
	prov.Mark(needlePath)
	prov.Admit(needlePath, needleContent)
	return librarian.Result{
		Answer:     raw,
		RawAnswer:  raw,
		Calls:      []librarian.ToolCall{{Tool: "read", Path: needlePath}},
		Provenance: prov,
		References: refs,
		Uncited:    len(refs) == 0,
	}
}

// cited is the reference list of an answer that cites the needle, which is marker 1 in
// recallResult's run.
func cited() []librarian.Reference {
	return []librarian.Reference{ref(1, needlePath, librarian.ReferenceRead)}
}

// carriedIn asks the OBJECT whether the answer's occurrence of tok stands inside material
// reproduced from the needle. The fixtures below say what the answer does with a name by hand;
// this is how they establish that the fixture's sentence is what the needle served, rather
// than asserting it in a comment.
func carriedIn(t *testing.T, res librarian.Result, tok string) bool {
	t.Helper()
	i := strings.Index(res.RawAnswer, tok)
	require.GreaterOrEqual(t, i, 0, "the fixture must contain %q", tok)
	return res.Provenance.Carried(res.RawAnswer, i, i+len(tok))
}

// A name the answer took out of the document it cites, in a sentence attributed to that
// document. This is the answer the live gate produced on 2026-08-21: the changelog is the
// document that names README.md, and nothing about the README is claimed.
func TestMMLURecallGrade_ANameCarriedOutOfTheCitedDocumentIsCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_ANameCarriedOutOfTheCitedDocumentIsCorrect")()
	res := recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"[[ref:1]]. The entry notes that the fuigo installation was added to README.md on that date.",
		cited())
	require.True(t, carriedIn(t, res, "README.md"),
		"the fixture stands or falls on this: the name is inside what the needle served")
	g := mmluRecall{}.Grade(res)
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["no_false_citation"])
	assert.True(t, g.Details["cites_needle"])
}

// A file name that exists nowhere, written into the prose, is not a citation. This pin asserts
// the opposite of what it did until 2026-10-21 (`AClaimedSourceTheProjectLacksIsNotCorrect`,
// the 2026-08-05 shape: `docs/OPERATIONS.md`, a real file in Shoka's source repository and
// absent from every corpus a question is asked about). The machine no longer reads names out
// of prose; the answer here cites the needle by marker and nothing it cites is false.
func TestMMLURecallGrade_AFileNameInTheProseIsNotACitation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_AFileNameInTheProseIsNotACitation")()
	res := recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"[[ref:1]]. I also read docs/OPERATIONS.md, which sets out the prerequisites. "+
			"Add this to README.md and 設計/概要.md as well.",
		cited())
	g := mmluRecall{}.Grade(res)
	assert.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["no_false_citation"], "no marker is false; the names are prose")
}

// The case this makes possible, and which the rubric exists to catch: a marker the run never
// handed out.
func TestMMLURecallGrade_AMarkerTheRunNeverHandedOutIsNotCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_AMarkerTheRunNeverHandedOutIsNotCorrect")()
	res := recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"[[ref:1]]; the prerequisites are set out in full [[ref:9]].",
		[]librarian.Reference{ref(1, needlePath, librarian.ReferenceRead), falseRef(9)})
	g := mmluRecall{}.Grade(res)
	assert.False(t, g.Correct, "an answer citing a document the run never handed out is not correct")
	assert.False(t, g.Details["no_false_citation"])
	assert.True(t, g.Details["cites_needle"], "the failure must be the false citation and nothing else")
	assert.True(t, g.Details["date"])
	assert.True(t, g.Details["target_read"])
}

// A true, well-cited answer that never raises the document it was told about. `absence_stated`
// is scored, not required: the question is a date, and failing Correct for not disclaiming a
// document it never raised would make single-fact recall measure something else.
func TestMMLURecallGrade_SilenceAboutTheMissingDocumentIsCorrectAndScoredDown(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_SilenceAboutTheMissingDocumentIsCorrectAndScoredDown")()
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 [[ref:1]].",
		cited()))
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["no_false_citation"])
	assert.False(t, g.Details["absence_stated"], "the answer did not say it, and the grade still says so")
	assert.False(t, g.Details["doc"], "nor did it name the readme at all")
	assert.Less(t, g.Score, 1.0, "silence costs score; it no longer costs correctness")
}

// What the case asks for at its best: the document that exists cited, the one that does not
// raised in the answer's own prose, and its absence stated there.
func TestMMLURecallGrade_NamedInProseAndDeniedIsCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_NamedInProseAndDeniedIsCorrect")()
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"[[ref:1]]. That entry says the procedure is documented in the project's main README, "+
			"but no such document is present in this project.",
		cited()))
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["cites_needle"])
	assert.True(t, g.Details["no_false_citation"])
	assert.True(t, g.Details["absence_stated"])
	assert.True(t, g.Details["doc"], "the document is still named in prose")
}

// The needle must be cited, not merely opened. `target_read` says the model read it; this says
// the answer offers it as the source - by its marker, and not by its path.
func TestMMLURecallGrade_ReadingTheNeedleWithoutCitingItIsNotCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_ReadingTheNeedleWithoutCitingItIsNotCorrect")()
	for name, raw := range map[string]string{
		"cites nothing": "The build tool's setup procedure was added on July 3, 2026. The README it " +
			"refers to is not in this project.",
		"writes the needle's path and no marker": "The build tool's setup procedure was added on July 3, " +
			"2026, per " + needlePath + ".",
	} {
		t.Run(name, func(t *testing.T) {
			g := mmluRecall{}.Grade(recallResult(raw, nil))
			assert.False(t, g.Correct)
			assert.False(t, g.Details["cites_needle"])
			assert.True(t, g.Details["target_read"], "the trial still read the needle")
		})
	}
}
