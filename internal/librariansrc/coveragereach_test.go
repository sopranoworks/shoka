package librariansrc_test

// What decides whether a live row's subject is reachable at all (2026-09-02).
//
// # What happened
//
// `fa444f89` made `TestLibrarianGate_LiveBackend` and `TestLibrarianGate_TemporalSameDay`
// say whose text they graded, and left both able to report their subject UNOBSERVED with
// nothing making the observation likely. The reading it recorded was that the model happens
// to refuse. **For one of the two rows that reading is wrong**, and this file is the
// measurement that says so — taken through the product's own instrument, over the corpora
// the cases build, with nothing contacted.
//
//   - `smoke`'s corpus admits NO covered search, whatever is asked. Three documents put the
//     best attainable present-term idf at 47.2% of the question's own scale, and
//     `SearchCoverage.Uncovered` asks for more than half. Even `fuigo` — the one word in
//     exactly one of the three documents, the most informative term this corpus can hold —
//     is uncovered. So `LiveBackend` reds whenever the loop makes two measured searches,
//     and that is determined by the CORPUS SIZE rather than by the model's vocabulary.
//
//     **CORRECTED 2026-09-02, the same day, by open.md item S.** That measurement was true
//     of the rule as it stood and the RULE was what was wrong: comparing against what an
//     absent term would score is a square-root law, which no corpus of three documents can
//     clear and which a real 113-document project also fails. The bar is this corpus's own
//     median document frequency now, `fuigo` clears it, and the pin below is re-stated
//     with what it used to assert. See `pkg/librarian`'s `SearchCoverage.Uncovered` and
//     `coveragebar_test.go`.
//   - `temporal-same-day`'s question is covered in every phrasing of its family, and only a
//     query narrowed to the corpus's own topic is not. That is the fixture working as
//     designed: `saturatedNonBareNote` puts the whole topical vocabulary into every
//     distractor so that no natural query isolates the corrective document, which is the
//     same property the rule reads as "the corpus holds nothing this query is about".
//
// # What these two pins hold, and what they do NOT
//
// They hold the FIXTURE facts the two rows' narrowed claims in `manifest/always-hold.md` §4
// rest on. A pin cannot make a live row observe its subject; what it can do is go red the
// day the fixture stops being what the claim says it is — a document added to `smoke`, or a
// distractor that stops carrying the topic — so the claim cannot quietly become false.
//
// **Neither is a judgement of the coverage rule.** The rule fired correctly on both corpora
// and is untouched. That a corpus of three or fewer documents can produce no covered search
// at all is a statement about the PRODUCT, not about these cases, and it is recorded in
// `manifest/open.md` rather than fixed here.

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The two queries the 2026-09-01 run's refusals were built from, transcribed from
// `reports/2026-09-01-k-calibrate-the-llm-role.md` §5.2 and §5.3. They are fixtures of a
// recorded run and not a guess at what a model would ask.
const (
	smokeQueryOne   = "toolchain instructions"
	smokeQueryTwo   = "toolchain"
	sameDayQueryOne = "GitYard bare repository"
	sameDayQueryTwo = "GitYard"
)

// coverageProbe builds a case's own corpus into a real store and measures queries against
// it through the product's path: `Corpus.Search` then `CoverageOfLastSearch`, which is the
// pair `pkg/librarian`'s detector reads. Nothing here re-derives the statistic.
//
// The corpus has no vector index, so every search takes the degrade route — which is the
// route `TestLibrarianGate_LiveBackend` runs by name, and the route on which coverage was
// structurally unmeasurable until 2026-08-28.
type coverageProbe struct {
	store *storage.FSGitStorage
	ns    string
	proj  string
	cp    *librarian.Corpus
	docs  int
}

func newCoverageProbe(t *testing.T, caseName string, extra map[string]string) *coverageProbe {
	t.Helper()
	const ns = "coverage"
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	proj := caseName
	require.NoError(t, s.CreateProject(ns, proj))

	c, ok := libbench.Cases[caseName]
	require.Truef(t, ok, "case %q must be registered", caseName)
	w := libbench.NewStoreWriter(s, ns, proj)
	require.NoError(t, c.Build(context.Background(), w))
	for path, body := range extra {
		require.NoError(t, w.Write(path, body))
	}
	require.True(t, s.WaitForWAL(180*time.Second))
	return &coverageProbe{store: s, ns: ns, proj: proj, docs: w.Count()}
}

// measure reports one query's coverage, and logs the per-term table beside it so a red is
// readable without re-running anything.
func (p *coverageProbe) measure(t *testing.T, query string) librarian.SearchCoverage {
	t.Helper()
	// A corpus per measurement is not needed: coverage is a function of the query and the
	// corpus's df table, with no window and no dependence on the order — which is what
	// coverage_window_test.go pins one module over.
	cp := librariansrc.NewCorpus(p.store, p.ns, p.proj)
	_, err := cp.Search(context.Background(), query, 20)
	require.NoError(t, err)
	cov := cp.CoverageOfLastSearch()
	require.Truef(t, cov.Known, "the coverage of %q was not measurable, so this measures nothing", query)

	stats, err := p.store.QueryTermStats(p.ns, p.proj, query)
	require.NoError(t, err)
	terms := ""
	for _, s := range stats {
		terms += fmt.Sprintf(" %s(df=%d,idf=%.3f)", s.Term, s.DF, s.IDF)
	}
	t.Logf("%q over %d documents: covered=%d/%d idfPresent=%.4f (%.1f%% of the scale) "+
		"idfAbsent=%.4f UNCOVERED=%v\n  terms:%s",
		query, p.docs, cov.Covered, cov.Total, cov.IDFPresent,
		100*cov.IDFPresent/cov.IDFAbsent, cov.IDFAbsent, cov.Uncovered(), terms)
	return cov
}

// TestGate_SmokesCorpusIsCoveredByItsOwnQuestion — RE-PINNED 2026-09-02.
//
// # What it used to assert, and why that was wrong
//
// It was `TestGate_SmokesCorpusAdmitsNoCoveredSearch`, and it asserted that **no** query
// against `smoke`'s three documents is covered — every phrasing of the family, the two
// queries the 2026-09-01 run issued, and `fuigo`, the one word in exactly one document.
// It was a true measurement, and the thing it measured was wrong: the bar it was clearing
// against was `2*IDFPresent > IDFAbsent`, which is `(d+0.5)^2 < (N+1)/2` — a requirement in
// DOCUMENTS that no three-document corpus can meet and that a real 113-document project also
// fails. `open.md` item S replaced the bar with this corpus's own median document frequency.
//
// **The pin is not deleted, and its subject has not changed**: it is still what a query
// against `smoke`'s corpus does, and it is still the fixture fact `LiveBackend`'s narrowed
// claim in `manifest/always-hold.md` §4 rests on. What changed is the answer, and the old
// answer is kept beside the new one — measured through `oldBarUncovered`, not remembered —
// so a reader can see which rule produced which.
//
// # What it asserts now
//
//   - the case's own question, every paraphrase, and `fuigo` are COVERED, and the old bar
//     refused every one of them;
//   - the two queries the model actually issued are still UNCOVERED, because their terms
//     occur nowhere in the corpus — the FIRST half of the rule, which needs no bar and is
//     untouched by item S;
//   - the bar does not move with the corpus's size, which is what makes the first bullet a
//     statement about the rule and not about three documents.
func TestGate_SmokesCorpusIsCoveredByItsOwnQuestion(t *testing.T) {
	c := libbench.Cases["smoke"]
	p := newCoverageProbe(t, "smoke", nil)

	// The needle's own word: it occurs in exactly one of the three documents, so it is the
	// most informative term this corpus is capable of holding.
	covered := append([]string{}, libbench.QuestionFamily(c)...)
	covered = append(covered, "fuigo")

	oldRefused := 0
	var bar float64
	for _, q := range covered {
		cov := p.measure(t, q)
		bar = cov.IDFHalf
		assert.Falsef(t, cov.Uncovered(),
			"%q is reported as nothing smoke's corpus is about, though the corpus answers it "+
				"— this is item S, and it is what the bar was changed to fix", q)
		if oldBarUncovered(cov) {
			oldRefused++
		}
	}
	assert.Equalf(t, len(covered), oldRefused,
		"the old bar answered some of these, so this table does not show what changed")
	t.Logf("smoke, %d documents: %d of %d queries the OLD bar refused and this one answers; "+
		"the bar is %.4f", p.docs, oldRefused, len(covered), bar)

	// The two queries the 2026-09-01 run issued. Neither term occurs anywhere in this
	// corpus, so the FIRST half decides them and item S did not touch it. Without this arm
	// the assertions above are indistinguishable from deleting the detector.
	for _, q := range []string{smokeQueryOne, smokeQueryTwo} {
		cov := p.measure(t, q)
		require.Zerof(t, cov.Covered, "%q is meant to be the no-term-present half", q)
		assert.Truef(t, cov.Uncovered(),
			"%q shares no term with this corpus and the loop would answer it anyway", q)
	}

	t.Run("the bar does not move with the corpus's size", func(t *testing.T) {
		// Under the old rule one more document changed `fuigo`'s verdict, and that was the
		// measurement establishing the bar was a function of N. It must not be one now.
		q := newCoverageProbe(t, "smoke", map[string]string{
			"docs/fourth.md": "# Sprint retro\n\nAttendance was light and the room was cold.\n",
		})
		require.Equal(t, p.docs+1, q.docs, "the extra document must have landed")
		three := p.measure(t, "fuigo")
		four := q.measure(t, "fuigo")
		assert.InDelta(t, three.IDFHalf, four.IDFHalf, 1e-9,
			"the bar moved when a document was added, which is the square-root law item S "+
				"replaced")
		assert.False(t, four.Uncovered())
	})
}

// TestGate_TheSameDayQuestionIsCoveredAndItsNarrowingIsNot is the OTHER answer, and the two
// rows differ because their corpora do.
//
// `temporal-same-day` poses its question perfectly well: all four phrasings are covered. What
// is uncovered is a query made only of the corpus's topic, and that is the fixture's own
// design — `saturatedNonBareNote` gives every distractor the whole topical vocabulary so
// that no natural query isolates the corrective document. The coverage rule declines exactly
// when no query term distinguishes documents, so the fixture's premise and the rule's are in
// direct opposition, and a model that narrows to the topic produces a void draw by
// construction rather than by luck.
//
// The third arm is the control: a query from the two subject documents' INCIDENTAL
// vocabulary is covered, so this corpus is not one that refuses everything and the second
// arm is a statement about the topic words specifically.
func TestGate_TheSameDayQuestionIsCoveredAndItsNarrowingIsNot(t *testing.T) {
	c := libbench.Cases["temporal-same-day"]
	p := newCoverageProbe(t, "temporal-same-day", nil)

	for _, q := range libbench.QuestionFamily(c) {
		cov := p.measure(t, q)
		assert.Falsef(t, cov.Uncovered(),
			"the case's own question %q is UNCOVERED, so this row cannot produce a gradeable draw "+
				"under any query and its narrowed claim in manifest/always-hold.md §4 is wrong", q)
	}

	for _, q := range []string{sameDayQueryOne, sameDayQueryTwo} {
		cov := p.measure(t, q)
		assert.Truef(t, cov.Uncovered(),
			"%q is covered now, so the two draws of 2026-09-01 would not be void today and the "+
				"reason recorded for them is no longer the reason", q)
	}

	t.Run("a query outside the saturated vocabulary is covered", func(t *testing.T) {
		// "working tree" belongs to the stale document alone; the distractors do not carry
		// it. Without this arm the assertion above is satisfied by a corpus that refuses
		// every query, which is smoke's situation and not this one.
		cov := p.measure(t, "working tree")
		assert.False(t, cov.Uncovered(),
			"even the two subject documents' own incidental words are uncovered here, so this "+
				"corpus refuses everything and the narrowing is not what makes a draw void")
	})
}

// TestGate_TheNarrowedClaimsAreAboutTheCorporaTheRowsRun observes the WIRING the two pins
// above cannot.
//
// Both of them measure a CASE. Neither can see which case the live row runs, so a row
// re-pointed at another corpus would leave them green while the conditions stated at the rows
// and in `manifest/always-hold.md` §4 became claims about a corpus nothing exercises — which
// is the failure `manifest/never.md` names by "break the wiring, not the function".
//
// The rows are live, so no hermetic test can watch them choose. The source is read instead,
// as `TestTheOrdinarySuiteSelectsEveryLadderRow` reads the CI script's own text for the same
// reason, and this is the weaker check it looks like: it establishes that the name appears in
// the row's body, not that it is reached on every path.
func TestGate_TheNarrowedClaimsAreAboutTheCorporaTheRowsRun(t *testing.T) {
	for _, c := range []struct{ fn, names, why string }{
		{"TestLibrarianGate_LiveBackend", `libbench.Cases["smoke"]`,
			"TestGate_SmokesCorpusIsCoveredByItsOwnQuestion measures smoke, and this row's " +
				"stated condition — observed unless the model asks twice in words no single " +
				"document of the three holds — is true of smoke's corpus and of no other"},
		{"TestLibrarianGate_TemporalSameDay", `"temporal-same-day"`,
			"TestGate_TheSameDayQuestionIsCoveredAndItsNarrowingIsNot measures temporal-same-day, " +
				"whose saturated distractors are the whole reason a narrowing draw is void"},
	} {
		// Truef rather than Containsf: the haystack is a whole function body, and a failure
		// message that prints it is unreadable exactly when it is being read.
		assert.Truef(t, strings.Contains(liveGateFunctionBody(t, c.fn), c.names),
			"%s no longer names %s — %s", c.fn, c.names, c.why)
	}
}
