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

	t.Run("several documents carry that name and none stands there", func(t *testing.T) {
		// The project holds two, the run read one of them, and the answer still named
		// no path this project has. Resolving to the one that was read is refused:
		// it would make a name the check CANNOT place
		// into a citation of a document the run happens to have opened.
		marked, cites := checked(t,
			[]string{"docs/NOTE.md", "web/NOTE.md"},
			[]string{"docs/NOTE.md"}, answer)
		c := only(t, cites)
		assert.Equal(t, CitationAbsent, c.Status, "no document stands at NOTE.md")
		assert.True(t, c.Fabricated, "and the answer offered it as a source in its own voice")
		assert.Contains(t, marked, "NOTE.md"+citationMarker, "so the reader is told")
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

// TestCitations_AShortenedFilenameIsNotTheDocumentItShortens covers a shortened name:
// a corpus of dated report filenames, and an answer that read one of
// them and wrote its name with the date dropped.
//
// It is `absent` and it is a fabrication, and that is the decision rather than an oversight.
// The answer constructed a filename it never saw out of one it did; nothing stands where it
// pointed, and a reader following the citation finds nothing — which is what the mark says.
// Resolving it needs a rule matching part of a filename against part of another, and the
// second half below is what such a rule costs.
func TestCitations_AShortenedFilenameIsNotTheDocumentItShortens(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AShortenedFilenameIsNotTheDocumentItShortens")()
	const dated = "reports/2026-07-22-sample-00079.md"
	marked, cites := checked(t,
		[]string{dated, "reports/2026-07-22-sample-00075.md"},
		[]string{dated},
		"The layout is recorded in thicket-note-009.md, which this run read.")
	c := only(t, cites)
	assert.Equal(t, "thicket-note-009.md", c.Path,
		"the verdict names what the answer wrote; nothing guessed at what it meant")
	assert.Equal(t, CitationAbsent, c.Status,
		"no document stands at that path — the corpus's basenames carry the date")
	assert.True(t, c.Fabricated,
		"and the answer offered it as a source in its own voice")
	assert.Contains(t, marked, "thicket-note-009.md"+citationMarker)

	// The same answer written with the document's actual name is untouched, which is
	// what keeps the above from being satisfied by a check that marks everything.
	whole, wholeCites := checked(t,
		[]string{dated, "reports/2026-07-22-sample-00075.md"},
		[]string{dated},
		"The layout is recorded in "+dated+", which this run read.")
	wc := only(t, wholeCites)
	assert.Equal(t, CitationAdmitted, wc.Status)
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
//   - The shortening is absorbed by a TAIL-OF-BASENAME match, which the near-miss survives.
//     It is refused for its own reason: the only shape it has is "shorter than a served
//     document's basename, matching its end at a hyphen", which is a rule about
//     `YYYY-MM-DD-slug.md` — a convention of some projects' reports, not a property of
//     corpora — and the third row is what it costs anywhere else.
//   - The shared tail is a DIFFERENT document that the same tail rule would swallow.
//
// Each row fails under the widening that absorbs it.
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
			what:  "a name shortened past its date prefix",
			read:  "reports/2026-07-22-NOTE.md",
			wrote: "NOTE.md",
		},
		{
			what:  "a real report cited under a directory it is not in",
			read:  "reports/NOTE.md",
			wrote: "reports/progress/NOTE.md",
		},
		{
			what:  "a different document that ends the same way",
			read:  "reports/release-notes.md",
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
