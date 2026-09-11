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

// A gate can say whether the ranking judge was asked, and whether it refused.
//
// # The silence this closes
//
// `f2c00758` made a judge that stops answering a `Warn` carrying `calls` and `degraded`,
// on the argument that "a configured judge that silently stopped answering is
// indistinguishable from one that was never configured". Running the twelve on 2026-08-28
// established that the fix had landed in a harness that could not hear it: the store's
// logger is `slog.DiscardHandler` unless something sets one and `libbench` set none, and
// `TrialRecord` carried no rerank field — so the five gates that rank with a cross-encoder
// had two independent reasons they could not say whether the judge was reached, and the
// run's report had to record that the absence of the Warn was evidence of nothing
// (reports/2026-08-28-the-twelve-again.md §3.1).
//
// This is the pin for the closure. It is a MECHANISM gate and it runs in the ordinary
// suite: no SHOKA_CONFIG, no credential, no endpoint. The judge is a stand-in, because the
// state being pinned — "the judge refused" — is one no live endpoint can be asked to enter
// on demand, and a gate that cannot produce a state cannot pin what happens in it.
//
// # What it does NOT assert
//
// Any ranking. An order produced by a stand-in judge is a statement about the stand-in;
// `TestLibrarianGate_CrossEncoderOrderIsItsScoresOrder` is where the real judge's order is
// asserted and it stays on the ladder.

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// refusingJudge is a ranking SERVICE that will not answer — the endpoint that is configured,
// reachable at wiring time, and returning an error by the time a search asks it.
type refusingJudge struct{ asked atomic.Int64 }

func (j *refusingJudge) Rerank(_ context.Context, _ string, _ []string) ([]float64, error) {
	j.asked.Add(1)
	return nil, errors.New("pinned refusal: the reranker would not answer")
}

// answeringJudge is a ranking service that scores by position, descending, which is the
// fused order restated. It
// asserts nothing about ranking; it exists so the refusal column is pinned against a run
// where the judge was asked the same number of times and did NOT refuse.
type answeringJudge struct{ asked atomic.Int64 }

func (j *answeringJudge) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	j.asked.Add(1)
	out := make([]float64, len(passages))
	for i := range passages {
		out[i] = float64(len(passages) - i)
	}
	return out, nil
}

// judgeTrial runs one hermetic trial with the given judge and returns what the record says
// about it, beside what the judge itself counted.
func judgeTrial(t *testing.T, name string, judge libbench.StandIn) libbench.TrialRecord {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()

	cfg := standInConfig(name, true)
	c := libbench.Cases["temporal-same-day"]
	judge.Client = &libbench.ServedReader{Query: c.Question(), Limit: 10}
	judge.Embedder = libbench.HashEmbedder{}

	rec := libbench.RunTrialWithStandIn(ctx, cfg, c, judge)
	if rec.Excluded {
		t.Fatalf("GATE FAIL %s: trial did not complete: %s", name, rec.Error)
	}
	return rec
}

// TestGate_ARefusingJudgeIsOnTheTrialRecord is the pin.
//
// BREAK AND RESTORE (2026-08-28 §1): with `s.SetLogger(slog.New(env.judge))` removed from
// buildCorpusStore, so the store is silent again as it was —
//
//	--- FAIL: TestGate_ARefusingJudgeIsOnTheTrialRecord/it_refused
//	    Error: the judge was asked 4 times and refused every time, and the trial record
//	    says it was asked 0 times
func TestGate_ARefusingJudgeIsOnTheTrialRecord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_ARefusingJudgeIsOnTheTrialRecord")()
	t.Run("it refused", func(t *testing.T) {
		j := &refusingJudge{}
		rec := judgeTrial(t, "judge-refusal-gate", libbench.StandIn{Judge: search.Sending(j)})

		asked := j.asked.Load()
		if asked == 0 {
			t.Fatalf("FIXTURE: the search path never reached the judge, so this test is "+
				"asserting nothing. searches=%d", len(rec.Searches))
		}
		if rec.Rerank.Calls == 0 {
			t.Errorf("the judge was asked %d times and refused every time, and the trial "+
				"record says it was asked %d times. The store reports a refusal at Warn; "+
				"whoever is listening is not.", asked, rec.Rerank.Calls)
		}
		if rec.Rerank.Refusals == 0 {
			t.Errorf("the judge refused %d times and the record counts %d refusals — the "+
				"fact f2c00758 exists to make visible is discarded again", asked, rec.Rerank.Refusals)
		}
		if rec.Rerank.Error == "" {
			t.Errorf("the record carries no cause for the refusal; a gate that fails on this " +
				"has to say why it failed")
		}
		t.Logf("judge asked %d, record: calls=%d refusals=%d error=%q",
			asked, rec.Rerank.Calls, rec.Rerank.Refusals, rec.Rerank.Error)
	})

	t.Run("it answered", func(t *testing.T) {
		j := &answeringJudge{}
		rec := judgeTrial(t, "judge-answering-gate", libbench.StandIn{Judge: search.Sending(j)})

		if j.asked.Load() == 0 {
			t.Fatalf("FIXTURE: the search path never reached the judge")
		}
		if rec.Rerank.Calls == 0 {
			t.Errorf("the judge answered %d times and the record says it was never asked; "+
				"a column that is empty whatever happened is not a measurement", j.asked.Load())
		}
		if rec.Rerank.Refusals != 0 {
			t.Errorf("the record counts %d refusals against a judge that answered every "+
				"time — the column reports a refusal on any call at all", rec.Rerank.Refusals)
		}
		if !rec.Rerank.Asked() {
			t.Errorf("Asked() is false on a record with %d calls", rec.Rerank.Calls)
		}
		t.Logf("judge asked %d, record: calls=%d refusals=%d",
			j.asked.Load(), rec.Rerank.Calls, rec.Rerank.Refusals)
	})
}
