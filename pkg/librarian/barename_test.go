package librarian

// A name written without its directory, and a name written without its date (2026-09-01).
//
// # What these are for
//
// `TestLibrarianGate_TemporalSameDay` failed a live answer that was correct on every rubric
// element, on one citation — `gityard-note-009.md` marked `absent`, while
// `reports/2026-07-22-gityard-note-009.md` is a document that corpus holds and that the same
// answer read. Read from the gate output alone that is "the answer wrote the basename and
// the exact match refused it", and the repair that follows is a basename match.
//
// The count says otherwise: that corpus's basenames carry the date, so what the answer wrote
// is not a basename of anything there, and a basename rule would not have resolved it (see
// libbench.TestTheSameDayCorpusHoldsNoDocumentOfThatName). Two separate questions came out
// of that, and these pin both:
//
//   - What a BARE FILENAME does — one match, several, none — which is a case the check has
//     always had and which nothing stated in one place.
//   - What a SHORTENED filename does, which is the case that actually occurred.
//
// Both are decided the same way and by the same rule, stated at corpusPath: a written path
// names the document standing at exactly that path, and no other. These are hermetic — no
// model, no network, no live gate — and they run against a stated project layout rather than
// an inherited one.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

// TestCitations_TheThreeBareFilenameCases is the whole of what a filename written without
// its directory does, in one place.
//
// A bare filename is not a special form: it is a path with one segment, and the check
// resolves it the way it resolves every other. So the three cases fall out of the exact
// match rather than out of a rule about basenames — which is why the middle one is `absent`
// and not "ambiguous", and why the first one is `admitted` without anything having chosen
// between candidates.
func TestCitations_TheThreeBareFilenameCases(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_TheThreeBareFilenameCases")()
	const answer = "The procedure is in NOTE.md here."

	t.Run("one document stands at that path", func(t *testing.T) {
		marked, cites := checked(t,
			[]string{"NOTE.md", "reports/2026-07-22-NOTE.md"},
			[]string{"NOTE.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, "NOTE.md", c.Path)
		assert.Equal(t, CitationAdmitted, c.Status,
			"a document stands at exactly that path and this run read it")
		assert.False(t, c.Fabricated)
		assert.NotContains(t, marked, citationMarker,
			"and the reader's citation is left as the answer wrote it")
	})

	t.Run("several documents carry that name and the run read one", func(t *testing.T) {
		// The project holds two and the run read one. Since 2026-10-13 a name that stands at
		// no path is resolved against what THIS answer was served, so the one it read is
		// the one it names. The corpus is not consulted by suffix: web/NOTE.md is a
		// document the run never opened and takes no part in the verdict.
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md"},
			[]string{"docs/NOTE.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, "docs/NOTE.md", c.Path, "the one served document that ends the name")
		assert.Equal(t, "NOTE.md", c.Cited, "and what the answer wrote is kept")
		assert.Equal(t, CitationAdmitted, c.Status)
		assert.False(t, c.Fabricated)
		assert.NotContains(t, marked, citationMarker)
	})

	t.Run("several documents carry that name and the run read two", func(t *testing.T) {
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md"},
			[]string{"docs/NOTE.md", "web/NOTE.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, CitationAmbiguous, c.Status)
		assert.Equal(t, []string{"docs/NOTE.md", "web/NOTE.md"}, c.Candidates)
		assert.False(t, c.Fabricated, "it names documents the run read; which is the open part")
		assert.NotContains(t, marked, citationMarker)
	})

	t.Run("several documents carry that name and the run read none", func(t *testing.T) {
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md", "docs/OTHER.md"},
			[]string{"docs/OTHER.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, CitationAbsent, c.Status,
			"the corpus holds two that end it, and the corpus is not what a name is resolved against")
		assert.True(t, c.Fabricated)
		assert.Contains(t, marked, "NOTE.md"+citationMarker)
	})

	t.Run("nothing carries that name at all", func(t *testing.T) {
		marked, cites := checked(t,
			[]string{"docs/OTHER.md"}, []string{"docs/OTHER.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, CitationAbsent, c.Status)
		assert.True(t, c.Fabricated)
		assert.Contains(t, marked, "NOTE.md"+citationMarker)
	})
}

// TestCitations_AShortenedFilenameResolvesAgainstWhatWasServed is the case that occurred, in
// the shape it occurred in: a corpus of dated report filenames, an answer that read one of
// them and wrote its name with the date dropped.
//
// Until 2026-10-13 it was `absent` and a fabrication. The evidence that moved it
// (reports/2026-10-13-whose-short-name.md): the model wrote the short name itself, in plain
// ASCII, and the extraction reported it faithfully — so the check was right about what was
// written and wrong to judge it against the project. It is judged against the documents
// served to that answer: exactly one ends with the name, so the name is that document.
func TestCitations_AShortenedFilenameResolvesAgainstWhatWasServed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AShortenedFilenameResolvesAgainstWhatWasServed")()
	const dated = "reports/2026-07-22-gityard-note-009.md"
	marked, cites := checked(t,
		[]string{dated, "reports/2026-07-22-gityard-note-000.md"},
		[]string{dated},
		"The layout is recorded in gityard-note-009.md, which this run read.")
	c := only(t, cites)
	assert.Equal(t, dated, c.Path, "the document the run read that the name ends")
	assert.Equal(t, "gityard-note-009.md", c.Cited, "and what the answer wrote")
	assert.Equal(t, CitationAdmitted, c.Status)
	assert.False(t, c.Fabricated)
	assert.NotContains(t, marked, citationMarker)

	// The same name where the run did NOT read that document: the corpus holds it, the
	// served set does not, and the name stays absent. This is the line §4 draws.
	unread, unreadCites := checked(t,
		[]string{dated, "reports/2026-07-22-gityard-note-000.md"},
		[]string{"reports/2026-07-22-gityard-note-000.md"},
		"The layout is recorded in gityard-note-009.md.")
	uc := only(t, unreadCites)
	assert.Equal(t, CitationAbsent, uc.Status, "the corpus is not searched by suffix")
	assert.True(t, uc.Fabricated)
	assert.Contains(t, unread, "gityard-note-009.md"+citationMarker)

	// The same answer written with the document's actual name is untouched.
	whole, wholeCites := checked(t,
		[]string{dated, "reports/2026-07-22-gityard-note-000.md"},
		[]string{dated},
		"The layout is recorded in "+dated+", which this run read.")
	wc := only(t, wholeCites)
	assert.Equal(t, CitationAdmitted, wc.Status)
	assert.Empty(t, wc.Cited)
	assert.False(t, wc.Fabricated)
	assert.NotContains(t, whole, citationMarker)
}

// TestCitations_APartOfANameIsNotTheName states the two widenings this case invites and
// what each one costs, in one place, so the decision at corpusPath is checkable rather than
// argued.
//
// Each row is a written name that stands in some part-of relation to a document the run
// read, and each is `absent`. The rows differ in WHICH widening would absorb them, and that
// is the point: there is no single rule to reject, there are two, and they fail for
// different reasons.
//
//   - The directory near-miss is absorbed by a BASENAME match — which is the repair the
//     2026-09-01 gate output invites, and which 2026-08-26 measured and refused because this
//     row is one of the two fabrications recorded on 2026-08-05.
//   - The shortening is absorbed by a TAIL match. Since 2026-10-13 that match exists and is
//     bounded to the documents served to the answer, so the rows below are read-or-not:
//     the corpus is never searched by tail, and `reports/progress/NOTE.md` is still not
//     `reports/NOTE.md`.
//   - The shared tail is a DIFFERENT document that a tail match swallows when the run read
//     it. That cost is stated in the last test of this file rather than hidden.
//
// Each row is a name the SERVED set does not end, which is what keeps it absent.
func TestCitations_APartOfANameIsNotTheName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_APartOfANameIsNotTheName")()
	layout := []string{
		"reports/2026-07-22-NOTE.md",
		"reports/NOTE.md",
		"reports/progress/OTHER.md",
		"reports/release-notes.md",
	}
	for _, row := range []struct{ what, read, wrote string }{
		{
			what:  "a name shortened past its date prefix, the document not read",
			read:  "reports/progress/OTHER.md",
			wrote: "NOTE.md",
		},
		{
			what:  "a real report cited under a directory it is not in",
			read:  "reports/NOTE.md",
			wrote: "reports/progress/NOTE.md",
		},
		{
			what:  "a different document that ends the same way, not read",
			read:  "reports/progress/OTHER.md",
			wrote: "notes.md",
		},
	} {
		t.Run(row.what, func(t *testing.T) {
			marked, cites := checked(t, layout, []string{row.read},
				"See "+row.wrote+" for the layout.")
			c := only(t, cites)
			assert.Equal(t, row.wrote, c.Path, "the verdict names what the answer wrote")
			assert.Equal(t, CitationAbsent, c.Status,
				"no document stands at %q; the run read %q", row.wrote, row.read)
			assert.True(t, c.Fabricated, "and the answer offered it as a source")
			assert.Contains(t, marked, row.wrote+citationMarker)
		})
	}
}

// TestCitations_AServedDocumentThatEndsTheSameWayIsTheCostOfTheRule states what resolving
// against the served set costs, so it is a pinned decision and not a surprise: `notes.md`
// resolves to `reports/release-notes.md` when the run read that document and read no other
// that ends it. Nothing in the name separates the two. The refusal in 2026-09-01's §2 was
// of this against the WHOLE corpus, where the run's having opened nothing makes it a guess;
// here the document is one the answer was given, and a name that ends it is, of the
// candidates there are, the likeliest meant.
func TestCitations_AServedDocumentThatEndsTheSameWayIsTheCostOfTheRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AServedDocumentThatEndsTheSameWayIsTheCostOfTheRule")()
	_, cites := checked(t, []string{"reports/release-notes.md"},
		[]string{"reports/release-notes.md"}, "See notes.md for the layout.")
	c := only(t, cites)
	assert.Equal(t, "reports/release-notes.md", c.Path)
	assert.Equal(t, CitationAdmitted, c.Status)
}
