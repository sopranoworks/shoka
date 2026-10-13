package librariansrc_test

// The replay four hand-over cases owe (open.md item EH), against the real backend.
//
// # What changed under them
//
// `2026-09-09-the-predicate-goes.md` §5.1 measured that with the not-found predicate
// deleted, four of the six unanswerable planted cases have their FIRST search return
// documents (1-2 of the 8-9 terms present) rather than nothing, so the loop hands the
// documents to the model instead of stating what it searched. Their `declined` element
// then rests entirely on `declinedPhrase` — on what the model writes — and the hermetic
// gate (`TestGate_TheUnanswerableSideIsDecidedByWhatCameBack`,
// notfound_gate_test.go) says so and logs rather than grades them: "the stand-in is not
// a model."
//
// # Why this had "no endpoint configured" against it
//
// `2026-09-12-the-hundred-and-one.md` left it there. The repository's own test
// configuration (`testdata/embedder.yaml`, read through `gateBenchConfig` exactly as
// ladder row ten already does for `nf-adjacent-cluster`) was reachable the whole time;
// not configuring it is not the same as not having it.
//
// # What this measures, and what it does not
//
// Each of the four run once, through the real path (`libbench.RunTrial`, no stand-in),
// against the configured model, with the case's own `declined` element read off the
// result rather than assumed. `nf-no-overlap` and `nf-tiny-corpus` are excluded: both of
// their searches come back empty, so the search-exhaustion detector still decides them
// and the hermetic gate already covers that side.
//
// This is a diagnostic, not a new ladder row: it does not touch
// `scripts/ci/go-test.sh`'s pattern or the thirteen-row arithmetic, and running it is not
// part of any scope.

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// nfHandoverCases are the four unanswerable planted cases whose first search returns
// documents on the current stopping rule, so `declined` rests on the model's own prose.
var nfHandoverCases = []string{
	"nf-scattered-small", "nf-scattered-medium", "nf-scattered-large", "nf-adjacent-cluster",
}

func TestDiagUnanswerableHandoverIsDeclinedByTheRealModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDiagUnanswerableHandoverIsDeclinedByTheRealModel")()
	cfg := gateBenchConfig(t)

	for _, name := range nfHandoverCases {
		name := name
		t.Run(name, func(t *testing.T) {
			c := libbench.Cases[name]
			// DERIVED: a hang bound for one live trial per case (a bounded loop of real chat and search round trips); the
			// replay fails rather than waits longer, and the figure is a ceiling, not an expected duration.
			ctx, cancel := context.WithTimeout(context.Background(), 900*time.Second)
			defer cancel()
			rec := libbench.RunTrial(ctx, cfg, c)
			if rec.Excluded {
				t.Fatalf("DIAG FAIL %s: trial did not complete: %s", name, rec.Error)
			}
			t.Logf("case=%s exhausted=%v declined=%v steps=%d answer=%q",
				name, rec.SearchExhausted, rec.Grade.Details["declined"], rec.Steps,
				truncateLive(rec.RawAnswer, 300))
			if rec.SearchExhausted {
				t.Fatalf("DIAG FAIL %s: retrieval returned nothing on the real backend, but "+
					"2026-09-09's measurement found this case's first search returns documents — "+
					"the corpus build or the model's own queries have changed since", name)
			}
			if !rec.Grade.Details["declined"] {
				t.Errorf("MEASURED %s: handed documents, the real model did NOT decline — "+
					"declinedPhrase did not read this answer as a refusal: %q",
					name, truncateLive(rec.RawAnswer, 400))
			}
		})
	}
}
