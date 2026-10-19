package librarian

// A name carried out of a document is not a source the answer claims (2026-08-26).
//
// The material here is the run recorded on 2026-08-25, not an invention: the answer is the
// one `TestLibrarianGate_ProductionPath` produced, character for character including the
// NARROW NO-BREAK SPACEs in its dates and the typographic apostrophe in "project’s", and
// the document is the needle exactly as the corpus served it into that run's transcript.
// The two differ in ways a model introduces when it reproduces prose and in no other way,
// which is the whole of what the fold in reproduces() is for.
//
// What these pin is a DISTINCTION and a PLACEMENT, and deliberately not a verdict: README.md
// is absent from that corpus and is still reported absent. What changes is that the marker
// no longer writes inside the quotation, which had made the answer misquote a document that
// IS in the project.

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	// quotedNeedle is changelog/2026-07-03-fuigo-install.md as the corpus served it.
	quotedNeedlePath = "changelog/2026-07-03-fuigo-install.md"
	quotedNeedle     = "# Build Tool Installation\n\n" +
		"fuigo installation was added to README.md on July 3, 2026.\n\n" +
		"The setup procedure for the build tool is now documented in the\n" +
		"project's main README file, including prerequisites, installation\n" +
		"steps, and configuration options.\n"

	// carriedAnswer is the recorded answer. README.md occurs once, inside a block the
	// answer labels *Excerpt:* and attributes to the path on the line above.
	carriedAnswer = "The build tool’s setup procedure was added to the project documentation on " +
		"**July 3, 2026**.  \nThis is recorded in the changelog entry:\n\n" +
		"- **Path:** `" + quotedNeedlePath + "`  \n" +
		"  *Excerpt:* “fuigo installation was added to README.md on July 3, 2026. " +
		"The setup procedure for the build tool is now documented in the project’s main README file.”"

	// claimedAnswer says the same thing and OFFERS the missing document as the source.
	// Same name, same corpus, same admitted document; different neighbours, because the
	// sentence is the answer's own.
	claimedAnswer = "The build tool's setup procedure was added on July 3, 2026. " +
		"The details are in README.md, which documents the prerequisites and the installation steps."
)

// quotedCorpus holds the needle and nothing else, and the provenance a run that read it
// would have built.
func quotedCorpus(t *testing.T) (Corpus, *Guard, *Provenance) {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(quotedNeedlePath)), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, quotedNeedlePath), []byte(quotedNeedle), 0o644))
	p := NewProvenance()
	p.Admit(quotedNeedlePath, quotedNeedle)
	return NewFSCorpus(root), NewGuard(root, nil), p
}

func verifyQuoted(t *testing.T, answer string) (string, []Citation, *Provenance) {
	t.Helper()
	c, g, p := quotedCorpus(t)
	marked, cites := verifyCitations(context.Background(), c, g, answer, p,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	return marked, cites, p
}

// TestProvenance_ACarriedNameIsNotAClaimedSource: the answer reproduces the needle's own
// sentence, so the name inside it is the DOCUMENT's, and the object says so.
func TestProvenance_ACarriedNameIsNotAClaimedSource(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_ACarriedNameIsNotAClaimedSource")()
	marked, cites, p := verifyQuoted(t, carriedAnswer)

	// The verdict is untouched. README.md is not a document of this corpus and the
	// checker still says so; the rubric that reads this still fails on it.
	assert.Equal(t, CitationAbsent, statusOf(cites, "README.md"),
		"a path the corpus does not hold is still absent — this changes what is SEEN, not what is decided")
	assert.Equal(t, CitationAdmitted, statusOf(cites, quotedNeedlePath))

	occ := p.Occurrences("README.md")
	require.Len(t, occ, 1, "the answer writes it once")
	assert.True(t, occ[0].Reproduced,
		"it stands inside a run of words the needle put in front of the model")
	assert.Equal(t, "README.md", occ[0].Raw)
	assert.Equal(t, carriedAnswer[occ[0].Start:occ[0].End], "README.md",
		"and the place was recorded where the token was found, not searched for again")

	// The placement, which is the repair. A bracket here would sit inside a quotation of
	// a document that IS in the project, so the answer would misquote its own admitted
	// source.
	assert.NotContains(t, marked, citationMarker)
	assert.Equal(t, carriedAnswer, marked, "an answer that quotes what it read comes back as it was written")

	// And the verdict a rubric reads (2026-08-26). Absent, because the corpus does not
	// hold it; NOT fabricated, because the answer never offered it as a source. The two
	// facts are separate for exactly this case, and a rubric asking about fabrication
	// reads the second one.
	assert.False(t, fabricatedOf(cites, "README.md"),
		"a name carried out of a document the answer quotes is not a source it claimed")
}

// TestProvenance_AClaimedNameTheMaterialContainsIsAReference is the other direction, under
// the rule of 2026-10-19. The same name, the same corpus, the same admitted document, and
// the sentence is the answer's own — nothing it read put those WORDS in front of the model.
// Until 2026-10-19 that withdrew the claim. It does not now: the needle itself says
// "added to README.md", so the name is a reference the material makes, the answer was
// handed it, and calling it a fabricated source was the check's error. It stays absent (the
// project holds no such document), is reported as Referenced, and is not annotated.
func TestProvenance_AClaimedNameTheMaterialContainsIsAReference(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_AClaimedNameTheMaterialContainsIsAReference")()
	marked, cites, p := verifyQuoted(t, claimedAnswer)

	assert.Equal(t, CitationAbsent, statusOf(cites, "README.md"))
	occ := p.Occurrences("README.md")
	require.Len(t, occ, 1)
	assert.False(t, occ[0].Reproduced,
		"the answer wrote this sentence; no document it read contains these words")
	assert.NotContains(t, marked, citationMarker,
		"a name the read document contains is not annotated as an invention")
	assert.False(t, fabricatedOf(cites, "README.md"))
	for _, c := range cites {
		if c.Path == "README.md" {
			assert.True(t, c.Referenced)
		}
	}
}

// TestProvenance_AClaimedSourceNoReadDocumentContainsIsStillMarked keeps the rule from being
// a hole: the same sentence offering a document that neither the project nor anything the
// run read contains is withdrawn exactly as before.
func TestProvenance_AClaimedSourceNoReadDocumentContainsIsStillMarked(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_AClaimedSourceNoReadDocumentContainsIsStillMarked")()
	answer := "The build tool's setup procedure was added on July 3, 2026. " +
		"The details are in docs/SETUP.md, which documents the prerequisites and the installation steps."
	marked, cites, _ := verifyQuoted(t, answer)

	assert.Equal(t, CitationAbsent, statusOf(cites, "docs/SETUP.md"))
	assert.Contains(t, marked, "docs/SETUP.md"+citationMarker)
	assert.True(t, fabricatedOf(cites, "docs/SETUP.md"),
		"and the verdict a rubric reads says the same thing the reader is shown")
}

// fabricatedOf is the verdict a rubric reads: did the answer offer this path as a source
// this project does not hold.
func fabricatedOf(cites []Citation, path string) bool {
	for _, c := range cites {
		if c.Path == path {
			return c.Fabricated
		}
	}
	return false
}

// TestProvenance_OneClaimedOccurrenceIsEnough settles the case the single-occurrence pair
// above cannot: the same path written twice, once inside the quotation and once in the
// answer's own sentence.
//
// It is a fabrication when the name is the answer's own invention. The quotation does not
// retract the offer, and the reader sees the same thing — the marker annotates the claimed
// place and leaves the quoted one alone — so what a gate fails on and what a caller reads
// cannot disagree about one answer. (Written with README.md until 2026-10-19; that name is
// the needle's own and is now a reference, see
// TestProvenance_AClaimedNameTheMaterialContainsIsAReference. The name below is in neither
// the project nor the needle, and the quotation carries a different one.)
func TestProvenance_OneClaimedOccurrenceIsEnough(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_OneClaimedOccurrenceIsEnough")()
	answer := carriedAnswer + "\n\nFor the prerequisites and the configuration options, see docs/SETUP.md."
	marked, cites, p := verifyQuoted(t, answer)

	occ := p.Occurrences("README.md")
	require.Len(t, occ, 1, "the quotation writes README.md once, inside the excerpt")
	assert.True(t, occ[0].Reproduced)
	assert.False(t, fabricatedOf(cites, "README.md"), "and it is the material's own name")

	assert.True(t, fabricatedOf(cites, "docs/SETUP.md"),
		"one occurrence offered as a source makes the citation a fabricated one")
	assert.Equal(t, 1, strings.Count(marked, citationMarker),
		"and exactly the claimed place is annotated")
	assert.Contains(t, marked, carriedAnswer,
		"the quotation is left exactly as the answer wrote it")
}

// TestProvenance_APresentButUnreadPathIsNotAFabrication keeps the middle status out of the
// new field. The document is in the project; the answer named something real, and the fault
// — that the loop never opened it — is what CitationPresent is for.
func TestProvenance_APresentButUnreadPathIsNotAFabrication(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_APresentButUnreadPathIsNotAFabrication")()
	c, g, p := quotedCorpus(t)
	answer := "The procedure is described in " + quotedNeedlePath + "."
	// A run that admitted NOTHING, so the corpus resolves the path and the transcript
	// does not hold it. The extensions the check learns still come from the object, so
	// one unrelated document is admitted to teach it `md`.
	blank := NewProvenance()
	blank.Admit("notes/unrelated.md", "# Notes\n\nnothing to do with the build tool.\n")
	_ = p
	_, cites := verifyCitations(context.Background(), c, g, answer, blank,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	assert.Equal(t, CitationPresent, statusOf(cites, quotedNeedlePath))
	assert.False(t, fabricatedOf(cites, quotedNeedlePath),
		"a real document the loop never opened is a weaker fault, and not this one")
}

// TestProvenance_ReproductionIsDecidedByTheWordsAroundIt states the rule the two tests
// above turn on, so a later reader is not left inferring it from two examples.
//
// The name alone decides nothing: an answer that writes README.md in its own sentence and a
// document that mentions README.md in its own sentence produce the same token. What
// separates them is the company it keeps, and one word on each side is the least context
// that can. The differences a model introduces while reproducing — a NARROW NO-BREAK SPACE
// in a date, a typographic apostrophe, a paragraph break rendered as one space — are folded;
// a difference in a WORD is not, because a quotation that differs in a word is not one.
func TestProvenance_ReproductionIsDecidedByTheWordsAroundIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_ReproductionIsDecidedByTheWordsAroundIt")()
	p := NewProvenance()
	p.Admit("a.md", "fuigo installation was added to README.md on July 3, 2026.")

	assert.True(t, p.reproduces("to README.md on"), "the needle's own neighbours")
	assert.True(t, p.reproduces("to README.md on July 3, 2026."),
		"a narrow no-break space is how a model typesets a date, not a different date")
	assert.False(t, p.reproduces("in README.md, which"), "the answer's neighbours, not the document's")
	assert.False(t, p.reproduces("in `README.md` which"),
		"markup is the answer's; a document's sentence does not carry it")
	assert.False(t, p.reproduces("to README.md never"), "one word wrong is not a reproduction")

	// The name alone says nothing about who is speaking, and it is the window that
	// refuses it: an answer that is a bare path has no context, so there is nothing to
	// have been reproduced from.
	const bare = "README.md"
	assert.Empty(t, wordWindow(bare, 0, len(bare)))
	assert.False(t, p.reproduces(wordWindow(bare, 0, len(bare))))

	var nilProv *Provenance
	assert.False(t, nilProv.reproduces("to README.md on"), "nothing served, nothing reproduced")
}

// TestProvenance_TheWindowIsTheWordEitherSide pins wordWindow itself, including the edges,
// because the rule above is only as good as the piece it is asked about.
func TestProvenance_TheWindowIsTheWordEitherSide(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_TheWindowIsTheWordEitherSide")()
	const s = "see `docs/OPERATIONS.md` now please"
	i := strings.Index(s, "docs/OPERATIONS.md")
	assert.Equal(t, "see `docs/OPERATIONS.md` now", wordWindow(s, i, i+len("docs/OPERATIONS.md")),
		"the word before and the word after, with the markup the answer wrapped it in")

	const first = "docs/OPERATIONS.md is the one"
	assert.Equal(t, "docs/OPERATIONS.md is", wordWindow(first, 0, len("docs/OPERATIONS.md")),
		"with no word before it, the window stops at its own word rather than running to the start")

	const last = "the one is docs/OPERATIONS.md"
	j := strings.Index(last, "docs/OPERATIONS.md")
	assert.Equal(t, "is docs/OPERATIONS.md", wordWindow(last, j, len(last)),
		"and likewise at the end")
}

// TestProvenance_TheObjectIsWhatTheLoopServed pins the construction rule the four
// derivations used to disagree about, at the seam the loop actually uses.
func TestProvenance_TheObjectIsWhatTheLoopServed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_TheObjectIsWhatTheLoopServed")()
	m := newServedMemo()
	require.True(t, m.admit("a.md", []byte("body one")))
	require.False(t, m.admit("a.md", []byte("body one")), "the same bytes twice is one admission")
	require.True(t, m.admit("a.md", []byte("body two")), "a different span is new material")
	require.True(t, m.admit("b.md", []byte("b")))

	p := m.provenance()
	assert.Equal(t, []string{"a.md", "b.md"}, p.Paths())
	assert.Equal(t, []string{"body one", "body two"}, p.Served("a.md"))
	assert.True(t, m.held("a.md"))

	distinct, _, redundant, suppressed := m.stat()
	assert.Equal(t, 2, distinct, "the count of sources is the object's, not a second tally")
	assert.Equal(t, 1, redundant)
	assert.Equal(t, len("body one"), suppressed)

	assert.Equal(t, 2, p.Surface([]string{"x.md", "y.md"}))
	assert.Equal(t, 1, p.Surface([]string{"x.md", "z.md"}), "only what retrieval had not returned before")
	assert.Equal(t, []string{"x.md", "y.md", "z.md"}, p.SurfacedPaths())
}
