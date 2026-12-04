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

// Does this cross-encoder score a pair independently of the batch? (2026-08-08)
//
// A cross-encoder is a fixed function of one (query, passage) pair: the batch dimension
// exists to amortise the forward pass, and nothing in pair N's arithmetic may reach pair M.
// Shoka's reranker relies on that — it sends up to 30 candidates in one request and orders
// them by the scores that come back, which is only meaningful if each score belongs to its
// own pair.
//
// This probe states, for whatever endpoint is configured, which of five independence
// properties it actually satisfies. It exists because the property was assumed for a week
// and then quietly violated: 2026-08-08 measured the same pair scoring −2.913695335 alone,
// −2.909044504 among ten and −2.910993576 among sixty, and 22c1079 attributed that to "the
// batch shape" from SCORES ALONE without ever printing the payloads. Printing them is what
// settled it, so this probe prints them.
//
// It is a PROBE, not a gate. The endpoint measured on 2026-08-08 FAILS property 3, and that
// failure is a recorded finding rather than a broken build — see
// design/2026-08-08-rejected-mechanisms.md and
// reports/2026-08-08-same-pair-same-score-complete.md. Run it against a new endpoint, or a
// new model, before trusting a score comparison from it.
//
// INERT unless SHOKA_CEINDEP is set. It reads a COPY of a data directory only to obtain a
// realistic passage; a hand-written string would not exercise the tokeniser the same way.
//
//	SHOKA_CEINDEP=1 SHOKA_CEINDEP_URL=http://localhost:11444/v1/rerank \
//	  SHOKA_CEINDEP_MODEL=<model> SHOKA_DIAG_DATA=/copy/data \
//	  go test ./internal/librariansrc/ -run TestCrossEncoderIndependence -v -count=1 -timeout 20m

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// ceIndepReply is the /v1/rerank response shape, kept minimal on purpose: the probe reads
// scores and nothing else.
type ceIndepReply struct {
	Results []struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	} `json:"results"`
	Error any `json:"error"`
}

// ceIndepPost sends one request and returns index -> score, plus the exact bytes sent, so a
// claim about what was sent is evidence rather than a description of it.
func ceIndepPost(ctx context.Context, url, model, query string, docs []string, topN *int) (map[int]float64, []byte, error) {
	body := map[string]any{"query": query, "documents": docs}
	if model != "" {
		body["model"] = model
	}
	if topN != nil {
		body["top_n"] = *topN
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(buf))
	if err != nil {
		return nil, buf, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return nil, buf, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, buf, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var reply ceIndepReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, buf, fmt.Errorf("unparseable reply: %v", err)
	}
	if reply.Error != nil {
		return nil, buf, fmt.Errorf("backend error: %v", reply.Error)
	}
	out := make(map[int]float64, len(reply.Results))
	for _, r := range reply.Results {
		out[r.Index] = r.Score
	}
	return out, buf, nil
}

func TestCrossEncoderIndependence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoderIndependence")()
	if os.Getenv("SHOKA_CEINDEP") == "" {
		t.Skip("SHOKA_CEINDEP unset — endpoint probe, not part of the gate")
	}
	url := os.Getenv("SHOKA_CEINDEP_URL")
	require.NotEmpty(t, url, "SHOKA_CEINDEP_URL must address the cross-encoder")
	model := os.Getenv("SHOKA_CEINDEP_MODEL")
	question := slotEnv("SHOKA_CEINDEP_QUESTION",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?")

	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()

	// A realistic passage and a realistic field of companions, taken from the corpus the
	// reranker actually serves.
	s, corpus, _, _ := slotDiagCorpus(t)
	defer s.Close()
	hits, herr := corpus.Search(ctx, slotEnv("SHOKA_CEINDEP_QUERY", "Handler"), 30)
	require.NoError(t, herr)
	require.GreaterOrEqual(t, len(hits), 3, "need a field of candidates")
	field := make([]string, 0, len(hits))
	for _, h := range hits {
		field = append(field, landPassage(ctx, corpus, h))
	}
	under := field[0]
	t.Logf("passage under test: %d bytes, %d chars", len(under), len([]rune(under)))
	t.Logf("field: %d passages from the live ranking", len(field))

	n := func(i int) *int { return &i }
	pass, fail := 0, 0
	report := func(prop string, ok bool, detail string) {
		if ok {
			pass++
			t.Logf("  PASS  %-46s %s", prop, detail)
			return
		}
		fail++
		t.Logf("  FAIL  %-46s %s", prop, detail)
	}

	// 1. Determinism: identical bytes, identical response.
	var first map[int]float64
	same := true
	for i := 0; i < 3; i++ {
		got, _, err := ceIndepPost(ctx, url, model, question, field, n(len(field)))
		require.NoError(t, err)
		if i == 0 {
			first = got
			continue
		}
		for k, v := range got {
			if first[k] != v {
				same = false
			}
		}
	}
	report("1. identical request -> identical response", same,
		fmt.Sprintf("%d passages, 3 calls", len(field)))

	// 2. Neighbour independence: the companion's content must not move the score.
	alone, _, err := ceIndepPost(ctx, url, model, question, []string{under}, n(1))
	require.NoError(t, err)
	withA, _, err := ceIndepPost(ctx, url, model, question, []string{under, field[1]}, n(2))
	require.NoError(t, err)
	withB, _, err := ceIndepPost(ctx, url, model, question, []string{under, "x"}, n(2))
	require.NoError(t, err)
	report("2. score independent of the NEIGHBOUR's content", withA[0] == withB[0],
		fmt.Sprintf("beside a real passage %.9f, beside \"x\" %.9f", withA[0], withB[0]))

	// 3. THE SHARPEST TEST: the same passage twice in one request. Two identical pairs must
	// score identically, and no client can influence this — it is one request.
	twice, buf, err := ceIndepPost(ctx, url, model, question, []string{under, under}, n(2))
	require.NoError(t, err)
	report("3. same pair twice in ONE request -> same score", twice[0] == twice[1],
		fmt.Sprintf("index 0 %.9f, index 1 %.9f (request %d bytes)", twice[0], twice[1], len(buf)))

	// 4. Position independence across a batch: the same passage at every position.
	repeated := make([]string, len(field))
	for i := range repeated {
		repeated[i] = under
	}
	rep, _, err := ceIndepPost(ctx, url, model, question, repeated, n(len(repeated)))
	require.NoError(t, err)
	distinct := map[float64]int{}
	for _, v := range rep {
		distinct[v]++
	}
	report("4. same pair at every position -> one score", len(distinct) == 1,
		fmt.Sprintf("%d distinct values among %d identical pairs", len(distinct), len(repeated)))

	// 5. Batch-size independence: alone and among many.
	report("5. score independent of the BATCH SIZE", alone[0] == first[0],
		fmt.Sprintf("alone %.9f, among %d %.9f", alone[0], len(field), first[0]))

	t.Logf("\n  %d of %d independence properties hold at %s", pass, pass+fail, url)
	if fail > 0 {
		t.Logf("  A violated property means scores from DIFFERENT positions are not comparable.")
		t.Logf("  Shoka's exposure is bounded by the margins it decides on: measure the")
		t.Logf("  rank-3/rank-4 score gap against the spread reported above before trusting")
		t.Logf("  a one-place difference in a ranking table.")
	}
}

// TestCrossEncoderClientPositionIndependence is the 2026-08-10 directive's first
// acceptance test, run against the SHIPPED client rather than the raw endpoint: a
// passage scored alone, at index 0, at index 29 and at index 59 of what would have been
// a batch must produce ONE number.
//
// The raw endpoint fails this (TestCrossEncoderIndependence properties 3–5, eb5b29a);
// the client passes it because it no longer gives the server a batch to vary by — every
// pair travels in its own request. So this test is the fix's proof, the probe above is
// the defect's record, and both stay runnable against any endpoint.
//
// INERT unless SHOKA_CEINDEP is set; same environment as the probe.
func TestCrossEncoderClientPositionIndependence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoderClientPositionIndependence")()
	if os.Getenv("SHOKA_CEINDEP") == "" {
		t.Skip("SHOKA_CEINDEP unset — endpoint probe, not part of the gate")
	}
	url := os.Getenv("SHOKA_CEINDEP_URL")
	require.NotEmpty(t, url, "SHOKA_CEINDEP_URL must address the cross-encoder")
	ce := crossEncoderService(t, url, os.Getenv("SHOKA_CEINDEP_MODEL"))
	require.NotNil(t, ce)
	question := slotEnv("SHOKA_CEINDEP_QUESTION",
		"Is the Handler agent selectable per Order, or is it a single fixed configuration?")

	ctx, cancel := context.WithTimeout(context.Background(), 18*time.Minute)
	defer cancel()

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

	// The passage under test alone, then inside 30- and 60-candidate sets at the first
	// and last index of each — the positions eb5b29a measured the batch artefact at.
	at := func(size, idx int) float64 {
		docs := make([]string, size)
		copy(docs, field[1:])
		docs[idx] = under
		scores, err := ce.Rerank(ctx, question, docs[:size])
		require.NoError(t, err)
		return scores[idx]
	}
	alone, err := ce.Rerank(ctx, question, []string{under})
	require.NoError(t, err)

	readings := map[string]float64{
		"alone":          alone[0],
		"index 0 of 30":  at(30, 0),
		"index 29 of 30": at(30, 29),
		"index 0 of 60":  at(60, 0),
		"index 59 of 60": at(60, 59),
	}
	distinct := map[float64]bool{}
	for name, v := range readings {
		t.Logf("  %-16s %.9f", name, v)
		distinct[v] = true
	}
	require.Len(t, distinct, 1,
		"one pair per request means ONE score for one pair, wherever it would have sat in a batch")
	t.Logf("  ONE number across every position: %.9f", alone[0])
}
