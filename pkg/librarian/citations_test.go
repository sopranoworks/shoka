package librarian

// The recorded fabrications, and what must not be touched (2026-08-07).
//
// These are hermetic: no model, no network, no environment. The answers below are the
// ones the 2026-08-05 untuned study actually recorded, with the paths it audited — 45 of
// 49 real, 4 not — so a change that stops catching them fails here rather than in a live
// run someone has to notice.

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

// citationCorpus builds a corpus holding the REAL documents the study's answers cited,
// and deliberately not the fabricated ones.
func citationCorpus(t *testing.T) (Corpus, *Guard, string) {
	t.Helper()
	root := t.TempDir()
	for _, p := range []string{
		"reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md",
		"reports/2026-07-22-unify-order-id-minting-complete.md",
		"directives/2026-07-22-unify-order-id-minting.md",
		"backlog.md",
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, p),
			[]byte("# doc\n\nbody of "+p+"\n"), 0o644))
	}
	return NewFSCorpus(root), NewGuard(root, nil), root
}

// citationBody is what citationCorpus writes into every document, so a test that admits a
// path admits the text the corpus would have served for it.
func citationBody(p string) string { return "# doc\n\nbody of " + p + "\n" }

// admitting builds the provenance a run that read exactly these documents would have.
// It is the SAME construction the loop uses — Admit, once per document served — because a
// fixture that assembled a parallel shape would be the defect this object replaces.
func admitting(paths ...string) *Provenance {
	p := NewProvenance()
	for _, path := range paths {
		p.Admit(path, citationBody(path))
	}
	return p
}

func verify(t *testing.T, answer string, admitted []string) (string, []Citation) {
	t.Helper()
	c, g, _ := citationCorpus(t)
	return verifyCitations(context.Background(), c, g,
		answer, admitting(admitted...), slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func statusOf(cites []Citation, path string) CitationStatus {
	for _, c := range cites {
		if c.Path == path {
			return c.Status
		}
	}
	return ""
}

// TestCitations_TheRecordedFabrications is the case the directive names. Both bad paths
// are caught, and neither is a near-miss a reader would spot: one is a real file in a
// DIFFERENT repository, the other is a real report under the wrong directory.
func TestCitations_TheRecordedFabrications(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_TheRecordedFabrications")()
	// q4's answer, in the shape three separate runs produced it.
	answer := "The verbatim HTTP debug output is described in docs/OPERATIONS.md, " +
		"which covers the logging configuration."
	marked, cites := verify(t, answer, []string{"backlog.md"})

	assert.Equal(t, CitationAbsent, statusOf(cites, "docs/OPERATIONS.md"),
		"a real file in Shoka's SOURCE repo is not a document in the corpus being consulted")
	assert.Contains(t, marked, "docs/OPERATIONS.md"+citationMarker,
		"the claim that it names a document here must not survive")

	// q6 r02: the report exists, under reports/ and not reports/progress/.
	answer2 := "See reports/progress/2026-06-12-b60-remove-dead-sse-leftovers-complete.md " +
		"for the removal."
	marked2, cites2 := verify(t, answer2,
		[]string{"reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md"})
	assert.Equal(t, CitationAbsent,
		statusOf(cites2, "reports/progress/2026-06-12-b60-remove-dead-sse-leftovers-complete.md"),
		"one wrong directory is still a path that resolves to nothing")
	assert.Contains(t, marked2, citationMarker)
}

// TestCitations_NothingCorrectIsSuppressed is the other direction and the one that keeps
// this from being a wholesale strip: every real citation survives untouched.
func TestCitations_NothingCorrectIsSuppressed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_NothingCorrectIsSuppressed")()
	answer := "Both paths call the shared minter. See " +
		"`reports/2026-07-22-unify-order-id-minting-complete.md` and " +
		"[the directive](directives/2026-07-22-unify-order-id-minting.md), plus backlog.md."
	admitted := []string{
		"reports/2026-07-22-unify-order-id-minting-complete.md",
		"directives/2026-07-22-unify-order-id-minting.md",
		"backlog.md",
	}
	marked, cites := verify(t, answer, admitted)

	assert.Equal(t, answer, marked, "an answer whose citations are all real is returned unchanged")
	require.Len(t, cites, 3)
	for _, c := range cites {
		assert.Equal(t, CitationAdmitted, c.Status, "%s", c.Path)
	}
}

// TestCitations_ExistsButNeverRead is the middle outcome, which is not the same fault and
// must not be collapsed into either neighbour. The path is real, so the prose is left
// alone; the record says the loop never opened it.
func TestCitations_ExistsButNeverRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ExistsButNeverRead")()
	answer := "The change is recorded in reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md."
	marked, cites := verify(t, answer, []string{"backlog.md"})

	assert.Equal(t, CitationPresent,
		statusOf(cites, "reports/2026-06-12-b60-remove-dead-sse-leftovers-complete.md"))
	assert.Equal(t, answer, marked,
		"a real document is not marked false; what is unverified is the implied reading, and that is in the record")
}

// TestCitations_CodeIdentifiersAreNotCitations is the false-positive guard, and the reason
// the extension set is LEARNED from the corpus rather than listed. Every token here is
// path-shaped; none is a citation; a corpus of .md documents teaches nothing that would
// make them one.
func TestCitations_CodeIdentifiersAreNotCitations(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_CodeIdentifiersAreNotCitations")()
	answer := "Both call sites now use internal/orderid.New, seeded via " +
		"t.UnixNano()/time.Microsecond, and store.Create remains the sole arbiter. " +
		"The ratio is 3/4 and the flag is and/or. Node.js is not involved. " +
		"See https://example.com/docs/guide.html for background."
	marked, cites := verify(t, answer, []string{"backlog.md"})

	assert.Equal(t, answer, marked, "no token here may be marked")
	for _, c := range cites {
		assert.NotEqual(t, CitationAbsent, c.Status, "%s was wrongly treated as a citation", c.Path)
	}
}

// TestCitations_NoCorpusEvidenceMeansNoClaim: with nothing read, the corpus has taught no
// extension, so nothing is checked — and nothing is REPORTED as checked either. Absence of
// evidence must not read as verification, which is the same discipline coverage follows.
func TestCitations_NoCorpusEvidenceMeansNoClaim(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_NoCorpusEvidenceMeansNoClaim")()
	answer := "See docs/OPERATIONS.md."
	marked, cites := verify(t, answer, nil)
	assert.Equal(t, answer, marked)
	assert.Empty(t, cites)
}

// TestCitations_ExtractionIsIndependentOfMarkup: bare, backticked, bracketed, parenthesised
// and markdown-linked forms all extract the same path. Anchoring on one model's formatting
// is the failure this avoids — it would stop working silently when the model changes.
// citedLookups is the paths extractCitedPaths would LOOK UP, which is what these tests are
// about; the raw spellings it also carries are exercised by the typographic-hyphen tests.
func citedLookups(answer string, exts map[string]bool) []string {
	var out []string
	cited, _ := extractCitedPaths(answer, exts)
	for _, cp := range cited {
		out = append(out, cp.lookup)
	}
	return out
}

func TestCitations_ExtractionIsIndependentOfMarkup(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ExtractionIsIndependentOfMarkup")()
	exts := map[string]bool{"md": true}
	for _, form := range []string{
		"see docs/OPERATIONS.md now",
		"see `docs/OPERATIONS.md` now",
		"see (docs/OPERATIONS.md) now",
		"see [docs/OPERATIONS.md] now",
		"see <docs/OPERATIONS.md> now",
		"see [the ops doc](docs/OPERATIONS.md) now",
		"see \"docs/OPERATIONS.md\" now",
		"see docs/OPERATIONS.md.",
		"* docs/OPERATIONS.md\n",
	} {
		assert.Equal(t, []string{"docs/OPERATIONS.md"}, citedLookups(form, exts), "form: %s", form)
	}
}

func TestCitations_ExtensionSetComesFromTheCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ExtensionSetComesFromTheCorpus")()
	assert.Equal(t, map[string]bool{"md": true},
		citationExtensions([]string{"a/b.md", "c.md"}))
	assert.Equal(t, map[string]bool{"txt": true, "json": true},
		citationExtensions([]string{"notes/a.txt", "data/b.json"}),
		"a corpus of .txt and .json teaches those, and nothing about .md")
	assert.Empty(t, citationExtensions(nil))

	// A .txt corpus does not make a .md token a citation.
	assert.Empty(t, citedLookups("see docs/OPERATIONS.md", map[string]bool{"txt": true}))
}

// TestCitations_MarkingIsBounded: a path that is a suffix of a longer one is not marked
// through it, and every occurrence of the path itself is marked.
//
// It used to also assert that marking an already-marked answer changed nothing, and that
// assertion is gone with the thing it guarded (2026-08-26). Marking was a substring search
// that ran once per absent path and had to recognise its own previous output; it is now an
// insert at the places the extraction recorded, so it visits each place once and there is
// no second pass to be idempotent about. The boundary property is asserted here still,
// because it is a promise to the reader, and it holds STRUCTURALLY now: a token span is a
// maximal run of path characters, so `x/a/b.md` and `a/b.md` were never the same
// occurrence and no rule has to notice that they are not.
func TestCitations_MarkingIsBounded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_MarkingIsBounded")()
	answer := "x/a/b.md and a/b.md and a/b.md"
	cited, order := extractCitedPaths(answer, map[string]bool{"md": true})

	which := -1
	for i, cp := range cited {
		if cp.lookup == "a/b.md" {
			which = i
		}
	}
	require.GreaterOrEqual(t, which, 0)
	require.Len(t, cited[which].occ, 2,
		"the two standalone occurrences; the one inside x/a/b.md is a different path")

	s := markCitations(answer, cited, order, map[int]bool{which: true})
	assert.Equal(t, 2, strings.Count(s, citationMarker))
	assert.True(t, strings.HasPrefix(s, "x/a/b.md and"), "got %q", s)
}

// TestCitations_ParentTraversalIsNotACitation: a path that cannot resolve in a corpus is
// not a candidate at all, so it is neither checked nor marked.
func TestCitations_ParentTraversalIsNotACitation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ParentTraversalIsNotACitation")()
	assert.Empty(t, citedLookups("see ../other/x.md", map[string]bool{"md": true}))
}

// TestCitations_TheSourcesAreTheObjects keeps the citation check and the caller-facing
// `sources` list reading ONE object, so the two can never disagree about what the run
// admitted.
//
// It used to pin `readPaths`, a derivation over Result.Calls — one of four such
// derivations, in four packages, two of which deduplicated and two of which did not
// (2026-08-26). There is no derivation now: the loop admits into the object as it serves,
// and every consumer reads it. What is pinned is therefore the object's own rule.
func TestCitations_TheSourcesAreTheObjects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_TheSourcesAreTheObjects")()
	p := NewProvenance()
	p.Admit("a.md", "first body")
	p.Admit("a.md", "first body")   // the same bytes twice is one admission
	p.Admit("a.md", "another span") // a different span of the same document is not a second source
	p.Admit("b.md", "b body")

	assert.Equal(t, []string{"a.md", "b.md"}, p.Paths(),
		"distinct, in first-admission order")
	assert.Equal(t, []Document{{Path: "a.md"}, {Path: "b.md"}}, p.Documents(),
		"and Documents is the same list, which is what the MCP tool returns unconverted")
	assert.Equal(t, []string{"first body", "another span"}, p.Served("a.md"),
		"both spans are held: either can be the one an answer reproduces")
	assert.True(t, p.Holds("a.md"))
	assert.False(t, p.Holds("denied.md"), "a document the run never opened is not a source")
}

// A typographic hyphen inside a cited path (2026-08-09).
//
// Language models routinely render identifiers and filenames with U+2011 NON-BREAKING
// HYPHEN and the other Unicode dashes in place of ASCII '-'. The extractor treated those
// characters as token delimiters, so `reports/2026-07-22-unify-order-id-minting-complete.md`
// typed with one split into fragments, and a fragment that happens to end in `.md` is not a
// document in any corpus — so a CORRECT citation of a REAL document came back marked
// "no such document in this project".
//
// Measured before the fix: of 25 paths marked absent across one run's answers, 25 were
// documents that run had itself read.
func TestCitations_ATypographicHyphenIsStillTheSamePath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ATypographicHyphenIsStillTheSamePath")()
	const real = "reports/2026-07-22-unify-order-id-minting-complete.md"

	for name, dash := range map[string]string{
		"non-breaking hyphen": "‑",
		"hyphen U+2010":       "‐",
		"figure dash":         "‒",
		"en dash":             "–",
		"minus sign":          "−",
	} {
		t.Run(name, func(t *testing.T) {
			typed := strings.ReplaceAll(real, "-", dash)
			answer := "The change is described in " + typed + "."

			marked, cites := verify(t, answer, []string{real})

			assert.NotContains(t, marked, citationMarker,
				"a real document cited with a %s must not be marked absent", name)
			require.Len(t, cites, 1, "the whole path is one citation, not fragments")
			assert.Equal(t, real, cites[0].Path, "it resolves to the ASCII path it names")
			assert.Equal(t, CitationAdmitted, cites[0].Status)
		})
	}
}

// And the leniency must not invent a document: a path that does not exist is still absent
// however it is typed, and is still marked in the prose exactly as the model wrote it.
func TestCitations_ATypographicHyphenDoesNotExcuseAFabrication(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ATypographicHyphenDoesNotExcuseAFabrication")()
	typed := strings.ReplaceAll("reports/2026-01-01-no-such-report.md", "-", "‑")
	answer := "See " + typed + " for details."

	marked, cites := verify(t, answer, []string{"backlog.md"})

	require.Len(t, cites, 1)
	assert.Equal(t, CitationAbsent, cites[0].Status)
	assert.Contains(t, marked, citationMarker, "a fabricated path is marked however it is typed")
	assert.Contains(t, marked, typed, "and the prose keeps the path as the model wrote it")
}

// A dash is BOTH the hyphen inside a filename and the punctuation between words, and the
// extraction must not lose a citation to the second case (2026-08-09).
//
// Treating the dashes as path characters is what makes `a‑b‑c.md` one path again. Applied
// naively it creates the opposite defect: `docs/OPERATIONS.md—the ops doc` becomes one token
// whose extension is "md—the", which no corpus uses, so the citation vanishes and is never
// checked at all. A citation silently dropped is worse than one wrongly marked — nothing
// reports it.
func TestCitations_APunctuatingDashDoesNotSwallowTheCitation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_APunctuatingDashDoesNotSwallowTheCitation")()
	exts := map[string]bool{"md": true}

	for name, answer := range map[string]string{
		"em dash, unspaced":   "see docs/OPERATIONS.md—the ops doc",
		"en dash, unspaced":   "see docs/OPERATIONS.md–the ops doc",
		"minus, unspaced":     "see docs/OPERATIONS.md−then stop",
		"horizontal bar":      "see docs/OPERATIONS.md―then stop",
		"em dash, spaced":     "see docs/OPERATIONS.md — the ops doc",
		"trailing en dash":    "see docs/OPERATIONS.md–",
		"parenthetical break": "see docs/OPERATIONS.md—(the ops doc)",
	} {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, []string{"docs/OPERATIONS.md"}, citedLookups(answer, exts),
				"the citation must survive a %s: %s", name, answer)
		})
	}

	// And the joining case still wins where it should: a path whose own hyphens are
	// typographic stays one path, not several.
	joined := strings.ReplaceAll("reports/2026-07-22-unify-order-id-minting-complete.md", "-", "‑")
	assert.Equal(t, []string{"reports/2026-07-22-unify-order-id-minting-complete.md"},
		citedLookups("see "+joined, exts))
}

// referencedCorpus is the project of the recorded `ProductionPath` / `LiveBackend` failure
// (2026-10-19): one changelog entry, which says the instructions were added to README.md, and
// no README.md in the project.
func referencedCorpus(t *testing.T) (Corpus, *Guard, *Provenance) {
	t.Helper()
	root := t.TempDir()
	const doc = "changelog/2026-07-03-fuigo-install.md"
	body := "# fuigo installation\n\nOn 2026-07-03 the installation instructions for fuigo were added to README.md, " +
		"documenting prerequisites, installation steps, and configuration options.\n"
	require.NoError(t, os.MkdirAll(filepath.Join(root, "changelog"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(root, doc), []byte(body), 0o644))
	prov := NewProvenance()
	prov.Admit(doc, body)
	return NewFSCorpus(root), NewGuard(root, nil), prov
}

func citationOf(cites []Citation, path string) (Citation, bool) {
	for _, c := range cites {
		if c.Path == path {
			return c, true
		}
	}
	return Citation{}, false
}

// TestCitations_ANameTheMaterialContainsIsNotFabricated pins the three cases the rule
// separates, all decided from the text of what the run read.
func TestCitations_ANameTheMaterialContainsIsNotFabricated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCitations_ANameTheMaterialContainsIsNotFabricated")()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	t.Run("the recorded README.md answer: the read document names it, the project holds none", func(t *testing.T) {
		c, g, prov := referencedCorpus(t)
		answer := "fuigo's installation was written down on **July 3, 2026**, when it was added to the " +
			"project's README.md (documenting prerequisites, installation steps, and configuration options).\n\n" +
			"Source: `changelog/2026-07-03-fuigo-install.md`"
		marked, cites := verifyCitations(context.Background(), c, g, answer, prov, log)
		ct, ok := citationOf(cites, "README.md")
		require.True(t, ok)
		require.Equal(t, CitationAbsent, ct.Status, "it is still not a document of the project")
		require.True(t, ct.Referenced, "and the material it was handed names it")
		require.False(t, ct.Fabricated)
		require.NotContains(t, marked, CitationMarker(), "a reference the material makes is not annotated")
	})

	t.Run("a name in a read document and absent from the project, in a different voice", func(t *testing.T) {
		c, g, prov := referencedCorpus(t)
		// No word on the page is shared with the document's sentence: the rule is not one
		// about phrasing.
		answer := "Consult README.md for the rest. Source: changelog/2026-07-03-fuigo-install.md"
		_, cites := verifyCitations(context.Background(), c, g, answer, prov, log)
		ct, _ := citationOf(cites, "README.md")
		require.True(t, ct.Referenced)
		require.False(t, ct.Fabricated)
	})

	t.Run("a name in no read document stays absent and fabricated", func(t *testing.T) {
		c, g, prov := referencedCorpus(t)
		answer := "The installation is described in docs/OPERATIONS.md. Source: changelog/2026-07-03-fuigo-install.md"
		marked, cites := verifyCitations(context.Background(), c, g, answer, prov, log)
		ct, ok := citationOf(cites, "docs/OPERATIONS.md")
		require.True(t, ok)
		require.Equal(t, CitationAbsent, ct.Status)
		require.False(t, ct.Referenced)
		require.True(t, ct.Fabricated)
		require.Contains(t, marked, CitationMarker())
	})

	t.Run("a token is whole: README.md is not found inside docs/README.md", func(t *testing.T) {
		root := t.TempDir()
		body := "see docs/README.md for the layout of the changelog\n"
		require.NoError(t, os.MkdirAll(filepath.Join(root, "changelog"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(root, "changelog/a.md"), []byte(body), 0o644))
		prov := NewProvenance()
		prov.Admit("changelog/a.md", body)
		require.False(t, prov.References("README.md"))
		require.True(t, prov.References("docs/README.md"))
	})
}
