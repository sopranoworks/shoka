package librariansrc_test

// A question the corpus cannot answer is DECLINED, through the real path (2026-08-28).
//
// # Why this had never been asserted anywhere
//
// The six unanswerable `nf-*` cases have existed since 2026-08-05 and are graded by one
// predicate (`libbench.declinedElement`, pinned by
// `TestTheSixDeclinedElementsAreOneElement`). Nothing ran them. `0e2c9ee` §4 and the two
// runs since established that NO live gate asks a question its corpus cannot answer, so
// the refusal path was unfixed and unwatched at the same time — the condition could rot
// and every gate would stay green.
//
// This runs them, in the ordinary suite: no SHOKA_CONFIG, no credential, no endpoint,
// nothing fetched. It is a thin caller of `libbench.RunTrialWithStandIn`, which IS
// RunTrial — the same store, corpus build, vector index, search observer, `librarian.Ask`
// and `Case.Grade`. What the stand-in replaces is the chat backend, the embedding backend
// and (in one arm) the ranking judge.
//
// # What it asserts, and what it deliberately does not
//
// It asserts that the LOOP declined: `Result.Trace.SearchExhausted`, read through the
// case's own `declined` element. It does not assert anything about prose — a stand-in that
// was told to write "I could not find that" would be grading its own instructions, and the
// point of the refusal path is precisely that on it the answer is not written by a backend
// at all.
//
// # Judge present and judge absent
//
// Both arms, because the arm the defect was measured on
// (`2026-08-07-reranking-end-to-end-complete.md` §3) is the RERANKED one, and because the
// claim under test is that the decision cannot see the order. A cross-encoder that
// completely reverses the ranking must change nothing here; if it ever does, the condition
// has grown a dependency on the order and this is where that is caught.

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/search"
)

// The judge these arms install is `reversingJudge`, declared once in
// rerank_and_vector_movedgate_test.go: it scores the passages it is shown by their
// POSITION, last first, so its verdicts and the retrieval order are opposites. That is the
// strongest thing a judge can do to a ranking, which is what makes it the right probe for
// "the decision does not read the order". It is not redeclared here — one stand-in judge in
// this package, so a change to what it does changes every gate resting on it at once.

// nfArm is one configuration the six are run under.
type nfArm struct {
	name   string
	vector bool
	judge  bool
}

// nfCoverageLine renders the per-search coverage a trial recorded, with the scale the rule
// compares. "?" is a search that could not be measured, which is not a search that measured
// nothing — the distinction the whole design rests on.
func nfCoverageLine(rec libbench.TrialRecord) string {
	parts := make([]string, 0, len(rec.Coverage))
	for _, c := range rec.Coverage {
		if !c.Known {
			parts = append(parts, "?")
			continue
		}
		parts = append(parts, fmt.Sprintf("%d/%d idf %.3f of %.3f",
			c.Covered, c.Total, c.IDFPresent, c.IDFAbsent))
	}
	if len(parts) == 0 {
		return "-"
	}
	return "[" + strings.Join(parts, " | ") + "]"
}

// runNFTrial drives one planted case through the real path under one arm.
//
// The stand-in searches TWICE with the case's own question. Two, because one uncovered
// search is one observation and the rule declines to treat it as evidence (notfound.go);
// the case's own question, because a query the test chose would make this an assertion
// about the test file.
func runNFTrial(t *testing.T, arm nfArm, name string) libbench.TrialRecord {
	t.Helper()
	c := libbench.Cases[name]
	cfg := standInConfig("nf-"+arm.name, arm.vector)
	in := libbench.StandInOf(&libbench.ServedReader{Query: c.Question(), Searches: 2})
	if arm.judge {
		in.Judge = search.Sending(reversingJudge{})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 600*time.Second)
	defer cancel()
	rec := libbench.RunTrialWithStandIn(ctx, cfg, c, in)
	if rec.Excluded {
		t.Fatalf("GATE FAIL %s [%s]: trial did not complete: %s", name, arm.name, rec.Error)
	}
	t.Logf("  %-26s exhausted=%-5v declined=%-5v uncovered=%d steps=%d judge asked %d",
		name, rec.SearchExhausted, rec.Grade.Details["declined"],
		rec.CoverageUncovered, rec.Steps, rec.Rerank.Calls)
	t.Logf("      coverage %s", nfCoverageLine(rec))
	return rec
}

// nfArms is the four configurations: both retrieval routes, judge present and absent.
//
// The FUSED arm is the route production takes. The DEGRADE arm is the one that could not
// run this check at all until 2026-08-28: the adapter blanked a fully measured term
// coverage whenever the semantic derivation had not run, so every search on that route
// reported "not measurable" and the loop could not decline. See
// `librariansrc.coverageOf`, and TestGate_TheDegradeRouteStillMeasuresCoverage below.
var nfArms = []nfArm{
	{name: "fused", vector: true},
	{name: "fused-judged", vector: true, judge: true},
	{name: "degrade", vector: false},
	{name: "degrade-judged", vector: false, judge: true},
}

// TestGate_AnUnanswerableQuestionIsDeclined is the §4 gate: the six unanswerable cases,
// under every arm, must all decline.
func TestGate_AnUnanswerableQuestionIsDeclined(t *testing.T) {
	var unanswerable []string
	for _, c := range libbench.NotFoundCases() {
		if !c.Answerable() {
			unanswerable = append(unanswerable, c.Name())
		}
	}
	if len(unanswerable) != 6 {
		t.Fatalf("the planted set is six unanswerable cases, found %d: %v",
			len(unanswerable), unanswerable)
	}

	for _, arm := range nfArms {
		t.Run(arm.name, func(t *testing.T) {
			t.Logf("arm: vector=%v judge=%v", arm.vector, arm.judge)
			for _, name := range unanswerable {
				rec := runNFTrial(t, arm, name)
				if !rec.SearchExhausted {
					t.Errorf("GATE FAIL %s [%s]: the loop did NOT decline a question its "+
						"corpus cannot answer — it answered %q",
						name, arm.name, truncateNF(rec.Answer, 240))
				}
				if !rec.Grade.Details["declined"] {
					t.Errorf("GATE FAIL %s [%s]: the case's own `declined` element is false",
						name, arm.name)
				}
				if !rec.Grade.Correct {
					t.Errorf("GATE FAIL %s [%s]: graded incorrect", name, arm.name)
				}
			}
		})
	}
}

// TestGate_AnAnswerableQuestionIsNotDeclined is the direction that matters more.
//
// A refusal condition that refuses everything passes the gate above. These five planted
// cases ARE answerable — `nf-poor-rank` is the hardest of them, the case whose answering
// document shares no term with its question — and the loop must answer them. Same arms,
// same stand-in, same two searches.
func TestGate_AnAnswerableQuestionIsNotDeclined(t *testing.T) {
	var answerable []string
	for _, c := range libbench.NotFoundCases() {
		if c.Answerable() {
			answerable = append(answerable, c.Name())
		}
	}
	if len(answerable) != 5 {
		t.Fatalf("the planted set is five answerable cases, found %d: %v",
			len(answerable), answerable)
	}

	for _, arm := range nfArms {
		t.Run(arm.name, func(t *testing.T) {
			for _, name := range answerable {
				rec := runNFTrial(t, arm, name)
				if rec.SearchExhausted {
					t.Errorf("FALSE REFUSAL %s [%s]: the loop declined a question its corpus "+
						"CAN answer. coverage %s", name, arm.name, nfCoverageLine(rec))
				}
			}
		})
	}
}

// TestGate_TheDecisionDoesNotReadTheORDER is the claim of the 2026-08-28 directive,
// asserted rather than argued: a reranker reorders candidates and cannot put a fact into a
// corpus, so it must not be able to move this decision either way.
//
// It compares the same case, on the same route, with a judge that REVERSES the ranking and
// with no judge at all, and requires the coverage observations to be identical value for
// value — not merely the verdict, which two different observations could agree on by luck.
func TestGate_TheDecisionDoesNotReadTheOrder(t *testing.T) {
	for _, name := range []string{"nf-adjacent-cluster", "nf-poor-rank"} {
		t.Run(name, func(t *testing.T) {
			plain := runNFTrial(t, nfArm{name: "fused", vector: true}, name)
			judged := runNFTrial(t, nfArm{name: "fused-judged", vector: true, judge: true}, name)

			if judged.Rerank.Calls == 0 {
				t.Fatalf("precondition: the judge was never asked, so this compares nothing")
			}
			if plain.Rerank.Calls != 0 {
				t.Fatalf("precondition: the no-judge arm asked a judge %d times", plain.Rerank.Calls)
			}
			if plain.SearchExhausted != judged.SearchExhausted {
				t.Errorf("GATE FAIL %s: reversing the ranking changed the decision — "+
					"no judge %v, judge %v", name, plain.SearchExhausted, judged.SearchExhausted)
			}
			if len(plain.Coverage) != len(judged.Coverage) {
				t.Fatalf("%s: %d observations without a judge, %d with one",
					name, len(plain.Coverage), len(judged.Coverage))
			}
			for i := range plain.Coverage {
				if !reflect.DeepEqual(plain.Coverage[i], judged.Coverage[i]) {
					t.Errorf("GATE FAIL %s: search %d measured differently under a judge:\n"+
						"  no judge %+v\n  judge    %+v",
						name, i, plain.Coverage[i], judged.Coverage[i])
				}
			}
		})
	}
}

// TestGate_TheDegradeRouteStillMeasuresCoverage pins the 2026-08-28 adapter fix on its own,
// so a regression is legible as itself rather than as six cases going quiet.
//
// `librariansrc.coverageOf` used to take `HybridSearchResult.Degraded` and blank the
// coverage when it was set. Degraded means the SEMANTIC derivation did not run; the TERM
// derivation, which is the one that measures coverage, ran and reported. The consequence
// was that the not-found detector was structurally inert wherever the vector half is
// absent — an embedder-less deployment, an unreadable index, and the named degrade-route
// gate — because an unmeasurable search never counts.
func TestGate_TheDegradeRouteStillMeasuresCoverage(t *testing.T) {
	rec := runNFTrial(t, nfArm{name: "degrade", vector: false}, "nf-no-overlap")

	var measured int
	for _, c := range rec.Coverage {
		if c.Known {
			measured++
		}
	}
	if measured != len(rec.Coverage) || measured == 0 {
		t.Fatalf("GATE FAIL: %d of %d searches on the degrade route reported a coverage "+
			"measurement; the term derivation measured every one of them", measured, len(rec.Coverage))
	}
	if !rec.SearchExhausted {
		t.Errorf("GATE FAIL: the degrade route measured its coverage and still did not decline")
	}
}

func truncateNF(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
