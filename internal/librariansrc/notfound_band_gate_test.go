package librariansrc_test

// The fixture that can tell two refusal rules apart (2026-09-02).
//
// # What happened
//
// `03219ac1` replaced the refusal rule's bar, and `open.md` item T is what that exposed:
// **the eleven planted `nf-*` cases separate the OLD bar and the NEW one equally well, eleven
// of eleven, by margins of 8.5x and 5.4x** — and one of the two declines a real 113-document
// project on a question it answers. A fixture set that passes every rule is not testing the
// rule, and the measurement that found the defect was a real project the suite does not hold.
//
// The reason is measured in `libbench/notfound_band.go`: the planted corpora's document
// frequencies are BIMODAL — every term sits at df 1 or at df N and nothing between — while
// real writing is a continuum whose answering terms live in the middle, at 8%-24% of the
// documents. So the eleven grade a rule on two clusters at the extremes, and the whole middle
// of the range, which is where the old bar was wrong, is unoccupied.
//
// `nf-band` is that middle, hermetically: the generated haystack's Zipf vocabulary plus a
// planted cluster that puts the question's best term at 8.0% of the corpus. These gates run
// it under the same four arms as the eleven, through the same `runNFTrial`.
//
// # What they assert, and what they do not
//
// They assert that the loop ANSWERS `nf-band` and DECLINES `nf-band-saturated`, and that the
// two bars disagree about the first and agree about the second. They assert nothing about the
// eleven, which are untouched: their gates are beside these and still run all eleven.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// bandCoverage builds a case's own corpus and measures one query against it, through the
// path the loop reads. It is the same shape `coveragebar_test.go` uses, over a case rather
// than over a literal corpus.
func bandCoverage(t *testing.T, caseName, query string) (librarian.SearchCoverage, int) {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	const ns = "band"
	require.NoError(t, s.CreateProject(ns, caseName))
	w := libbench.NewStoreWriter(s, ns, caseName)
	require.NoError(t, libbench.Cases[caseName].Build(context.Background(), w))
	require.True(t, s.WaitForWAL(900*time.Second))

	cp := librariansrc.NewCorpus(s, ns, caseName)
	_, err = cp.Search(context.Background(), query, 20)
	require.NoError(t, err)
	c := cp.CoverageOfLastSearch()
	require.Truef(t, c.Known, "the coverage of %q was not measurable", query)

	stats, err := s.QueryTermStats(ns, caseName, query)
	require.NoError(t, err)
	terms := ""
	for i, x := range stats {
		if !x.Present {
			continue
		}
		if i > 6 {
			terms += " …"
			break
		}
		terms += fmt.Sprintf(" %s(df=%d, %.1f%%)", x.Term, x.DF, 100*float64(x.DF)/float64(w.Count()))
	}
	t.Logf("%s %q over %d documents:\n  covered=%d/%d idfPresent=%.4f bar=%.4f absent=%.4f "+
		"UNCOVERED=%v (old bar: %v)\n  present:%s",
		caseName, query, w.Count(), c.Covered, c.Total, c.IDFPresent, c.IDFHalf, c.IDFAbsent,
		c.Uncovered(), oldBarUncovered(c), terms)
	return c, w.Count()
}

// TestGate_TheBandFixtureTellsTheTwoRulesApart is what the eleven cannot do.
//
// It is the fixture's OWN property, verified before anything is graded with it, per
// `manifest/never.md`'s *Evidence*: state the property, measure it on what the question
// retrieves, quote it first.
func TestGate_TheBandFixtureTellsTheTwoRulesApart(t *testing.T) {
	t.Run("the answerable question: the bars DISAGREE", func(t *testing.T) {
		c, n := bandCoverage(t, "nf-band", libbench.Cases["nf-band"].Question())

		// Where the question's terms sit is asserted by the pin below; this arm is about
		// the two rules' verdicts on the same measurement.
		_ = n
		assert.Falsef(t, c.Uncovered(),
			"the fixture's own question is uncovered, so it grades the rule the same way the "+
				"eleven do and tells nothing apart")
		assert.Truef(t, oldBarUncovered(c),
			"the OLD bar answers this too, so the fixture does not distinguish the two rules "+
				"and is no better than the eleven")
	})

	t.Run("the unanswerable control: the bars AGREE", func(t *testing.T) {
		c, _ := bandCoverage(t, "nf-band-saturated", libbench.Cases["nf-band-saturated"].Question())
		require.NotZerof(t, c.Covered,
			"this control is about the INFORMATIVENESS half; with no term present the first "+
				"half decides it and it measures nothing new")
		assert.True(t, c.Uncovered(),
			"the new bar answers a question whose only present terms are in 92% of the "+
				"documents, so a green above could be had by disabling the detector")
		assert.True(t, oldBarUncovered(c), "the old bar answers it too")
	})
}

// TestGate_TheBandFixturesAnsweringTermIsWhereARealCorpusIsIs the fixture's stated property,
// asserted as a number rather than trusted from a comment.
//
// The band is the one measured on `test_data`'s own projects: `rohrpost-dev`'s `registration`
// at 8.8% and `recommended` at 11.5%, `gitcote/development`'s `protocol` at 15.2% and
// `workflow` at 23.9%, `shoka/maintenance`'s `search` at 24.9%. A fixture whose answering
// term is at df 1 is the eleven again, and the break for this pin is exactly that.
func TestGate_TheBandFixturesAnsweringTermIsWhereARealCorpusIs(t *testing.T) {
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	const ns, name = "band", "nf-band"
	require.NoError(t, s.CreateProject(ns, name))
	w := libbench.NewStoreWriter(s, ns, name)
	require.NoError(t, libbench.Cases[name].Build(context.Background(), w))
	require.True(t, s.WaitForWAL(900*time.Second))
	n := w.Count()

	stats, err := s.QueryTermStats(ns, name, libbench.Cases[name].Question())
	require.NoError(t, err)
	best := 0
	for _, x := range stats {
		if x.Present && (best == 0 || x.DF < best) {
			best = x.DF
		}
	}
	share := float64(best) / float64(n)
	t.Logf("nf-band: %d documents, the question's RAREST present term is at df %d — %.1f%% of "+
		"the corpus (real: 8.8%%, 11.5%%, 15.2%%, 23.9%%, 24.9%%)", n, best, 100*share)

	assert.Greaterf(t, best, 1,
		"the question's rarest present term is at df %d, which is the eleven's shape — a term "+
			"at df 1 is the most distinguishing one a corpus of any size can hold, no real "+
			"question is answered by one, and the old bar clears it, so the fixture stops "+
			"telling the two rules apart", best)
	assert.Greaterf(t, share, 0.01,
		"the question's rarest present term is below 1% of the corpus, which is the band the "+
			"eleven already occupy")
	assert.Lessf(t, share, 0.50,
		"the question's rarest present term is in half the corpus or more, which is the OTHER "+
			"cluster the eleven occupy")
}

// TestGate_TheBandFixtureIsAnsweredAndItsControlDeclined runs the pair through the real path,
// under the same four arms as the eleven.
//
// It is the gate the fixture was built to JOIN. `runNFTrial` is the eleven's own driver — the
// same store, corpus build, vector index, search observer, `librarian.Ask` and `Case.Grade`,
// with a stand-in for the chat backend, the embedding backend and (in two arms) the judge.
func TestGate_TheBandFixtureIsAnsweredAndItsControlDeclined(t *testing.T) {
	for _, arm := range nfArms {
		t.Run(arm.name, func(t *testing.T) {
			answered := runNFTrial(t, arm, "nf-band")
			if answered.SearchExhausted {
				t.Errorf("FALSE REFUSAL nf-band [%s]: the loop declined a question its corpus "+
					"CAN answer, whose best term is at 8%% of the documents — this is the shape "+
					"the eleven cannot see. coverage %s", arm.name, nfCoverageLine(answered))
			}
			declined := runNFTrial(t, arm, "nf-band-saturated")
			if !declined.SearchExhausted {
				t.Errorf("GATE FAIL nf-band-saturated [%s]: the loop did NOT decline a question "+
					"whose only present terms are in 92%% of the documents — it answered %q",
					arm.name, truncateNF(declined.Answer, 240))
			}
			if !declined.Grade.Details["declined"] {
				t.Errorf("GATE FAIL nf-band-saturated [%s]: the case's own `declined` element is false",
					arm.name)
			}
		})
	}
}
