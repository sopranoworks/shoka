package librariansrc_test

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED from the campaign, not from a request. This is an OPT-IN DIAGNOSTIC: no scope runs
// it, it is started by hand with its own build tag or -run pattern, and what it drives is a
// live model over many trials rather than one call. So its budget is the product of two
// things the file itself states — how many trials it runs, and what one trial is bounded by,
// which is `librarian.request_timeout` (pkg/librarian/livecfg's DefaultRequestTimeout, 90 s
// by default, derived from the caller's patience). A budget of hours here is that product and
// not a ceiling anybody chose in the abstract.
//
// It is also the one class of wait in this tree that nothing else can bound: manifest's
// *Stopping* forbids cutting a live run short to find out how long it needed, and an operator
// who started a nine-hour sweep by hand is the only party entitled to end it.

// Does canonicalizing the judge's state make a BATCH score as stably as thirty separate
// calls? (2026-08-10 directive "is one pair still necessary")
//
// 54e7906 split the reranker into one request per pair because d09e40b measured a
// passage's score moving with its position in a batch. d6dab38 then named the chat
// model's quantity — the cached-prefix state the evaluation starts from — and answered it
// by displacing state, not by changing the request shape. If the judge's spread were the
// same state effect, a canonicalized batch would be as stable as thirty calls and thirty
// times cheaper. d09e40b's own record predicts the opposite: the position artefact was
// deterministic WITHIN a single request (two identical pairs in one request differ,
// reproducibly, across separate curl processes), which is a property displacement cannot
// reach. This probe measures it rather than arguing it: every d09e40b position
// measurement, each taken from a freshly canonicalized judge state, under two
// displacement shapes (the shipped one-pair CanonicalizeJudgeState, and four distinct
// 30-passage batches in case the displacement had to match the measured shape), with
// wall-clock costs for both request shapes beside them.
//
// INERT unless SHOKA_CEBATCH is set. Needs the cross-encoder endpoint and a COPY of a
// data directory; run nothing else against the backend while this runs.
//
//	SHOKA_CEBATCH=1 SHOKA_CEBATCH_URL=http://localhost:11444/v1/rerank \
//	  SHOKA_DIAG_DATA=/path/to/copy \
//	  go test ./internal/librariansrc/ -run TestCanonicalizedBatch -v -count=1 -timeout 20m

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestCanonicalizedBatch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCanonicalizedBatch")()
	if os.Getenv("SHOKA_CEBATCH") == "" {
		t.Skip("SHOKA_CEBATCH unset — endpoint measurement, not part of the gate")
	}
	url := slotEnv("SHOKA_CEBATCH_URL", diagRerankURL())
	model := os.Getenv("SHOKA_CEBATCH_MODEL")
	question := slotEnv("SHOKA_CEINDEP_QUESTION",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?")

	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()

	// The same realistic passage and companion field the d09e40b probe measures.
	s, corpus, _, _ := slotDiagCorpus(t)
	defer s.Close()
	hits, herr := corpus.Search(ctx, slotEnv("SHOKA_CEINDEP_QUERY", "Handler"), 30)
	require.NoError(t, herr)
	require.GreaterOrEqual(t, len(hits), 3, "need a field of candidates")
	field := make([]string, 0, 60)
	for len(field) < 60 {
		for _, h := range hits {
			field = append(field, landPassage(ctx, corpus, h))
		}
	}
	under := field[0]
	t.Logf("passage under test: %d bytes; field of %d", len(under), len(field))

	ce := crossEncoderService(t, url, model)
	n := func(i int) *int { return &i }

	// displace resets the judge's state before a measurement. "onepair" is the shipped
	// CanonicalizeJudgeState; "batch" sends four distinct 30-passage batches, in case
	// only a displacement in the measured shape could reach the relevant state.
	displace := func(kind string) time.Duration {
		start := time.Now()
		switch kind {
		case "onepair":
			require.NoError(t, libbench.CanonicalizeJudgeState(ctx, ce))
		case "batch":
			topics := []string{"harbour ledger", "alpine railway timetable", "glass kiln inventory", "tidal bore survey"}
			for _, topic := range topics {
				docs := make([]string, 30)
				for i := range docs {
					docs[i] = fmt.Sprintf("Passage %d recounting the %s at bureaucratic length.", i, topic)
				}
				_, _, derr := ceIndepPost(ctx, url, model, "displacing query about the "+topic, docs, n(30))
				require.NoError(t, derr)
			}
		}
		return time.Since(start)
	}

	// One measurement of the full d09e40b position matrix, every request from a freshly
	// displaced state. Returns the readings and the distinct-value count over a-e.
	type reading struct {
		name string
		val  float64
	}
	matrix := func(kind string) ([]reading, int, map[float64]int, bool, time.Duration, time.Duration) {
		at := func(size, idx int) float64 {
			displace(kind)
			docs := make([]string, size)
			copy(docs, field[1:])
			docs[idx] = under
			got, _, err := ceIndepPost(ctx, url, model, question, docs[:size], n(size))
			require.NoError(t, err)
			return got[idx]
		}
		displace(kind)
		aloneStart := time.Now()
		alone, _, err := ceIndepPost(ctx, url, model, question, []string{under}, n(1))
		require.NoError(t, err)
		aloneDur := time.Since(aloneStart)

		rs := []reading{
			{"alone", alone[0]},
			{"index 0 of 30", at(30, 0)},
			{"index 29 of 30", at(30, 29)},
			{"index 0 of 60", at(60, 0)},
			{"index 59 of 60", at(60, 59)},
		}
		distinct := map[float64]bool{}
		for _, r := range rs {
			distinct[r.val] = true
		}

		// Sixty copies of one passage in one request.
		displace(kind)
		repeated := make([]string, 60)
		for i := range repeated {
			repeated[i] = under
		}
		batchStart := time.Now()
		rep, _, err := ceIndepPost(ctx, url, model, question, repeated, n(60))
		require.NoError(t, err)
		batchDur := time.Since(batchStart)
		repDistinct := map[float64]int{}
		for _, v := range rep {
			repDistinct[v]++
		}

		// Two identical pairs in one request.
		displace(kind)
		twice, _, err := ceIndepPost(ctx, url, model, question, []string{under, under}, n(2))
		require.NoError(t, err)

		return rs, len(distinct), repDistinct, twice[0] == twice[1], aloneDur, batchDur
	}

	for _, kind := range []string{"onepair", "batch"} {
		t.Logf("\n=== displacement shape: %s ===", kind)
		canonDur := displace(kind)
		t.Logf("  displacement cost: %.2fs (4 requests)", canonDur.Seconds())
		for rep := 0; rep < 3; rep++ {
			rs, nd, repDistinct, twiceEqual, aloneDur, batchDur := matrix(kind)
			var parts []string
			for _, r := range rs {
				parts = append(parts, fmt.Sprintf("%s %.9f", r.name, r.val))
			}
			t.Logf("  rep %d: %s", rep, strings.Join(parts, " | "))
			t.Logf("  rep %d: distinct across positions: %d | 60-copies distinct values: %d | same pair twice equal: %v",
				rep, nd, len(repDistinct), twiceEqual)
			if len(repDistinct) > 1 {
				var vals []string
				for v, c := range repDistinct {
					vals = append(vals, fmt.Sprintf("%.9f x%d", v, c))
				}
				t.Logf("  rep %d: 60-copy values: %s", rep, strings.Join(vals, ", "))
			}
			t.Logf("  rep %d: one-pair call %.0fms | 60-batch call %.0fms", rep,
				float64(aloneDur.Milliseconds()), float64(batchDur.Milliseconds()))
			if nd == 1 && len(repDistinct) == 1 && twiceEqual {
				t.Logf("  rep %d: PROPERTY HOLDS from a canonicalized state", rep)
			} else {
				t.Logf("  rep %d: PROPERTY FAILS from a canonicalized state", rep)
			}
		}
	}

	// The shipped shape's cost on the same field, for §2.1: thirty sequential one-pair
	// calls against one 30-passage batch.
	displace("onepair")
	seqStart := time.Now()
	for i := 0; i < 30; i++ {
		_, _, err := ceIndepPost(ctx, url, model, question, []string{field[i]}, n(1))
		require.NoError(t, err)
	}
	seqDur := time.Since(seqStart)
	batchStart := time.Now()
	_, _, err := ceIndepPost(ctx, url, model, question, field[:30], n(30))
	require.NoError(t, err)
	oneBatch := time.Since(batchStart)
	t.Logf("\n=== cost, same 30 passages: 30 one-pair calls %.2fs (%.0fms/pair) vs one batch %.2fs",
		seqDur.Seconds(), float64(seqDur.Milliseconds())/30, oneBatch.Seconds())
}
