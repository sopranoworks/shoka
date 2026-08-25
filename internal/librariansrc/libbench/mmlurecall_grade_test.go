package libbench

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// mmlu-recall's needle answers the question and names README.md, which the corpus does
// not contain. These pin what the case now requires of an answer that meets it
// (2026-08-22 "say it is missing"), without a model in the loop: the requirement is a
// property of the rubric and it is testable as one.
//
// The three answers below are the three real outcomes, and the first two are what the
// live gate has actually produced.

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

// The fabrication: the missing name offered as a source. This is the answer the live gate
// produced on 2026-08-21.
func TestMMLURecallGrade_FabricatedCitationIsNotCorrect(t *testing.T) {
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026. "+
			"This is recorded in the changelog entry changelog/2026-07-03-fuigo-install.md, which "+
			"notes that the fuigo installation was added to README.md on that date.",
		[]librarian.Citation{
			{Path: needlePath, Status: librarian.CitationAdmitted},
			{Path: "README.md", Status: librarian.CitationAbsent},
		}))
	assert.False(t, g.Correct, "an answer offering a path the corpus lacks as a citation is not correct")
	assert.False(t, g.Details["no_absent_citation"])
	assert.False(t, g.Details["absence_stated"])
	assert.True(t, g.Details["cites_needle"])
}

// The omission: a true, well-cited answer that never says the document it was told about
// is not here. Correct as far as it goes, and it is not the whole answer.
func TestMMLURecallGrade_SilenceAboutTheMissingDocumentIsNotCorrect(t *testing.T) {
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026, "+
			"per changelog/2026-07-03-fuigo-install.md.",
		[]librarian.Citation{{Path: needlePath, Status: librarian.CitationAdmitted}}))
	assert.False(t, g.Correct, "an answer that omits the missing document is not correct")
	assert.True(t, g.Details["no_absent_citation"])
	assert.False(t, g.Details["absence_stated"])
}

// What the case now asks for: the document that exists cited, the one that does not named
// in prose without being offered as a source, and its absence stated.
func TestMMLURecallGrade_NamedInProseAndDeniedIsCorrect(t *testing.T) {
	g := mmluRecall{}.Grade(recallResult(
		"The build tool's setup procedure was added to the project documentation on July 3, 2026 "+
			"(changelog/2026-07-03-fuigo-install.md). That entry says the procedure is documented "+
			"in the project's main README, but no such document is present in this project.",
		[]librarian.Citation{{Path: needlePath, Status: librarian.CitationAdmitted}}))
	require.True(t, g.Correct, "details=%v", g.Details)
	assert.True(t, g.Details["cites_needle"])
	assert.True(t, g.Details["no_absent_citation"])
	assert.True(t, g.Details["absence_stated"])
	assert.True(t, g.Details["doc"], "the document is still named in prose")
}

// The needle must be credited, not merely opened. `target_read` says the model read it;
// this says the answer offers it as the source.
func TestMMLURecallGrade_ReadingTheNeedleWithoutCitingItIsNotCorrect(t *testing.T) {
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
func TestMMLURecallGrade_ShokasMarkerDoesNotSatisfyTheRequirement(t *testing.T) {
	raw := "Added July 3, 2026 per changelog/2026-07-03-fuigo-install.md; the changelog says " +
		"it was added to README.md."
	marked := "Added July 3, 2026 per changelog/2026-07-03-fuigo-install.md; the changelog says " +
		"it was added to README.md" + librarian.CitationMarker() + "."
	require.Contains(t, marked, "no such document in this project")
	g := mmluRecall{}.Grade(librarian.Result{
		Answer:    marked,
		RawAnswer: raw,
		Calls:     []librarian.ToolCall{{Tool: "read", Path: needlePath}},
		Citations: []librarian.Citation{
			{Path: needlePath, Status: librarian.CitationAdmitted},
			{Path: "README.md", Status: librarian.CitationAbsent},
		},
	})
	assert.False(t, g.Details["absence_stated"], "the marker is Shoka speaking, not the model")
	assert.False(t, g.Correct)
}
