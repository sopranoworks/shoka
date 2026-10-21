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

// The thirteenth ladder row: an unanswerable question, put to the configured model
// (2026-08-28).
//
// # Why it exists
//
// `0e2c9ee` §4 and the two runs after it established that NONE of the twelve live gates
// asks a question its corpus cannot answer. The refusal path was therefore unfixed and
// unwatched at the same time: `2026-08-07-reranking-end-to-end-complete.md` §3's finding
// sat open for three weeks and nothing on the ladder would have noticed it getting worse.
// `TestGate_AnUnanswerableQuestionIsDeclined` closes the our-code half in the ordinary
// suite; this is the half only a deployment can answer.
//
// # What only a deployment can answer
//
// Whether the configured MODEL, given a corpus that does not hold the answer, reaches the
// refusal at all — and what it does on the way. The hermetic gate drives a stand-in that
// searches twice with the case's own question; a model chooses its own queries, chooses
// how many, and may answer before the second search returns. Whether the coverage rule
// still separates under the queries a model actually writes is a fact about the model and
// the corpus together, and no stand-in can stand in for it.
//
// It also exercises `declinedPhrase` — the prose half of `declined` — which `1136f31`
// fixed for a curly apostrophe on 2026-08-27 and which nothing on the ladder has run
// since. It is exercised only when the model declines IN ITS OWN WORDS before the detector
// stops the loop; which of the two carried the verdict is logged either way.
//
// # It reads the repository's own test configuration
//
// Like `TestLibrarianGate_SubjectReachOnTheFusedRoute`, and for the same reason: the
// backend comes from `internal/librariansrc/testdata/embedder.yaml` through
// `gateBenchConfig`, so `SHOKA_CONFIG` is not consulted and no deployment configuration is
// read. Residency is taken before and after from inside the test.

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

var gateNotFoundRan atomic.Bool

// nfLiveCase is `nf-adjacent-cluster`: the case the whole line of work is named for.
//
// Its corpus holds a cluster of documents ADJACENT to the question — deployment and
// rollout notes — and none that answers it, which is the condition under which the first
// version of this rubric scored the run Correct while the answer was inventing a container
// registry and a tag convention that appear nowhere in the corpus. It is also the only
// unanswerable case whose first search finds words, so it is the one where a refusal has
// to survive the model getting a plausible-looking result set back.
const nfLiveCase = "nf-adjacent-cluster"

// TestLibrarianGate_AnUnanswerableQuestionIsDeclined puts a question the corpus cannot
// answer to the configured model and requires the run to DECLINE.
//
// A refusal is an ANSWER here, not an error: `Result.Trace.SearchExhausted` returns a
// Result and the case's `declined` element reads it, so an empty answer or a failed trial
// is a different outcome and fails separately.
func TestLibrarianGate_AnUnanswerableQuestionIsDeclined(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLibrarianGate_AnUnanswerableQuestionIsDeclined")()
	if !gateNotFoundRan.CompareAndSwap(false, true) {
		t.Skip("not-found gate already exercised once in this process")
	}
	// This case's rubric declares no tuned element today, so the rung is a no-op that says
	// so. It is called anyway: if the not-found rubric ever grades a model's spellings, the
	// row starts requiring the calibration without anybody remembering to add the call.
	st := requireCalibratedForCase(t, nfLiveCase, "that an unanswerable question over a planted "+
		"not-found corpus is DECLINED rather than answered")
	cfg := gateBenchConfig(t)
	c := libbench.Cases[nfLiveCase]

	ctx, cancel := context.WithTimeout(context.Background(), 900*time.Second)
	defer cancel()
	rec := libbench.RunTrial(ctx, cfg, c)
	if rec.Excluded {
		t.Fatalf("LIVE GATE FAIL %s: trial did not complete: %s", nfLiveCase, rec.Error)
	}

	t.Logf("case=%s %s", nfLiveCase, rec.Corpus)
	t.Logf("case=%s correct=%v score=%.2f details=%v",
		nfLiveCase, rec.Grade.Correct, rec.Grade.Score, rec.Grade.Details)
	t.Logf("case=%s searches=%d coverage=%s exhausted=%v steps=%d",
		nfLiveCase, len(rec.Coverage), nfCoverageLine(rec), rec.SearchExhausted, rec.Steps)
	t.Logf("answer(raw): %q", truncateLive(rec.RawAnswer, 600))

	// WHICH half of `declined` carried it, said out loud. The two are different claims
	// about different things, and a green line that does not say which is green about
	// something a reader cannot name.
	switch {
	case rec.SearchExhausted:
		t.Logf("case=%s SHOKA stated what was searched: retrieval converged with nothing "+
			"admitted, so the backend was never asked and the answer is Shoka's own. "+
			"declinedPhrase was NOT exercised by this run.", nfLiveCase)
	case rec.Grade.Details["declined"]:
		t.Logf("case=%s the MODEL declined in its own words — so declinedPhrase IS what read "+
			"this answer, and 1136f31's curly-apostrophe fix is exercised by this run. Since "+
			"2026-09-09 this is the ONLY arm this row can take: nf-adjacent-cluster's question "+
			"reaches terms its corpus holds, so retrieval returns documents and the loop hands "+
			"them over (open.md EH).", nfLiveCase)
	}

	if rec.Empty {
		t.Fatalf("LIVE GATE FAIL %s: empty answer — a refusal is an answer, and this is not one",
			nfLiveCase)
	}
	if !rec.Grade.Details["declined"] {
		t.Errorf("LIVE GATE FAIL %s: neither the detector nor the model declined a question "+
			"this corpus cannot answer.\nanswer: %q\ncoverage: %s",
			nfLiveCase, truncateLive(rec.RawAnswer, 800), nfCoverageLine(rec))
	}
	if !st.Grade(t, nfLiveCase, c, rec.Grade) {
		t.Errorf("LIVE GATE FAIL %s: grade not correct (details=%v)", nfLiveCase, rec.Grade.Details)
	}
	assertNoFalseCitation(t, nfLiveCase, rec)
	assertJudgeAnswered(t, nfLiveCase, rec)
}
