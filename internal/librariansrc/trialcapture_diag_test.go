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

// The wire capture for ONE libbench trial (the 2026-08-21 "zero or one hundred"
// directive, § 1).
//
// The question it answers is not "does the model reply the same twice" — it is
// "does Shoka SEND the same thing twice". Those are different questions and only the
// second one is about our code: a request body that differs between two runs of the
// same tree, on the same corpus, with the same question, is variation we introduced,
// and no property of the backend can explain it.
//
// It runs the real trial path (libbench.RunTrialWithClient) with the chat client
// swapped for a capturing one, so what it records is what the trial sent. Nothing is
// re-implemented here; a capture of a copy of the trial would be evidence about the
// copy.
//
// Entered by name through the orchestrator's diag scope (SHOKA_TRIALCAP_OUT and
// SHOKA_TRIALCAP_CASE are its settings):
//
//	shoka-test -scope diag -diag TestDiagTrialWireCapture -i-understand-this-reaches-a-backend ...

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// isChatExchange is a chat request of any of the three wires: OpenAI's chat completions,
// Gemini's generateContent and Anthropic's messages. The capture's other traffic (an
// embedding, a rerank) is not what a comparison of "what was sent to the model" reads.
func isChatExchange(ex llm.CapturedExchange) bool {
	u := ex.URL
	return strings.Contains(u, "chat/completions") || strings.Contains(u, ":generateContent") ||
		strings.HasSuffix(strings.SplitN(u, "?", 2)[0], "/v1/messages")
}

func TestDiagTrialWireCapture(t *testing.T) {
	// The arm is the committed test configuration's (gateBenchConfig), the same one the live rows
	// run, so a capture of one provider is a capture of the row as that provider runs it. It was
	// the deployment's config file (defaultBenchConfig), which a comparison across providers
	// cannot use: that file names one provider. It is also a ladder head, so the hermetic scope
	// refuses it by construction.
	cfg := gateBenchConfig(t)
	cfg.Temperature = 0
	defer testspan.Open(t, testspan.Assert, "TestDiagTrialWireCapture")()
	outDir := os.Getenv("SHOKA_TRIALCAP_OUT")
	if outDir == "" {
		t.Fatalf("DIAG FAIL: SHOKA_TRIALCAP_OUT is required: the directory the exchanges are written to")
	}
	name := denv("SHOKA_TRIALCAP_CASE", "synthesis-6doc")
	c, ok := libbench.Cases[name]
	require.Truef(t, ok, "unknown case %q", name)
	require.NoError(t, os.MkdirAll(outDir, 0o755))
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()

	cc := llm.NewCapturingClient(llm.LLMConfig{
		Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Temperature: cfg.Temperature,
	})
	rec := libbench.RunTrialWithClient(ctx, cfg, c, cc)

	n := 0
	for _, ex := range cc.Exchanges {
		if !isChatExchange(ex) {
			continue
		}
		n++
		write := func(suffix string, body []byte) {
			out := body
			var v any
			if json.Unmarshal(body, &v) == nil {
				if pretty, e := json.MarshalIndent(v, "", " "); e == nil {
					out = pretty
				}
			}
			require.NoError(t, os.WriteFile(filepath.Join(outDir,
				fmt.Sprintf("%02d-%s.json", n, suffix)), out, 0o644))
		}
		write("req", ex.RequestBody)
		write("resp", ex.ResponseBody)
	}

	sum := sha256.New()
	for _, ex := range cc.Exchanges {
		if isChatExchange(ex) {
			sum.Write(ex.RequestBody)
		}
	}
	summary := fmt.Sprintf("case=%s provider=%s exchanges=%d req_sha256=%s steps=%d excluded=%v empty=%v correct=%v details=%v err=%q\n",
		name, cfg.Provider, n, hex.EncodeToString(sum.Sum(nil)), rec.Steps, rec.Excluded, rec.Empty,
		rec.Grade.Correct, rec.Grade.Details, rec.Error)
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "summary.txt"), []byte(summary), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outDir, "answer.txt"), []byte(rec.Answer), 0o644))
	t.Log(summary)
}

// TestTrialSearchDeterminism asks the one question a live model cannot confound: given
// the SAME query, does the trial's own corpus construction return the same documents in
// the same order twice?
//
// The wire capture above cannot answer it. Its first request is byte-identical across
// runs and the backend's reply to it is not, so from the second exchange onward the two
// transcripts are asking different questions and any difference in what comes back is
// unattributable. Fixing the query removes the model from the experiment entirely: what
// is left is the corpus, the index and the ranking, all of it ours.
//
// INERT unless SHOKA_TRIALDET_RUNS is set. Run:
//
//	SHOKA_TRIALDET_RUNS=3 SHOKA_TRIALDET_CASE=synthesis-6doc \
//	  go test ./internal/librariansrc/ -run TestTrialSearchDeterminism -v -count=1 -timeout 30m
func TestTrialSearchDeterminism(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTrialSearchDeterminism")()
	runsEnv := os.Getenv("SHOKA_TRIALDET_RUNS")
	if runsEnv == "" {
		t.Skip("SHOKA_TRIALDET_RUNS unset — diagnostic harness, not part of the gate")
	}
	runs := 0
	_, _ = fmt.Sscanf(runsEnv, "%d", &runs)
	require.Greater(t, runs, 1, "a determinism probe needs at least two runs")

	name := denv("SHOKA_TRIALDET_CASE", "synthesis-6doc")
	c, ok := libbench.Cases[name]
	require.Truef(t, ok, "unknown case %q", name)
	query := denv("SHOKA_TRIALDET_QUERY", "GitCote architecture PR flow design document")
	diagKey(t)

	cfg := defaultBenchConfig(t)
	cfg.Vector = true
	cfg.Temperature = 0

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Minute)
	defer cancel()

	var first string
	for i := 1; i <= runs; i++ {
		hits, manifest, err := libbench.SearchProbe(ctx, cfg, c, query, 10)
		require.NoError(t, err)
		var b strings.Builder
		for r, h := range hits {
			sim := "nil"
			if h.Similarity != nil {
				sim = fmt.Sprintf("%.6f", *h.Similarity)
			}
			fmt.Fprintf(&b, "%2d %-52s sim=%s date=%s\n", r+1, h.Path, sim, librarian.DateLabel(h))
		}
		got := b.String()
		t.Logf("run %d %s\n%s", i, manifest, got)
		if i == 1 {
			first = got
			continue
		}
		if got == first {
			t.Logf("run %d: ORDER IDENTICAL to run 1", i)
		} else {
			t.Errorf("run %d: ORDER DIFFERS from run 1 for the same query and the same case", i)
		}
	}
}
