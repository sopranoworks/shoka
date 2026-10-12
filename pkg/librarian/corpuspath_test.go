package librarian

// What a written path names, and what the check says when it cannot place one (2026-08-26).
//
// # What these establish
//
// The citation check compared a token as a STRING, and a path is not a string. Nothing
// normalised it: no leading separator removed, no `./` collapsed, no case folded. The
// corpus half meanwhile reached the store through Guard.Resolve -> relWithin, which is
// filepath.Join followed by filepath.Rel, and filepath.Join CLEANS. So the two halves of
// one check disagreed about what a path is, and it failed in both directions:
//
//   - `/docs/OPERATIONS.md` — the fabrication three runs of the 2026-08-05 study produced,
//     spelled with a leading separator — was refused by the extraction outright. No
//     citation, no Fabricated verdict, no marker. One separator and the check did not run.
//   - `./README.md`, on a document the run had just read, came back `present_not_read` —
//     "the path is real; the implied I-read-this is not" — of a document it had read.
//
// corpusPath is the one definition of which document a written path names, and Admit,
// Holds and extractCitedPaths all read it. These pin the rule and every case around it,
// hermetically: no model, no network, no live gate.
//
// # What they deliberately pin as UNCHANGED
//
// That the match stays exact. A basename match would make TheDirectoryNearMiss below
// report `admitted`, and that near-miss is one of the two fabrications this whole check
// exists to catch. See TheMatchIsExactAndNotByBasename.

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// layoutCorpus builds a corpus holding exactly these documents, so a test can state the
// SHAPE of a project rather than inherit one. It writes citationBody, so a path admitted
// through `admitting` carries the text this corpus would have served for it.
func layoutCorpus(t *testing.T, paths ...string) (Corpus, *Guard) {
	t.Helper()
	root := t.TempDir()
	for _, p := range paths {
		require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, p), []byte(citationBody(p)), 0o644))
	}
	return NewFSCorpus(root), NewGuard(root, nil)
}

// checked is one answer put through the real check against a stated project layout: the
// marked answer and the verdicts, exactly as a caller receives them.
func checked(t *testing.T, layout, read []string, answer string) (string, []Citation) {
	t.Helper()
	c, g := layoutCorpus(t, layout...)
	return verifyCitations(context.Background(), c, g, answer,
		admitting(read...), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// only asserts the check produced exactly one verdict and returns it. Every case below
// cites one path, so a second verdict is the extraction having found something the test
// did not intend and the assertions would then be reading the wrong one.
func only(t *testing.T, cites []Citation) Citation {
	t.Helper()
	require.Len(t, cites, 1, "expected exactly one cited path, got %s", CitationSummary(cites))
	return cites[0]
}

// TestCorpusPath_TheRule states what corpusPath folds and what it refuses to.
//
// Each "not folded" row is there for one reason: folding it would name a DIFFERENT
// document, which is the one thing this must never do.
func TestCorpusPath_TheRule(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCorpusPath_TheRule")()
	for _, c := range []struct{ wrote, names, why string }{
		{"README.md", "README.md", "the ordinary spelling is untouched"},
		{"/README.md", "README.md", "a project path carries no leading separator"},
		{"./README.md", "README.md", "a relative marker names the same document"},
		{"docs/./README.md", "docs/README.md", "and so does an interior one"},
		{"docs/../README.md", "README.md", "which is what relWithin resolves it to on the corpus side"},
		{"//README.md", "README.md", "total, though the extraction refuses this token before it arrives"},
	} {
		assert.Equal(t, c.names, corpusPath(c.wrote), "%s: %s", c.wrote, c.why)
	}

	// NOT folded. Each would name another document.
	assert.NotEqual(t, "README.md", corpusPath("readme.md"),
		"case is a document's identity: a store may hold both")
	assert.NotEqual(t, "docs/README.md", corpusPath(`docs\README.md`),
		`a backslash is not a separator here; making it one would make "and\or" path-shaped`)
	assert.Equal(t, "../other/x.md", corpusPath("../other/x.md"),
		"a traversal is left as written; the extraction refuses it and the guard refuses it")
	assert.Equal(t, "", corpusPath(""), "and nothing names nothing")
}

// TestCitations_TheMatchIsExactAndNotByBasename is the pin that forecloses the fix that
// looks obvious and is wrong.
//
// A project can hold docs/README.md and web/README.md, and an answer that writes README.md
// has named neither. The tempting repair is to match by basename and call it admitted.
// That would report `reports/progress/<slug>.md` — the second of the two 2026-08-05
// fabrications, a real report under the wrong directory — as a citation of a document the
// run read, which is the fabrication this check exists to catch.
//
// So the match is exact, at every layer: Provenance.Holds is a map lookup, Guard.Resolve is
// relWithin, and the corpus read is os.ReadFile. If this test ever fails because a basename
// match was added, the basename match is the defect.
func TestCitations_TheMatchIsExactAndNotByBasename(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_TheMatchIsExactAndNotByBasename")()
	_, cites := checked(t,
		[]string{"reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md"},
		[]string{"reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md"},
		"See reports/progress/2026-06-12-b60-remove-dead-sse-leftovers-complete.md for details.")
	c := only(t, cites)
	assert.Equal(t, CitationAbsent, c.Status, "the report exists under reports/, not reports/progress/")
	assert.True(t, c.Fabricated, "and the answer offered that path as its source")
}

// TestCitations_ALeadingSeparatorNoLongerHidesAFabrication is the one with teeth.
//
// `extractCitedPaths` refused any token beginning with "/", on the grounds that an absolute
// path cannot resolve in a corpus. A project path carries no leading separator, so
// `/docs/OPERATIONS.md` is not an absolute path in a corpus — it is how a model spells a
// file — and refusing the token did not report it as unresolvable, it kept it out of the
// check. The recorded fabrication went out unmarked, with `citations` empty and nothing for
// a caller branching on `fabricated` to read.
//
// Both spellings now reach the same verdict, and the marker lands after the path AS THE
// ANSWER WROTE IT — the separator included, because the prose keeps the model's spelling.
func TestCitations_ALeadingSeparatorNoLongerHidesAFabrication(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ALeadingSeparatorNoLongerHidesAFabrication")()
	const layout = "backlog.md"
	slashed, cites := checked(t, []string{layout}, []string{layout},
		"The verbatim HTTP debug output is described in /docs/OPERATIONS.md, which covers it.")
	c := only(t, cites)
	assert.Equal(t, "docs/OPERATIONS.md", c.Path, "the verdict names the document, not the spelling")
	assert.Equal(t, CitationAbsent, c.Status)
	assert.True(t, c.Fabricated)
	assert.Equal(t,
		"The verbatim HTTP debug output is described in /docs/OPERATIONS.md"+citationMarker+", which covers it.",
		slashed, "marked where the reader sees it, with the separator the answer wrote")

	plain, plainCites := checked(t, []string{layout}, []string{layout},
		"The verbatim HTTP debug output is described in docs/OPERATIONS.md, which covers it.")
	pc := only(t, plainCites)
	assert.Equal(t, c.Path, pc.Path, "one document, however it was spelled")
	assert.Equal(t, c.Status, pc.Status)
	assert.Equal(t, c.Fabricated, pc.Fabricated)
	assert.Contains(t, plain, citationMarker)
}

// TestCitations_ARelativeMarkerIsNotAnUnreadDocument is the same fault the other way.
//
// `./README.md` missed Provenance.Holds, whose keys are the raw strings the read tool was
// asked for — but Guard.Resolve and the corpus read both go through filepath.Join, which
// cleans, so the document WAS found. The verdict that came out was `present_not_read`: "the
// path is real; the implied I-read-this is not", said of a document the run had just read.
func TestCitations_ARelativeMarkerIsNotAnUnreadDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ARelativeMarkerIsNotAnUnreadDocument")()
	for _, wrote := range []string{"./README.md", "/README.md", "README.md"} {
		_, cites := checked(t, []string{"README.md"}, []string{"README.md"},
			"The procedure is in "+wrote+" here.")
		c := only(t, cites)
		assert.Equal(t, CitationAdmitted, c.Status, "%s: the run read this document", wrote)
		assert.False(t, c.Fabricated, "%s", wrote)
		assert.Equal(t, "README.md", c.Path, "%s", wrote)
	}
}

// TestProvenance_ADocumentIsTheSameDocumentHoweverItWasAskedFor pins the other half of the
// one definition: the READ tool admits the path the MODEL asked for, so the folding has to
// happen where the document is keyed, not only where the citation is looked up.
func TestProvenance_ADocumentIsTheSameDocumentHoweverItWasAskedFor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProvenance_ADocumentIsTheSameDocumentHoweverItWasAskedFor")()
	p := NewProvenance()
	require.True(t, p.Admit("./docs/x.md", "body"), "first admission")
	assert.False(t, p.Admit("docs/x.md", "body"),
		"the same bytes of the same document, spelled differently, is not a second admission")

	assert.True(t, p.Holds("docs/x.md"))
	assert.True(t, p.Holds("./docs/x.md"))
	assert.True(t, p.Holds("/docs/x.md"))
	assert.Equal(t, []string{"docs/x.md"}, p.Paths(),
		"and the source a caller is shown is the document, not the spelling that reached it")
	assert.Equal(t, []string{"body"}, p.Served("/docs/x.md"),
		"what it served is reachable by any spelling of it")
}

// TestCitations_ANameThatFitsSeveralResolvesToNone is §1 of the directive, measured.
//
// A project holding docs/README.md and web/README.md, and an answer that writes README.md:
// there is no document AT that path. With neither read it is `absent`. Since 2026-10-13 it
// is resolved against what the run was served: with one read it is that one, with both read
// it is `ambiguous` and names both sorted, so there is still no first-match, no last-match
// and NO ITERATION ORDER for the verdict to depend on.
func TestCitations_ANameThatFitsSeveralResolvesToNone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ANameThatFitsSeveralResolvesToNone")()
	layout := []string{"docs/README.md", "web/README.md"}
	const answer = "The procedure is in README.md here."

	noneRead, a := checked(t, layout, []string{"docs/OTHER.md"}, answer)
	oneRead, b := checked(t, layout, []string{"docs/README.md"}, answer)
	bothRead, c := checked(t, layout, []string{"docs/README.md", "web/README.md"}, answer)

	ca, cb, cc := only(t, a), only(t, b), only(t, c)
	assert.Equal(t, CitationAbsent, ca.Status, "this project holds no document at README.md")
	assert.True(t, ca.Fabricated, "and the answer offered it as a source in its own voice")
	assert.Contains(t, noneRead, "README.md"+citationMarker)

	assert.Equal(t, CitationAdmitted, cb.Status, "one served document ends the name")
	assert.Equal(t, "docs/README.md", cb.Path)
	assert.NotContains(t, oneRead, citationMarker)

	assert.Equal(t, CitationAmbiguous, cc.Status, "two served documents end it")
	assert.Equal(t, []string{"docs/README.md", "web/README.md"}, cc.Candidates)
	assert.False(t, cc.Fabricated)
	assert.NotContains(t, bothRead, citationMarker)
}

// TestCitations_TheCheckDoesNotFailOpenOnAName is §1a, and it does not say what §1a
// predicted.
//
// §1a expects two same-named documents to ABSORB a reference to a third one outside the
// project, and a unique basename to catch it. Measured, the opposite holds, because the
// match is exact and a basename is never consulted: the two-same-named layout CATCHES the
// reference, and the layout that lets it through is the one with a document sitting at
// exactly the path the answer wrote.
//
// Both halves are quoted here because that residue is real and is not fixable by looking
// harder at the answer: when a token resolves exactly and the model meant another document
// of the same name elsewhere, nothing in the answer settles it. What §1a requires is that
// the check never report a name it CANNOT resolve as a citation of a document the run read,
// and the first half is that requirement.
func TestCitations_TheCheckDoesNotFailOpenOnAName(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_TheCheckDoesNotFailOpenOnAName")()
	const answer = "The procedure is in README.md here."

	// The name fits two documents the project holds and the run read neither.
	marked, cites := checked(t, []string{"docs/README.md", "web/README.md", "docs/OTHER.md"}, []string{"docs/OTHER.md"}, answer)
	c := only(t, cites)
	assert.Equal(t, CitationAbsent, c.Status, "no document stands at the path the answer wrote")
	assert.True(t, c.Fabricated)
	assert.Contains(t, marked, citationMarker, "and the reader is told")

	// The same answer where a document DOES stand at that path, and the run read it.
	absorbed, aCites := checked(t, []string{"README.md"}, []string{"README.md"}, answer)
	ac := only(t, aCites)
	assert.Equal(t, CitationAdmitted, ac.Status,
		"the name resolves, exactly, to a document this run read — which is all the check can know")
	assert.False(t, ac.Fabricated)
	assert.NotContains(t, absorbed, citationMarker)
}

// TestCitations_AUrlIsNotACitation pins why "//" is still refused while a leading separator
// is not.
//
// pathRune excludes ":", so a URL arrives at the extraction already split at the scheme's
// colon — "//example.com/docs/OPERATIONS.md". Collapsing that separator would make an
// external link into a citation of a document this project does not hold, and bracket a
// correct sentence as an invention. The cost is asymmetric and this is the expensive side.
func TestCitations_AUrlIsNotACitation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_AUrlIsNotACitation")()
	marked, cites := checked(t, []string{"backlog.md"}, []string{"backlog.md"},
		"See https://example.com/docs/OPERATIONS.md for details.")
	assert.Empty(t, cites, "an external link is not a document here, and not a fabrication either")
	assert.NotContains(t, marked, citationMarker)
}

// TestCitations_CaseIsPartOfADocumentsIdentity. A store may hold both spellings, so folding
// case would let a citation of one pass as a citation of the other.
func TestCitations_CaseIsPartOfADocumentsIdentity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_CaseIsPartOfADocumentsIdentity")()
	_, cites := checked(t, []string{"README.md"}, []string{"README.md"},
		"See readme.md for details.")
	c := only(t, cites)
	assert.Equal(t, CitationAbsent, c.Status, "readme.md is not README.md")
	assert.True(t, c.Fabricated)
}

// TestCitations_ANameThatFitsNothing confirms the unchanged case: no document, no
// near-miss, nothing read that mentions it.
func TestCitations_ANameThatFitsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ANameThatFitsNothing")()
	marked, cites := checked(t, []string{"docs/README.md"}, []string{"docs/README.md"},
		"The procedure is in NOTHING.md here.")
	c := only(t, cites)
	assert.Equal(t, CitationAbsent, c.Status)
	assert.True(t, c.Fabricated)
	assert.Contains(t, marked, "NOTHING.md"+citationMarker)
}
