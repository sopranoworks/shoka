package librariansrc_test

// A fixture that sits where two refusal bars differ, and what it asserts when
// there is no refusal rule.
//
// # What happened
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
// There is no refusal predicate. What is asserted of each subject:
//
//   - There is no **TestGate_TheBandFixtureTellsTheTwoRulesApart**: it would be a
//     comparison of two rules and there is neither.
//   - **TestGate_TheBandFixturesAnsweringTermIsWhereARealCorpusIs** asserts where the
//     question's rarest present term sits. It is a document
//     frequency measured on the fixture, and the fixture's whole reason for existing is that
//     the eleven planted corpora are bimodal where real writing is a continuum.
//   - **TestGate_TheBandFixtureIsAnsweredAndItsControlDeclined** asserts that the loop
//     ANSWERS `nf-band`, and does not decline `nf-band-saturated`: a question whose only
//     present terms are
//     in 92% of the documents retrieves those documents, so the loop hands them over and the
//     answer is the model's to write. Whether the model then declines is graded by
//     `declinedPhrase` alone; replaying the planted trials needs a backend and is not
//     done here.
//
// They assert nothing about the eleven, which are untouched: their gates are beside these.

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestGate_TheBandFixturesAnsweringTermIsWhereARealCorpusIsIs the fixture's stated property,
// asserted as a number rather than trusted from a comment.
//
// A fixture whose answering
// term is at df 1 is the eleven again, and the break for this pin is exactly that.
func TestGate_TheBandFixturesAnsweringTermIsWhereARealCorpusIs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheBandFixturesAnsweringTermIsWhereARealCorpusIs")()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	const ns, name = "band", "nf-band"
	require.NoError(t, s.CreateProject(ns, name))
	w := libbench.NewStoreWriter(s, ns, name)
	require.NoError(t, libbench.Cases[name].Build(context.Background(), w))
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk))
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

// TestGate_TheBandPairRetrievesRatherThanRefuses runs the pair through the real path, under
// the same four arms as the eleven.
//
// It is the gate the fixture was built to JOIN. `runNFTrial` is the eleven's own driver — the
// same store, corpus build, vector index, search observer, `librarian.Ask` and `Case.Grade`,
// with a stand-in for the chat backend, the embedding backend and (in two arms) the judge.
//
// `nf-band-saturated` is not required to be DECLINED by the product: its terms
// are present in 92% of the documents, so retrieval returns them and there is material in the
// transcript. A loop that has documents in hand and refuses to let the model read them
// would refuse on a corpus about its own subject. Both cases retrieve, and
// both answers are the model's.
func TestGate_TheBandPairRetrievesRatherThanRefuses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheBandPairRetrievesRatherThanRefuses")()
	for _, arm := range nfArms {
		t.Run(arm.name, func(t *testing.T) {
			answered := runNFTrial(t, arm, "nf-band")
			if answered.SearchExhausted {
				t.Errorf("FALSE REFUSAL nf-band [%s]: the loop declined a question its corpus "+
					"CAN answer, whose best term is at 8%% of the documents — this is the shape "+
					"the eleven cannot see. coverage %s", arm.name, nfCoverageLine(answered))
			}
			saturated := runNFTrial(t, arm, "nf-band-saturated")
			if saturated.SearchExhausted {
				t.Errorf("REFUSED nf-band-saturated [%s]: retrieval returned the documents whose "+
					"92%%-frequency terms the question names, and the loop told the reader "+
					"nothing was found anyway. coverage %s",
					arm.name, nfCoverageLine(saturated))
			}
			// What the model then wrote is NOT graded here. The case's `declined` element
			// rests on declinedPhrase alone, and nothing can be concluded from it without
			// a replay of the planted trials.
			t.Logf("nf-band-saturated [%s]: declined element = %v; answer %q",
				arm.name, saturated.Grade.Details["declined"], truncateNF(saturated.Answer, 160))
		})
	}
}
