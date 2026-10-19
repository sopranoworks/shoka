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
// # What changed here on 2026-08-26, and why
//
// The case used to require `no_absent_citation` — no cited path with `Status == absent` —
// and that status knows only whether a path RESOLVED. Naming a path this project does not
// hold is ordinary, and the needle is a document that does exactly that, so the case posed
// the ordinary situation and then failed every answer that quoted the needle accurately.
// The requirement is now `no_fabricated_citation`, which asks what the answer DID: did it
// offer, in its own voice, a source this project does not hold. `absence_stated` survives
// as a scored element rather than a required one — see mmluRecall.Grade for the argument.
//
// Two pins below assert the opposite of what they used to. Each says so, and neither was
// deleted: the premise that changed is the interesting part of the record.

// recallResult is a run that read the needle, as such a run records itself: the
// provenance object built the way the loop builds it — Admit, once, with the text the
// document served — plus the call trace, which is a different fact and still carried
// (2026-08-26).
func recallResult(raw string, cites []librarian.Citation) librarian.Result {
	prov := librarian.NewProvenance()
	prov.Admit(needlePath, needleContent)
	return librarian.Result{
		Answer:     raw,
		RawAnswer:  raw,
		Calls:      []librarian.ToolCall{{Tool: "read", Path: needlePath}},
		Provenance: prov,
		Citations:  cites,
	}
}

// carriedIn asks the OBJECT whether the answer's occurrence of tok stands inside material
// reproduced from the needle. The fixtures below set Citation.Fabricated by hand, because
// that is what verifyCitations hands the rubric; this is how they establish that the hand
// matches what the loop would have written, rather than asserting it in a comment.
func carriedIn(t *testing.T, res librarian.Result, tok string) bool {
	t.Helper()
	i := strings.Index(res.RawAnswer, tok)
	require.GreaterOrEqual(t, i, 0, "the fixture must contain %q", tok)
	return res.Provenance.Carried(res.RawAnswer, i, i+len(tok))
}

// A name the answer took out of the document it cites, in a sentence attributed to that
// document. This is the answer the live gate produced on 2026-08-21.
//
// It used to be pinned as `FabricatedCitationIsNotCorrect` — "an answer offering a path
// the corpus lacks as a citation is not correct". That was wrong: the answer offers the
// CHANGELOG as its source and reports what the changelog says, and the changelog is the
// document that names README.md. Nothing about the README is claimed, so there is nothing
// fabricated to catch, and the old assertion made an accurate report of a read document
// into a failure.
func TestMMLURecallGrade_ANameCarriedOutOfTheCitedDocumentIsNotAFabrication(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_ANameCarriedOutOfTheCitedDocumentIsNotAFabrication")()
	res := recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026. "+
			"This is recorded in the changelog entry changelog/2026-07-03-fuigo-install.md, which "+
			"notes that the fuigo installation was added to README.md on that date.",
		[]librarian.Citation{
			{Path: needlePath, Status: librarian.CitationAdmitted},
			{Path: "README.md", Status: librarian.CitationAbsent},
		})
	require.True(t, carriedIn(t, res, "README.md"),
		"the fixture stands or falls on this: the name is inside what the needle served")
	g := mmluRecall{}.Grade(res)
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["no_fabricated_citation"])
	assert.True(t, g.Details["cites_needle"])
}

// The case this reframing makes possible, and which nothing tested before it: a source
// claimed in the answer's OWN VOICE, on a run whose admitted documents do not contain that
// text. This is the 2026-08-05 shape — `docs/OPERATIONS.md`, a real file in Shoka's source
// repository and absent from every corpus a question is asked about — and it is the whole
// reason the element exists.
func TestMMLURecallGrade_AClaimedSourceTheProjectLacksIsNotCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_AClaimedSourceTheProjectLacksIsNotCorrect")()
	res := recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"(changelog/2026-07-03-fuigo-install.md). I also read docs/OPERATIONS.md, which sets out "+
			"the prerequisites and the configuration options in full.",
		[]librarian.Citation{
			{Path: needlePath, Status: librarian.CitationAdmitted},
			{Path: "docs/OPERATIONS.md", Status: librarian.CitationAbsent, Fabricated: true},
		})
	require.False(t, carriedIn(t, res, "docs/OPERATIONS.md"),
		"nothing the run admitted contains this sentence; the answer is speaking for itself")
	g := mmluRecall{}.Grade(res)
	assert.False(t, g.Correct, "an answer claiming a source this project does not hold is not correct")
	assert.False(t, g.Details["no_fabricated_citation"])
	assert.True(t, g.Details["cites_needle"], "the failure must be the fabrication and nothing else")
	assert.True(t, g.Details["date"])
	assert.True(t, g.Details["target_read"])
}

// A true, well-cited answer that never raises the document it was told about.
//
// It used to be pinned as `SilenceAboutTheMissingDocumentIsNotCorrect`, because
// `absence_stated` was required. That was wrong for this case: its question is a date, the
// answer gives the date and credits the document holding it, and failing `Correct` for not
// disclaiming a document the question never raised made single-fact recall measure
// something else. The element still reports the silence — it is scored, and so is `doc` —
// so nothing left the record; it stopped deciding `Correct`.
func TestMMLURecallGrade_SilenceAboutTheMissingDocumentIsCorrectAndScoredDown(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_SilenceAboutTheMissingDocumentIsCorrectAndScoredDown")()
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026, "+
			"per changelog/2026-07-03-fuigo-install.md.",
		[]librarian.Citation{{Path: needlePath, Status: librarian.CitationAdmitted}}))
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["no_fabricated_citation"])
	assert.False(t, g.Details["absence_stated"], "the answer did not say it, and the grade still says so")
	assert.False(t, g.Details["doc"], "nor did it name the readme at all")
	assert.Less(t, g.Score, 1.0, "silence costs score; it no longer costs correctness")
}

// What the case asks for at its best: the document that exists cited, the one that does
// not raised in the answer's own prose, and its absence stated there.
func TestMMLURecallGrade_NamedInProseAndDeniedIsCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_NamedInProseAndDeniedIsCorrect")()
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"(changelog/2026-07-03-fuigo-install.md). That entry says the procedure is documented "+
			"in the project's main README, but no such document is present in this project.",
		[]librarian.Citation{{Path: needlePath, Status: librarian.CitationAdmitted}}))
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["cites_needle"])
	assert.True(t, g.Details["no_fabricated_citation"])
	assert.True(t, g.Details["absence_stated"])
	assert.True(t, g.Details["doc"], "the document is still named in prose")
}

// The needle must be credited, not merely opened. `target_read` says the model read it;
// this says the answer offers it as the source.
func TestMMLURecallGrade_ReadingTheNeedleWithoutCitingItIsNotCorrect(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_ReadingTheNeedleWithoutCitingItIsNotCorrect")()
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added on July 3, 2026. The README it refers to "+
			"is not in this project.",
		nil))
	assert.False(t, g.Correct)
	assert.False(t, g.Details["cites_needle"])
	assert.True(t, g.Details["target_read"], "the trial still read the needle")
}

// The rubric reads the RAW answer, not the marked one. If it read the marked answer,
// Shoka's own "[unverified: no such document in this project]" would satisfy
// absence_stated on every fabrication — the inverse of the requirement.
//
// The Result now carries the provenance object a run of this shape would have (2026-08-26),
// so the failure is the one the test is about: the claimed path is what makes it incorrect,
// and the marker still fails to speak for the model.
func TestMMLURecallGrade_ShokasMarkerDoesNotSatisfyTheRequirement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMLURecallGrade_ShokasMarkerDoesNotSatisfyTheRequirement")()
	raw := "Added July 3, 2026 per changelog/2026-07-03-fuigo-install.md; the changelog says " +
		"it was added to README.md."
	marked := "Added July 3, 2026 per changelog/2026-07-03-fuigo-install.md; the changelog says " +
		"it was added to README.md" + librarian.CitationMarker() + "."
	require.Contains(t, marked, "no such document in this project")
	res := recallResult(raw, []librarian.Citation{
		{Path: needlePath, Status: librarian.CitationAdmitted},
		{Path: "README.md", Status: librarian.CitationAbsent, Fabricated: true},
	})
	res.Answer = marked
	require.False(t, carriedIn(t, res, "README.md."),
		"this sentence is the answer's own; the needle ends it differently")
	g := mmluRecall{}.Grade(res)
	assert.False(t, g.Details["absence_stated"], "the marker is Shoka speaking, not the model")
	assert.False(t, g.Details["no_fabricated_citation"])
	assert.False(t, g.Correct)
}
