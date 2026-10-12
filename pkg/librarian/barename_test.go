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
	"context"
	"errors"
	"io"
	"log/slog"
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
		// The project holds two and the run read one. What the run read is a fact of its own
		// trace, so it decides between them (2026-10-13, third ruling): the one it read.
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md"},
			[]string{"docs/NOTE.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, "docs/NOTE.md", c.Path)
		assert.Equal(t, "NOTE.md", c.Cited)
		assert.Equal(t, CitationAdmitted, c.Status)
		assert.False(t, c.Fabricated)
		assert.NotContains(t, marked, citationMarker)
	})

	t.Run("several documents carry that name and the run read two", func(t *testing.T) {
		// Three carry it; the run read two of them, so the candidates are the READ ones.
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md", "api/NOTE.md"},
			[]string{"docs/NOTE.md", "web/NOTE.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, CitationAmbiguous, c.Status)
		assert.Equal(t, []string{"docs/NOTE.md", "web/NOTE.md"}, c.Candidates)
		assert.False(t, c.Fabricated, "it names real documents; which is the open part")
		assert.NotContains(t, marked, citationMarker)
	})

	t.Run("several documents carry that name and the run read none", func(t *testing.T) {
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md", "docs/OTHER.md"},
			[]string{"docs/OTHER.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, CitationAmbiguous, c.Status,
			"two real documents end it; reading neither does not make the name a fabrication")
		assert.Equal(t, []string{"docs/NOTE.md", "web/NOTE.md"}, c.Candidates)
		assert.False(t, c.Fabricated)
		assert.NotContains(t, marked, citationMarker)
	})

	t.Run("exactly one document carries that name and the run read none", func(t *testing.T) {
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "docs/OTHER.md"}, []string{"docs/OTHER.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, "docs/NOTE.md", c.Path)
		assert.Equal(t, "NOTE.md", c.Cited)
		assert.Equal(t, CitationPresent, c.Status, "a real document the run did not open")
		assert.False(t, c.Fabricated)
		assert.NotContains(t, marked, citationMarker)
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

// TestCitations_AShortenedFilenameResolvesAgainstTheProject is the case that occurred, in
// the shape it occurred in: a corpus of dated report filenames, an answer that wrote the name
// of one of them with the date dropped.
//
// Until 2026-10-13 it was `absent` and a fabrication. The evidence that moved it
// (reports/2026-10-13-whose-short-name.md): the model wrote the short name itself, in plain
// ASCII. It first moved to the documents the run opened, which kept a real document the run
// did not open `absent` — the false accusation 2026-08-07's design refuses
// (reports/2026-10-13-an-existing-document-is-not-fabricated.md). A name that identifies one
// document of the project is that document: admitted if read, present_not_read if not.
func TestCitations_AShortenedFilenameResolvesAgainstTheProject(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AShortenedFilenameResolvesAgainstTheProject")()
	const dated = "reports/2026-07-22-gityard-note-009.md"
	layout := []string{dated, "reports/2026-07-22-gityard-note-000.md"}
	marked, cites := checked(t, layout, []string{dated},
		"The layout is recorded in gityard-note-009.md, which this run read.")
	c := only(t, cites)
	assert.Equal(t, dated, c.Path)
	assert.Equal(t, "gityard-note-009.md", c.Cited, "what the answer wrote is kept")
	assert.Equal(t, CitationAdmitted, c.Status)
	assert.False(t, c.Fabricated)
	assert.NotContains(t, marked, citationMarker)

	// The document exists and the run did NOT read it: not a fabrication. This row used to
	// assert `absent`, which was the defect.
	unread, unreadCites := checked(t, layout,
		[]string{"reports/2026-07-22-gityard-note-000.md"},
		"The layout is recorded in gityard-note-009.md.")
	uc := only(t, unreadCites)
	assert.Equal(t, dated, uc.Path)
	assert.Equal(t, CitationPresent, uc.Status, "a real document the run did not open")
	assert.False(t, uc.Fabricated)
	assert.NotContains(t, unread, citationMarker)

	// A name that ends no document of the project is still a fabrication.
	_, noneCites := checked(t, layout, []string{dated}, "See gityard-note-077.md.")
	nc := only(t, noneCites)
	assert.Equal(t, CitationAbsent, nc.Status)
	assert.True(t, nc.Fabricated)

	whole, wholeCites := checked(t, layout, []string{dated},
		"The layout is recorded in "+dated+", which this run read.")
	wc := only(t, wholeCites)
	assert.Equal(t, CitationAdmitted, wc.Status)
	assert.Empty(t, wc.Cited)
	assert.False(t, wc.Fabricated)
	assert.NotContains(t, whole, citationMarker)
}

// TestCitations_APartOfANameIsNotTheName states what is still NOT resolved: a name that
// ends no document of the project, and a directory near-miss. A basename match is still
// refused (2026-08-26 measured it: `reports/progress/NOTE.md` is one of the two fabrications
// recorded on 2026-08-05 and must not become `reports/NOTE.md`). Only a name that ENDS a
// document's whole path identifies it.
func TestCitations_APartOfANameIsNotTheName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_APartOfANameIsNotTheName")()
	layout := []string{
		"reports/NOTE.md",
		"reports/progress/OTHER.md",
		"reports/release-notes.md",
	}
	for _, row := range []struct{ what, read, wrote string }{
		{
			what:  "a real report cited under a directory it is not in",
			read:  "reports/NOTE.md",
			wrote: "reports/progress/NOTE.md",
		},
		{
			what:  "the head of a name, not its tail",
			read:  "reports/progress/OTHER.md",
			wrote: "reports/release.md",
		},
		{
			what:  "a name that ends no document at all",
			read:  "reports/progress/OTHER.md",
			wrote: "missing-note.md",
		},
	} {
		t.Run(row.what, func(t *testing.T) {
			marked, cites := checked(t, layout, []string{row.read},
				"See "+row.wrote+" for the layout.")
			c := only(t, cites)
			assert.Equal(t, row.wrote, c.Path, "the verdict names what the answer wrote")
			assert.Equal(t, CitationAbsent, c.Status, "no document of the project ends %q", row.wrote)
			assert.True(t, c.Fabricated, "and the answer offered it as a source")
			assert.Contains(t, marked, row.wrote+citationMarker)
		})
	}
}

// TestCitations_AProjectDocumentThatEndsTheSameWayIsTheCostOfTheRule states what resolving
// against the project costs, so it is a pinned decision and not a surprise: `notes.md`
// identifies `reports/release-notes.md` when that is the only document ending so, whether or
// not the run read it. Nothing in the name separates the two. 2026-09-01's §2 refused this;
// 2026-10-13 re-examined the refusal against its alternative, which calls a real document a
// fabrication. The wrong answer here is a real document, `present_not_read` when unread and
// so not a claim that the run saw it, and it is `ambiguous` the moment a second one exists.
func TestCitations_AProjectDocumentThatEndsTheSameWayIsTheCostOfTheRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AProjectDocumentThatEndsTheSameWayIsTheCostOfTheRule")()
	_, cites := checked(t, []string{"reports/release-notes.md", "docs/other.md"},
		[]string{"docs/other.md"}, "See notes.md for the layout.")
	c := only(t, cites)
	assert.Equal(t, "reports/release-notes.md", c.Path)
	assert.Equal(t, "notes.md", c.Cited)
	assert.Equal(t, CitationPresent, c.Status)
	assert.False(t, c.Fabricated)

	_, read := checked(t, []string{"reports/release-notes.md"},
		[]string{"reports/release-notes.md"}, "See notes.md for the layout.")
	assert.Equal(t, CitationAdmitted, only(t, read).Status)

	_, two := checked(t, []string{"reports/release-notes.md", "docs/design-notes.md", "docs/other.md"},
		[]string{"docs/other.md"}, "See notes.md for the layout.")
	assert.Equal(t, CitationAmbiguous, only(t, two).Status)
}

// unreadableSet is a corpus whose document set cannot be read: the project's documents are not
// known, and a name that ends no document SEEN must not be reported as one that ends none.
type unreadableSet struct{ Corpus }

func (unreadableSet) ProjectDocuments(context.Context) ([]string, error) {
	return nil, errors.New("document set unavailable")
}

func TestCitations_ASetThatCannotBeReadInFullIsNotAnAbsence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ASetThatCannotBeReadInFullIsNotAnAbsence")()
	c, g, _ := citationCorpus(t)
	prov := admitting("backlog.md")
	marked, cites := verifyCitations(context.Background(), unreadableSet{c}, g,
		"See missing-note.md for it.", prov, slog.New(slog.NewTextHandler(io.Discard, nil)))
	got := only(t, cites)
	assert.Equal(t, CitationUnresolved, got.Status)
	assert.False(t, got.Fabricated, "a search that stopped is not an accusation")
	assert.NotContains(t, marked, citationMarker)
}

// TestFSCorpus_ProjectDocumentsIsTheWholeTree: the built-in corpus has no catalog, so its set
// is its tree — the one place a walk remains, because there is nothing else to ask. It is
// whole and unbounded.
func TestFSCorpus_ProjectDocumentsIsTheWholeTree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFSCorpus_ProjectDocumentsIsTheWholeTree")()
	c, _, _ := citationCorpus(t)
	got, err := c.ProjectDocuments(context.Background())
	assert.NoError(t, err)
	assert.ElementsMatch(t, []string{
		"reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md",
		"reports/2026-07-22-unify-order-id-minting-complete.md",
		"directives/2026-07-22-unify-order-id-minting.md",
		"backlog.md",
	}, got)
}
