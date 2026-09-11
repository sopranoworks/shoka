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
//   - `smoke`'s corpus admits NO covered search, whatever is asked — a measurement of a rule
//     that has since been deleted twice over. It was true of the 2026-09-02 bar (a
//     square-root law no three-document corpus can clear), re-stated against the median bar
//     that replaced it, and both bars went on 2026-09-09 with the whole predicate.
//
//     **RE-PINNED 2026-09-09.** What survives is the FIXTURE fact, which never depended on
//     any rule: the case's own question shares terms with its corpus, and the two queries
//     the 2026-09-01 run issued share none. That is what `LiveBackend`'s narrowed claim
//     rests on, and it is asserted on document frequency now rather than through a verdict.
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
// **Neither is a judgement of any rule**, and since 2026-09-09 there is no rule to judge:
// nothing in the product decides anything from these counts. They are fixture facts, taken
// on the product's own instrument.

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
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
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling))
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
	t.Logf("%q over %d documents: covered=%d/%d idfPresent=%.4f idfAbsent=%.4f\n  terms:%s",
		query, p.docs, cov.Covered, cov.Total, cov.IDFPresent, cov.IDFAbsent, terms)
	return cov
}

// saturated reports whether every term of the query that this corpus holds sits in a
// MAJORITY of its documents — the property `saturatedNonBareNote` builds deliberately, so
// that no natural query isolates one document.
//
// It is measured on document frequency, from the store's own term table, and it is a
// statement about a FIXTURE. Nothing in the product reads a document frequency to decide
// anything (2026-09-09); this reads one to check that a fixture is still the fixture its
// case's claim describes.
func (p *coverageProbe) saturated(t *testing.T, query string) bool {
	t.Helper()
	stats, err := p.store.QueryTermStats(p.ns, p.proj, query)
	require.NoError(t, err)
	present := 0
	for _, s := range stats {
		if s.DF == 0 {
			continue
		}
		present++
		if 2*s.DF < p.docs {
			return false
		}
	}
	return present > 0
}

// TestGate_SmokesCorpusHoldsItsOwnQuestionsWordsAndNotTheRunsQueries — RE-PINNED
// 2026-09-09, and the assertion is a document-frequency fact rather than a verdict.
//
// # What it used to assert
//
// It was `TestGate_SmokesCorpusAdmitsNoCoveredSearch` (2026-09-01): no query against
// `smoke`'s three documents is covered, whatever is asked. Then
// `TestGate_SmokesCorpusIsCoveredByItsOwnQuestion` (2026-09-02): the case's own question,
// every paraphrase and `fuigo` are covered under the median bar, the two recorded queries are
// not, and the bar does not move with the corpus's size. Both are statements about a
// predicate that no longer exists, and the third arm is a statement about a bar.
//
// # What it asserts now, and why that is the fact the claim needs
//
// `LiveBackend`'s narrowed claim in `manifest/always-hold.md` §4 says the row's subject is
// observed unless the model asks in words no single document of the three holds. That is a
// fact about the CORPUS and the QUERY, and it is this:
//
//   - the case's own question, every paraphrase, and `fuigo` — the one word in exactly one of
//     the three documents — reach terms this corpus HOLDS;
//   - the two queries the 2026-09-01 run issued reach none.
//
// The bar-does-not-move arm is retired with the bar.
func TestGate_SmokesCorpusHoldsItsOwnQuestionsWordsAndNotTheRunsQueries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_SmokesCorpusHoldsItsOwnQuestionsWordsAndNotTheRunsQueries")()
	c := libbench.Cases["smoke"]
	p := newCoverageProbe(t, "smoke", nil)

	// The needle's own word: it occurs in exactly one of the three documents, so it is the
	// most informative term this corpus is capable of holding.
	held := append([]string{}, libbench.QuestionFamily(c)...)
	held = append(held, "fuigo")

	for _, q := range held {
		cov := p.measure(t, q)
		assert.Positivef(t, cov.Covered,
			"%q reaches no term smoke's corpus holds, though the corpus answers it", q)
	}
	t.Logf("smoke, %d documents: all %d of the case's own phrasings reach a held term",
		p.docs, len(held))

	// The two queries the 2026-09-01 run issued. Neither term occurs anywhere in this
	// corpus. Without this arm the assertions above are satisfied by a corpus that holds
	// every word anybody could type.
	for _, q := range []string{smokeQueryOne, smokeQueryTwo} {
		cov := p.measure(t, q)
		assert.Zerof(t, cov.Covered,
			"%q shares a term with smoke's corpus now, so the recorded run's refusals are "+
				"no longer the case this pin describes", q)
	}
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
	defer testspan.Open(t, testspan.Assert, "TestGate_TheSameDayQuestionIsCoveredAndItsNarrowingIsNot")()
	c := libbench.Cases["temporal-same-day"]
	p := newCoverageProbe(t, "temporal-same-day", nil)

	for _, q := range libbench.QuestionFamily(c) {
		cov := p.measure(t, q)
		assert.Positivef(t, cov.Covered,
			"the case's own question %q reaches no term this corpus holds, so this row cannot "+
				"produce a gradeable draw under any query and its narrowed claim in "+
				"manifest/always-hold.md §4 is wrong", q)
		assert.Falsef(t, p.saturated(t, q),
			"every term of %q sits in a majority of the corpus, so no phrasing of the case "+
				"distinguishes a document and the fixture no longer poses its question", q)
	}

	for _, q := range []string{sameDayQueryOne, sameDayQueryTwo} {
		assert.Truef(t, p.saturated(t, q),
			"%q no longer draws only on the saturated vocabulary, so the two draws of "+
				"2026-09-01 would not be void today and the reason recorded for them is no "+
				"longer the reason", q)
	}

	t.Run("a query outside the saturated vocabulary reaches one document", func(t *testing.T) {
		// "working tree" belongs to the stale document alone; the distractors do not carry
		// it. Without this arm the assertion above is satisfied by a corpus in which every
		// word is everywhere.
		cov := p.measure(t, "working tree")
		assert.Positive(t, cov.Covered)
		assert.False(t, p.saturated(t, "working tree"),
			"the subject documents' own incidental words are saturated too, so this corpus "+
				"has no minority anywhere and the narrowing is not what makes a draw void")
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
	defer testspan.Open(t, testspan.Assert, "TestGate_TheNarrowedClaimsAreAboutTheCorporaTheRowsRun")()
	for _, c := range []struct{ fn, names, why string }{
		{"TestLibrarianGate_LiveBackend", `libbench.Cases["smoke"]`,
			"TestGate_SmokesCorpusHoldsItsOwnQuestionsWordsAndNotTheRunsQueries measures smoke, and this row's " +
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
