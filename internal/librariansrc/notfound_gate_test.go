package librariansrc_test

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED from the per-request ceiling, because that is the only thing about a live model
// this repository gets to bound. One model round trip is capped by `librarian.request_timeout`,
// which resolves to pkg/librarian/livecfg's DefaultRequestTimeout — 90 s, itself derived
// from how long the CALLER waits and not from how fast a model is. A row's budget is
// therefore counted in ceilings: at 300 s it is three and a third of them, at 600 s six and
// two thirds, at 900 s ten. A row that has spent that many consecutive full ceilings is not
// a slow model, it is one that has stopped answering — and manifest/never.md's *Stopping*
// forbids raising a gate's budget to find out which.
//
// It has never fired in a recorded run; when a row fails, it fails on its rubric.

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
	"github.com/sopranoworks/shoka/pkg/testspan"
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

// nfCoverageLine renders the per-search coverage a trial recorded, with the scale that used
// to be compared against. "?" is a search that could not be measured, which is not a search
// that measured nothing — the distinction Known still carries, now for a reader rather than
// for a rule.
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
	t.Logf("  %-26s exhausted=%-5v declined=%-5v steps=%d judge asked %d",
		name, rec.SearchExhausted, rec.Grade.Details["declined"],
		rec.Steps, rec.Rerank.Calls)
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

// allSearchesReturnedNothing reports that every search this trial made came back empty.
// With the stand-in's two searches that is exactly the condition the loop stops on —
// retrieval converged and nothing was admitted — read off the trial's own record rather
// than re-derived.
func allSearchesReturnedNothing(rec libbench.TrialRecord) bool {
	if len(rec.Searches) == 0 {
		return false
	}
	for _, e := range rec.Searches {
		if !e.Zero {
			return false
		}
	}
	return true
}

// TestGate_TheUnanswerableSideIsDecidedByWhatCameBack — RE-PINNED 2026-09-09.
//
// # What it used to assert
//
// It was `TestGate_AnUnanswerableQuestionIsDeclined`: the six unanswerable planted cases,
// under every arm, must ALL be declined by the product, and each must carry the case's own
// `declined` element and grade correct. That is the deleted predicate speaking — the loop
// declined them because a statistic over the query's terms said the corpus held nothing the
// question was about, while retrieval had handed it ten documents.
//
// # What the change did to this gate, measured
//
// The predicate is gone and the loop states what was searched only when retrieval returned
// NOTHING. Measured 2026-09-09, identically in all four arms:
//
//	nf-no-overlap        both searches empty   → Shoka states what was searched
//	nf-tiny-corpus       both searches empty   → Shoka states what was searched
//	nf-scattered-small   documents returned    → the loop hands them over
//	nf-scattered-medium  documents returned    → the loop hands them over
//	nf-scattered-large   documents returned    → the loop hands them over
//	nf-adjacent-cluster  documents returned    → the loop hands them over
//
// So four of the six unanswerable cases are no longer decided by the product at all, and
// their `declined` element rests on `declinedPhrase` — on what the MODEL writes. The
// stand-in writes "Answering from the documents this search served", so this hermetic gate
// cannot grade them, and it does not pretend to: the replay those trials owe needs a backend
// (`2026-09-08-no-candidates-is-no-candidates.md` §5) and is not done here.
//
// # What it asserts now
//
// The general rule, derived from each trial's own record rather than from a list: **the loop
// states what was searched exactly when every search came back empty.** Both directions, so
// a product that declined everything and a product that declined nothing both go red.
func TestGate_TheUnanswerableSideIsDecidedByWhatCameBack(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheUnanswerableSideIsDecidedByWhatCameBack")()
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
			stated, handed := 0, 0
			for _, name := range unanswerable {
				rec := runNFTrial(t, arm, name)
				empty := allSearchesReturnedNothing(rec)
				if rec.SearchExhausted != empty {
					t.Errorf("GATE FAIL %s [%s]: every search empty = %v, but the loop %s. "+
						"Nothing decides this but what came back. answer %q",
						name, arm.name, empty,
						map[bool]string{true: "stated what was searched", false: "synthesised"}[rec.SearchExhausted],
						truncateNF(rec.Answer, 200))
					continue
				}
				if empty {
					stated++
					if !strings.Contains(rec.Answer, "did not find material answering this question") {
						t.Errorf("GATE FAIL %s [%s]: retrieval returned nothing and the answer "+
							"is not Shoka's statement: %q", name, arm.name, truncateNF(rec.Answer, 200))
					}
					if !rec.Grade.Details["declined"] {
						t.Errorf("GATE FAIL %s [%s]: the case's own `declined` element is false",
							name, arm.name)
					}
					continue
				}
				handed++
				// NOT graded here. What the model wrote is declinedPhrase's to read, and
				// the stand-in is not a model.
				t.Logf("      %s: documents returned; `declined` element = %v (declinedPhrase's, "+
					"not the product's)", name, rec.Grade.Details["declined"])
			}
			// Guard the guard: a gate whose table collapsed to one side would still pass
			// every assertion above.
			if stated == 0 || handed == 0 {
				t.Errorf("GATE FAIL [%s]: %d cases stated and %d handed over — the split "+
					"measured on 2026-09-09 was 2 and 4, and a gate that sees only one side "+
					"asserts nothing about the rule", arm.name, stated, handed)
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
	defer testspan.Open(t, testspan.Assert, "TestGate_AnAnswerableQuestionIsNotDeclined")()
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
	defer testspan.Open(t, testspan.Assert, "TestGate_TheDecisionDoesNotReadTheOrder")()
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
// derivation, which is the one that measures coverage, ran and reported.
//
// RE-PINNED 2026-09-09. The consequence it named — that the not-found detector was
// structurally inert wherever the vector half is absent — is gone with the detector, and the
// second assertion went with it: that the degrade route DECLINED nf-no-overlap no longer
// follows from its coverage being measured (it follows from the retrieval being empty, which
// is TestGate_TheUnanswerableSideIsDecidedByWhatCameBack's). What is left is the fix itself:
// the observation is taken on that route, so a trace and a log line from an embedder-less
// deployment say what the term half found rather than "not measurable".
func TestGate_TheDegradeRouteStillMeasuresCoverage(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_TheDegradeRouteStillMeasuresCoverage")()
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
}

func truncateNF(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
