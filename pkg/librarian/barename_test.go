package librarian

// A name written without its directory, and a name written without its date.
//
// # What these are for
//
// An answer may cite `thicket-note-009.md` where the corpus holds
// `reports/2026-07-22-thicket-note-009.md`, a document the same answer read. That looks like
// "the answer wrote the basename and the exact match refused it", and the repair that
// suggests itself is a basename match.
//
// It is not one: that corpus's basenames carry the date, so what the answer wrote
// is not a basename of anything there, and a basename rule does not resolve it (see
// libbench.TestTheSameDayCorpusHoldsNoDocumentOfThatName). There are two separate
// questions here, and these pin both:
//
//   - What a BARE FILENAME does — one match, several, none.
//   - What a SHORTENED filename does.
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
		// The project holds two and the run read one. A name that stands at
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

// TestCitations_AShortenedFilenameResolvesAgainstWhatWasServed covers a shortened name:
// a corpus of dated report filenames, and an answer that read one of
// them and wrote its name with the date dropped.
//
// A short name is judged against the documents served to that answer, not against the whole
// project: the model writes the short name itself, in plain ASCII, about what it was
// served, and the extraction reports it faithfully. Exactly one served document ends
// with the name, so the name is that document.
func TestCitations_AShortenedFilenameResolvesAgainstWhatWasServed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AShortenedFilenameResolvesAgainstWhatWasServed")()
	const dated = "reports/2026-07-22-sample-00079.md"
	marked, cites := checked(t,
		[]string{dated, "reports/2026-07-22-sample-00075.md"},
		[]string{dated},
		"The layout is recorded in thicket-note-009.md, which this run read.")
	c := only(t, cites)
	assert.Equal(t, dated, c.Path, "the document the run read that the name ends")
	assert.Equal(t, "thicket-note-009.md", c.Cited, "and what the answer wrote")
	assert.Equal(t, CitationAdmitted, c.Status)
	assert.False(t, c.Fabricated)
	assert.NotContains(t, marked, citationMarker)

	// The same name where the run did NOT read that document: the corpus holds it, the
	// served set does not, and the name stays absent. This is the line the rule draws.
	unread, unreadCites := checked(t,
		[]string{dated, "reports/2026-07-22-sample-00075.md"},
		[]string{"reports/2026-07-22-sample-00075.md"},
		"The layout is recorded in thicket-note-009.md.")
	uc := only(t, unreadCites)
	assert.Equal(t, CitationAbsent, uc.Status, "the corpus is not searched by suffix")
	assert.True(t, uc.Fabricated)
	assert.Contains(t, unread, "thicket-note-009.md"+citationMarker)

	// The same answer written with the document's actual name is untouched.
	whole, wholeCites := checked(t,
		[]string{dated, "reports/2026-07-22-sample-00075.md"},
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
//   - The directory near-miss is absorbed by a BASENAME match — which is refused because
//     this row names no document.
//   - The shortening is absorbed by a TAIL match. That match is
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
// that ends it. Nothing in the name separates the two. Resolving against the WHOLE corpus
// is refused, because there the run's having opened nothing makes it a guess; here the
// document is one the answer was given, and a name that ends it is, of the candidates there
// are, the likeliest meant.
func TestCitations_AServedDocumentThatEndsTheSameWayIsTheCostOfTheRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AServedDocumentThatEndsTheSameWayIsTheCostOfTheRule")()
	_, cites := checked(t, []string{"reports/release-notes.md"},
		[]string{"reports/release-notes.md"}, "See notes.md for the layout.")
	c := only(t, cites)
	assert.Equal(t, "reports/release-notes.md", c.Path)
	assert.Equal(t, CitationAdmitted, c.Status)
}
