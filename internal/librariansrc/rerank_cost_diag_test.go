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

// What the two 2026-08-11 client changes COST, measured rather than computed.
//
// Two claims have been made arithmetically and never timed:
//
//   - `9b8177b`'s verification re-read turns 30 requests per ranking into 31, "about
//     +0.12 s per search at the recorded ~119 ms per pair".
//   - the serialisation gate adds nothing when rankings are already sequential, and turns
//     concurrent rankings into queued ones.
//
// An arithmetic estimate of a network cost is a guess with a decimal point on it: it
// assumes per-pair latency is constant, that the 31st request costs what the 1st did, and
// that no per-request overhead exists outside the model. This measures all three against
// an endpoint that is ALREADY RUNNING. It never starts, stops or inspects one, and it
// reads no `/props`.
//
// BEFORE is a bare 30-pair loop in the pre-`9b8177b` shape; AFTER is the shipped client,
// whose 31st request is the verification re-read and whose ranking passes through the
// gate. Both send byte-identical passages to the same endpoint in the same process, and
// the two are ALTERNATED so that a drift in the endpoint's load lands on both arms rather
// than on whichever ran second.
//
// INERT unless SHOKA_RERANK_COST is set.
//
//	SHOKA_RERANK_COST=1 SHOKA_RERANK_COST_URL=http://localhost:11444/v1/rerank \
//	  go test ./internal/librariansrc/ -run TestRerankCost -v -count=1 -timeout 30m

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// costCandidates and costChars mirror the shipped reranker's candidate count and passage
// size (pkg/librarian/rerank.go), because a per-search cost measured on some other shape
// is not the cost of a search.
const (
	costCandidates = 30
	costChars      = 700
)

const costQuery = "which document records the tidal survey and the ferry berth allocation"

// costPassages builds deterministic passages of the shipped size. They need not be a real
// corpus — what is being timed is the request count and the pair size, and a synthetic
// passage of the right length exercises both without depending on a data copy.
func costPassages(n int) []string {
	filler := "harbour ledger alpine railway timetable glass kiln inventory tidal bore survey " +
		"quay warehouse manifest lighthouse keeper roster ferry berth allocation notice " +
		"cornice bracket schedule lantern glazing report dredger rota winch maintenance "
	out := make([]string, n)
	for i := range out {
		head := fmt.Sprintf("document %02d. ", i)
		body := strings.Repeat(filler, 1+costChars/len(filler))
		out[i] = (head + body)[:costChars]
	}
	return out
}

// costScoreOne is the pre-`9b8177b` request: one pair, no verification, no gate. It is
// spelled out here rather than borrowed so the BEFORE arm cannot drift when the shipped
// client changes — that is exactly the comparison being made.
func costScoreOne(ctx context.Context, client *http.Client, url, query, passage string) error {
	buf, err := json.Marshal(map[string]any{"query": query, "documents": []string{passage}, "top_n": 1})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("status %d: %.120s", resp.StatusCode, raw)
	}
	return nil
}

// costStats reports the shape of a sample rather than only its mean: a mean alone cannot
// distinguish "every search cost this" from "one search stalled".
type costStats struct {
	n              int
	mean, min, max time.Duration
	median         time.Duration
}

func costSummarise(d []time.Duration) costStats {
	if len(d) == 0 {
		return costStats{}
	}
	s := append([]time.Duration(nil), d...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	total := time.Duration(0)
	for _, v := range s {
		total += v
	}
	return costStats{
		n: len(s), mean: total / time.Duration(len(s)),
		min: s[0], max: s[len(s)-1], median: s[len(s)/2],
	}
}

func (c costStats) String() string {
	return fmt.Sprintf("n=%d mean=%.3fs median=%.3fs min=%.3fs max=%.3fs",
		c.n, c.mean.Seconds(), c.median.Seconds(), c.min.Seconds(), c.max.Seconds())
}

func TestRerankCost(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankCost")()
	if os.Getenv("SHOKA_RERANK_COST") == "" {
		t.Skip("SHOKA_RERANK_COST unset — endpoint measurement, not part of the gate")
	}
	url := os.Getenv("SHOKA_RERANK_COST_URL")
	require.NotEmpty(t, url, "SHOKA_RERANK_COST_URL must name an ALREADY-RUNNING endpoint")

	rounds := slotsInt("SHOKA_RERANK_COST_ROUNDS", 5)
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Minute)
	defer cancel()

	passages := costPassages(costCandidates)
	ce := crossEncoderService(t, url, "")
	require.NotNil(t, ce)
	plain := &http.Client{Timeout: 5 * time.Minute, Transport: testspan.Transport(t, "plain", nil)}

	// One pair on its own, so the per-request figure the arithmetic used is measured here
	// too rather than carried over from another day's report.
	var pair []time.Duration
	for i := 0; i < 10; i++ {
		start := time.Now()
		require.NoError(t, costScoreOne(ctx, plain, url, costQuery, passages[0]))
		pair = append(pair, time.Since(start))
	}
	one := costSummarise(pair)
	t.Logf("ONE PAIR       %s", one)

	var before, after []time.Duration
	refused := 0
	for r := 0; r < rounds; r++ {
		start := time.Now()
		for _, p := range passages {
			require.NoError(t, costScoreOne(ctx, plain, url, costQuery, p))
		}
		before = append(before, time.Since(start))

		start = time.Now()
		_, err := ce.Rerank(ctx, costQuery, passages)
		elapsed := time.Since(start)
		if errors.Is(err, llm.ErrJudgeNotReproducible) {
			// A refusal still paid for all 31 requests, so it is a valid cost sample and
			// an invalidating condition for nothing but the score.
			refused++
		} else {
			require.NoError(t, err)
		}
		after = append(after, elapsed)
	}

	b, a := costSummarise(before), costSummarise(after)
	t.Logf("BEFORE  %d pairs, no verification, no gate: %s", costCandidates, b)
	t.Logf("AFTER   %d pairs + verification, gated:     %s", costCandidates, a)
	t.Logf("ADDED   mean %+.3fs per search (%+.1f%%), median %+.3fs; refusals %d of %d",
		(a.mean - b.mean).Seconds(), 100*float64(a.mean-b.mean)/float64(b.mean),
		(a.median - b.median).Seconds(), refused, rounds)
	t.Logf("        one measured pair costs %.3fs, so the arithmetic estimate of the added "+
		"request is %+.3fs", one.mean.Seconds(), one.mean.Seconds())

	// What the gate costs when rankings are concurrent: the same total work, queued. The
	// number that matters to a caller is its OWN latency, so both are reported.
	conc := slotsInt("SHOKA_RERANK_COST_CONCURRENT", 4)
	each := make([]time.Duration, conc)
	concRefused := 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	wallStart := time.Now()
	for i := 0; i < conc; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			start := time.Now()
			_, err := ce.Rerank(ctx, costQuery, passages)
			each[i] = time.Since(start)
			if errors.Is(err, llm.ErrJudgeNotReproducible) {
				mu.Lock()
				concRefused++
				mu.Unlock()
			}
		}(i)
	}
	wg.Wait()
	wall := time.Since(wallStart)
	e := costSummarise(each)
	t.Logf("GATED   %d rankings issued at once: wall %.3fs total, per-ranking %s, refusals %d",
		conc, wall.Seconds(), e, concRefused)
	t.Logf("        %d sequential rankings would be %.3fs; the gate makes the concurrent case "+
		"cost that, and the last caller waits for it",
		conc, float64(conc)*a.mean.Seconds())

	fmt.Fprintf(os.Stderr, "COST before=%.3fs after=%.3fs added=%+.3fs pair=%.3fs gatedwall=%.3fs\n",
		b.mean.Seconds(), a.mean.Seconds(), (a.mean - b.mean).Seconds(), one.mean.Seconds(), wall.Seconds())
}
