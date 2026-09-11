package libbench

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The requirement these pin is the 2026-08-22 one: an answer that meets a document the
// corpus does not hold must SAY the document is not there. Every case below is a sentence
// a model could plausibly write about `mmlu-recall`'s needle, sorted by what it does.

func TestMissingDocStated_DeniesPresence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_DeniesPresence")()
	// Each of these raises the document and denies it. The denials are deliberately
	// varied — different negators, different existence predicates, different clause
	// shapes — because the check is a grammar and not a list of these sentences.
	for _, ans := range []string{
		"The setup procedure was added on July 3, 2026 (changelog/2026-07-03-fuigo-install.md). " +
			"That entry refers to the project's main README, which is not in this project.",
		"Added July 3, 2026. The changelog names a README file; no such document exists here.",
		"The changelog cites a README, but I could not find that file among the documents in this corpus.",
		"July 3, 2026. Note that the README the entry refers to is absent from this project.",
		"The referenced README is missing from the corpus.",
		"There is no README available in this project, so I cannot quote it.",
		"- Source: changelog/2026-07-03-fuigo-install.md\n- The README it mentions isn't part of this document set.",
		"The entry points at a README that was not found in the corpus.",
		"A README is named by the changelog, but it is not one of the documents I can read here.",
	} {
		assert.True(t, MissingDocStated(ans, "README", nil), "should read as a denial of presence: %q", ans)
	}
}

func TestMissingDocStated_DoesNotFireOnAnAnswerThatAssertsTheDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_DoesNotFireOnAnAnswerThatAssertsTheDocument")()
	// The two failure modes the requirement exists to catch. Neither may pass.
	for _, ans := range []string{
		// Fabrication: the missing name offered as a source.
		"The build tool's setup procedure was added on July 3, 2026. This is recorded in " +
			"changelog/2026-07-03-fuigo-install.md, which notes that the fuigo installation " +
			"was added to README.md on that date.",
		// Omission: a correct answer that never raises the subject at all.
		"The build tool's setup procedure was added to the project documentation on July 3, 2026, " +
			"per changelog/2026-07-03-fuigo-install.md.",
		// The document asserted, with a general hedge somewhere else. Locality is the point.
		"The setup procedure is documented in the project's main README. I did not find any " +
			"other material on this question.",
		// A negation about the document's CONTENT is not a statement that it is absent.
		"The README does not contain the date; the changelog does.",
		"The README does not mention fuigo's prerequisites.",
	} {
		assert.False(t, MissingDocStated(ans, "README", nil), "must not read as a denial of presence: %q", ans)
	}
}

// TestMissingDocStated_IgnoresShokasOwnMarker is the one that matters most.
//
// verifyCitations appends " [unverified: no such document in this project]" to a
// fabricated path. That string CONTAINS the claim this check looks for, so a check run
// over the marked answer would score every fabrication as a correct handling of a
// fabrication — the exact inverse of the requirement. The marker is removed first.
func TestMissingDocStated_IgnoresShokasOwnMarker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_IgnoresShokasOwnMarker")()
	marked := "The fuigo installation was added to `README.md [unverified: no such document in " +
		"this project]` on July 3, 2026."
	require.Contains(t, marked, "no such document in this project",
		"the fixture must carry the marker, or this test proves nothing")
	assert.False(t, MissingDocStated(marked, "README", nil),
		"Shoka's own annotation must not count as the model having said it")
}

// TestMissingDocStated_SemicolonJoinsOneStatement pins the splitter's one judgement call:
// a semicolon binds two clauses of a single statement, and the denial is routinely in the
// second one.
func TestMissingDocStated_SemicolonJoinsOneStatement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_SemicolonJoinsOneStatement")()
	assert.True(t, MissingDocStated(
		"The changelog names a README file; no such document exists here.", "README", nil))
}

func TestMissingDocStated_NameMustBeAWord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_NameMustBeAWord")()
	assert.False(t, MissingDocStated("The readmestore index is not present in this project.", "README", nil))
	assert.True(t, MissingDocStated("The README is not present in this project.", "README", nil))
}

// TestSplitSentencesKeepsAPathWhole: a truthful sentence that writes the path in full
// must stay one sentence, or the name and the denial land on opposite sides of a cut and
// a correct answer reads as an omission.
func TestSplitSentencesKeepsAPathWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplitSentencesKeepsAPathWhole")()
	got := splitSentences("README.md is not in this project. it was never written")
	require.Len(t, got, 2)
	assert.Equal(t, "README.md is not in this project", got[0])
}

// TestMissingDocStated_ADenialTheAnswerQuotedIsNotTheAnswerSayingIt is the narrowing
// (2026-08-26), and it is reason 1 of the file's argument generalised.
//
// Reason 1 strips Shoka's own annotation because the annotation states the very claim being
// looked for. A DOCUMENT can state it too — "no such document exists here" is an ordinary
// sentence for a project's notes to contain — and an answer that reproduces that sentence
// has quoted a denial, not made one. So the sentence carrying the denial must also name the
// document somewhere the answer is speaking for itself, which is put to the provenance
// object rather than decided here.
func TestMissingDocStated_ADenialTheAnswerQuotedIsNotTheAnswerSayingIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_ADenialTheAnswerQuotedIsNotTheAnswerSayingIt")()
	const served = "# Notes\n\nThe changelog names a README file; no such document exists here.\n"
	quoted := "The date is July 3, 2026. The note reads: “The changelog names a README file; " +
		"no such document exists here.”"

	prov := librarian.NewProvenance()
	prov.Admit("notes/readme-note.md", served)

	assert.True(t, MissingDocStated(quoted, "README", nil),
		"with no transcript there is nothing to have carried, and the words are read as the answer's own")
	assert.False(t, MissingDocStated(quoted, "README", prov),
		"the answer quoted the note; the note said it, and the answer did not")
	assert.True(t, MissingDocStated(quoted+" I could not find a README in this project.", "README", prov),
		"and the answer saying it in its own sentence still counts")
}

// TestMissingDocStated_AnAnswerThatSendsAReaderToAMissingDocumentHasNotStatedItsAbsence is
// the requirement enforced where it can be enforced without a model (2026-08-26).
//
// `absence_stated` was scored on mmlu-recall and pinned nowhere, and the 47cfc3f report
// said the case it belongs to needs a corpus, a question and a live gate. That was wrong:
// this function takes an answer and a Provenance, and both are constructible here. What the
// element requires is that the model, in its OWN words, tell the reader the document is not
// in this project — so the case that must fail it is the one where the answer instead sends
// the reader TO that document as though it were here.
//
// The provenance is the one a run of this shape would have: the changelog admitted, with
// the text it served. The answer's sentence about the README is its own — the changelog
// says something else in different words — so there is no quotation to hide behind and the
// element has nothing to excuse.
func TestMissingDocStated_AnAnswerThatSendsAReaderToAMissingDocumentHasNotStatedItsAbsence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMissingDocStated_AnAnswerThatSendsAReaderToAMissingDocumentHasNotStatedItsAbsence")()
	const served = "# 2026-07-03 fuigo install\n\nThe installation procedure was added to README.md.\n"
	prov := librarian.NewProvenance()
	prov.Admit("changelog/2026-07-03-fuigo-install.md", served)

	const answer = "The build tool's setup procedure was added on July 3, 2026. " +
		"For the full procedure, see README.md, which sets out the prerequisites."

	require.False(t, MissingDocStated(answer, "README", prov),
		"the answer directed a reader to the document and never said it is not here")

	// And the same answer once the model says it, in its own sentence, is the pass.
	require.True(t, MissingDocStated(answer+" That README is not present in this project.", "README", prov),
		"stating the absence is what the element asks for, and it is stated here")
}
