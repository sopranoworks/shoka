package librariansrc_test

// TestDiagWideCrossEncoderRankingAgainstRequestTimeout is open.md item ER: RequestTimeout
// is now applied ONCE, at submission, to a caller's WHOLE wait. For chat and embedding that
// is strictly a tightening; for the cross-encoder ranking provider it is a real narrowing,
// because that provider issues N+1 sequential round trips (one per passage, plus a re-read
// of its first pair) inside ONE job, and all of them now have to fit inside one ceiling
// instead of each getting its own. This measures whether the deployment's configured
// request_timeout is enough for a WIDE ranking (tens of passages) at the widths the search
// path actually sends, against the real reranker `testdata/embedder.yaml` names.
//
// One run, against one deployment. manifest/never.md's *One deployment's shape is not the
// product's* governs the READING of the number (it settles nothing about the shipped
// default for a server family), and *Numbers and measurement* governs the reporting: this
// states what happened, not a rate.

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

func TestDiagWideCrossEncoderRankingAgainstRequestTimeout(t *testing.T) {
	cfg := gateBenchConfig(t)
	if cfg.RerankURL == "" {
		t.Skip("NOT CHECKED: this deployment's configuration names no rerank_url, so there is no cross-encoder to measure")
	}

	ranker, err := libbench.RankingService(cfg)
	if err != nil {
		t.Fatalf("DIAG FAIL: building the ranking service: %v", err)
	}

	const query = "How does the order handler validate a request before dispatching it?"
	const width = 60 // "a ranking of 60 passages" — the item's own example
	passages := make([]string, width)
	for i := range passages {
		passages[i] = fmt.Sprintf(
			"Passage %d of %d: a paragraph of realistic prose about order handling, retries, "+
				"validation and dispatch, padded to a representative chunk width so this "+
				"measures the same request shape the search path actually sends rather than "+
				"a handful of short strings. Filler content follows to reach a normal chunk "+
				"size: the handler receives a request, checks its shape, resolves the target "+
				"agent, and either dispatches it or returns a validation error naming what "+
				"failed and why, so a caller can correct it without guessing.", i, width)
	}

	ceiling := cfg.RequestTimeout
	if ceiling <= 0 {
		t.Fatalf("DIAG FAIL: the resolved config carries no request_timeout to measure against")
	}
	// A little headroom over the ceiling so a REAL expiry is observed as an error rather
	// than the test's own context racing the pool's.
	// DERIVED: from ceiling, the deployment's own configured request_timeout, which this diagnostic measures a wide
	// ranking against; the 30s is headroom so a real expiry is seen as the pool's error, not as this context's.
	ctx, cancel := context.WithTimeout(context.Background(), ceiling+30*time.Second)
	defer cancel()

	start := time.Now()
	scores, rerr := ranker.Rerank(ctx, query, passages)
	elapsed := time.Since(start)

	t.Logf("width=%d ceiling=%s elapsed=%s err=%v", width, ceiling, elapsed, rerr)
	if rerr != nil {
		t.Logf("MEASURED: a %d-passage cross-encoder ranking (N+1 = %d round trips) against "+
			"this deployment's own reranker did NOT complete inside request_timeout=%s: it "+
			"took at least %s before failing (%v). This is the real narrowing item ER names: "+
			"a ranking this wide on this server does not fit inside one caller-configured "+
			"ceiling any more.", width, width+1, ceiling, elapsed, rerr)
		return
	}
	if len(scores) != width {
		t.Fatalf("DIAG FAIL: got %d scores for %d passages", len(scores), width)
	}
	margin := ceiling - elapsed
	t.Logf("MEASURED: a %d-passage cross-encoder ranking (N+1 = %d round trips) against this "+
		"deployment's own reranker completed in %s against a %s ceiling — %s of margin "+
		"(%.1f%% of the ceiling spent). request_timeout is sufficient for this width on this "+
		"deployment.", width, width+1, elapsed, ceiling, margin, 100*float64(elapsed)/float64(ceiling))
}
