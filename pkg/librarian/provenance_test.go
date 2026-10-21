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
// What these pin is a DISTINCTION, and deliberately not a verdict: whether a place stands
// inside a quotation is the object's fact (Carried). Nothing decides from it whether a name is a
// citation; the benchmark's `absence_stated` element reads it.

import (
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

// quotedProvenance is the provenance a run that read the needle would have built.
func quotedProvenance() *Provenance {
	p := NewProvenance()
	p.Admit(quotedNeedlePath, quotedNeedle)
	return p
}

// placeOf is where tok first stands in an answer, as a byte range.
func placeOf(t *testing.T, answer, tok string) (int, int) {
	t.Helper()
	i := strings.Index(answer, tok)
	require.GreaterOrEqual(t, i, 0, "the fixture must contain %q", tok)
	return i, i + len(tok)
}

// TestProvenance_ACarriedNameIsCarried: the answer reproduces the needle's own sentence, so the
// name stands inside material the answer took from a document it read.
func TestProvenance_ACarriedNameIsCarried(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_ACarriedNameIsCarried")()
	p := quotedProvenance()
	lo, hi := placeOf(t, carriedAnswer, "README.md")
	assert.True(t, p.Carried(carriedAnswer, lo, hi),
		"it stands inside a run of words the needle put in front of the model")
}

// TestProvenance_AClaimedNameIsNotCarried is the other direction: the same name, the same
// admitted document, and the sentence is the answer's own - nothing it read put those WORDS in
// front of the model.
func TestProvenance_AClaimedNameIsNotCarried(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_AClaimedNameIsNotCarried")()
	p := quotedProvenance()
	lo, hi := placeOf(t, claimedAnswer, "README.md")
	assert.False(t, p.Carried(claimedAnswer, lo, hi),
		"the answer wrote this sentence; no document it read contains these words")
}

// TestProvenance_EveryPlaceIsAskedOnItsOwn: the same name written twice, once inside the
// quotation and once in the answer's own sentence, is asked about at each place.
func TestProvenance_EveryPlaceIsAskedOnItsOwn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_EveryPlaceIsAskedOnItsOwn")()
	answer := carriedAnswer + "\n\nFor the prerequisites and the configuration options, see README.md."
	p := quotedProvenance()
	lo, hi := placeOf(t, answer, "README.md")
	assert.True(t, p.Carried(answer, lo, hi))
	last := strings.LastIndex(answer, "README.md")
	assert.False(t, p.Carried(answer, last, last+len("README.md")))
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
