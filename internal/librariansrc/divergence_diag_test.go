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

// Where do two "identical" runs first differ? (2026-08-06)
//
// 8a241c7 §3.5 ran three trials against one corpus copy with one model and reported one
// correct answer and two stale ones, attributing it to model variance on identical inputs.
// That explanation is not available: 8dd8ac0 established on the wire that Shoka sends
// "temperature":0 and that ten runs of a fixed prompt produced ten identical outputs. So
// either the inputs are not identical, or some request does not carry temperature 0.
//
// This captures EVERY outgoing request body verbatim, per trial, in order, and diffs them
// request by request — 52f5d0f's method — rather than reasoning about what might differ.
// It reports the first index at which two trials diverge and what the difference is.
//
// INERT unless SHOKA_DIVERGENCE is set. It reads a COPY of a data directory.
//
//	SHOKA_DIVERGENCE=1 SHOKA_DIAG_DATA=/path/to/copy SHOKA_DIAG_OUT=/path/to/out \
//	  go test ./internal/librariansrc/ -run TestDivergenceDiag -v -count=1 -timeout 60m

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func sha(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])[:12]
}

// trialRecord is one run: the captured exchanges plus the two fingerprints the
// measurement protocol requires.
type trialRecord struct {
	n         int
	reqHash   []string // per request, in order
	reqHdr    []string // canonicalised request headers, per request
	reqURL    []string
	reqBody   [][]byte
	respBody  [][]byte
	fpModel   string // hash of the MODEL's own tool calls, in order, with arguments
	fpCalls   string // hash of the EXECUTED call sequence, including search's auto-reads
	answer    string
	steps     int
	elapsed   time.Duration
	corrected bool // did it report the corrected (unified, suffixed) state?
}

// modelToolCalls extracts the model's own tool calls, in order with arguments, from the
// captured RESPONSE bodies. Taken from the wire rather than from Result.Calls because the
// latter records search's auto-reads as "read" entries indistinguishable from reads the
// model asked for — the two fingerprints the protocol wants are different things.
func modelToolCalls(respBodies [][]byte) string {
	var parts []string
	for _, b := range respBodies {
		var resp struct {
			Choices []struct {
				Message struct {
					ToolCalls []struct {
						Function struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						} `json:"function"`
					} `json:"tool_calls"`
				} `json:"message"`
			} `json:"choices"`
		}
		if json.Unmarshal(b, &resp) != nil {
			continue
		}
		for _, c := range resp.Choices {
			for _, tc := range c.Message.ToolCalls {
				parts = append(parts, tc.Function.Name+"("+tc.Function.Arguments+")")
			}
		}
	}
	return sha([]byte(strings.Join(parts, "|")))
}

// renderHeader canonicalises a header map to sorted "Key: value" lines so two captures can
// be compared as text. Values are already redacted where they carry a credential.
func renderHeader(h http.Header) string {
	if h == nil {
		return "(none)\n"
	}
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		vs := append([]string(nil), h[k]...)
		sort.Strings(vs)
		fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(vs, ", "))
	}
	return b.String()
}

func TestDivergenceDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDivergenceDiag")()
	if os.Getenv("SHOKA_DIVERGENCE") == "" {
		t.Skip("SHOKA_DIVERGENCE unset — capture diagnostic, not part of the gate")
	}
	dataDir := os.Getenv("SHOKA_DIAG_DATA")
	require.NotEmpty(t, dataDir, "SHOKA_DIAG_DATA must point at a COPY of a data directory")
	outDir := slotEnv("SHOKA_DIAG_OUT", t.TempDir())
	require.NoError(t, os.MkdirAll(outDir, 0o755))

	ns := slotEnv("SHOKA_DIAG_NS", "rohrpost")
	proj := slotEnv("SHOKA_DIAG_PROJ", "rohrpost-dev")
	baseURL := slotEnv("SHOKA_DIAG_BASE", diagBase())
	model := slotEnv("SHOKA_DIAG_MODEL", diagModel())
	embedModel := slotEnv("SHOKA_DIAG_EMBED", diagEmbed())
	question := slotEnv("SHOKA_DIAG_QUESTION",
		"What format does a rohrpost Order ID have, and does the minter handle collisions?")
	trials := 6
	if v := os.Getenv("SHOKA_DIAG_RUNS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			trials = n
		}
	}
	diagKey(t)

	ctx, cancel := context.WithTimeout(context.Background(), 55*time.Minute)
	defer cancel()

	// ONE storage handle and ONE corpus copy for every trial, per the measurement
	// protocol. Re-opening per trial would let index state differ between runs and would
	// itself be a candidate explanation.
	s, err := storage.NewFSGitStorage(dataDir)
	require.NoError(t, err)
	defer s.Close()

	emb, err := llm.NewEmbedder(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: embedModel})
	require.NoError(t, err)
	_, err = emb.Embed(ctx, "probe")
	require.NoError(t, err)
	s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: emb, Model: embedModel,
		Provider: "openai", BaseURL: baseURL})

	var recs []trialRecord
	for n := 1; n <= trials; n++ {
		cc := llm.NewCapturingClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: model})
		corpus := librariansrc.NewCorpus(s, ns, proj).WithVectorSearch(s)
		lib := librarian.New(cc, 8)
		lib.SetFingerprint(librarian.Fingerprint{Provider: "openai", BaseURL: baseURL, Model: model})
		// A deliberately small window forces the paths a normal run never reaches — the
		// reduce ladder and the forced final — so §0's "every request-building path" can
		// be confirmed on the wire rather than only structurally.
		if v := os.Getenv("SHOKA_DIAG_CTX"); v != "" {
			if tok, cerr := strconv.Atoi(v); cerr == nil && tok > 0 {
				lib.SetContextWindow(tok, model)
			}
		} else {
			declareDiagWindow(t, lib)
		}

		start := time.Now()
		res, aerr := lib.Ask(ctx, librarian.Request{Question: question, Root: ".", Corpus: corpus})
		rec := trialRecord{n: n, answer: res.Answer, steps: res.Trace.Steps, elapsed: time.Since(start)}
		if aerr != nil {
			t.Logf("trial %d: Ask error %v", n, aerr)
		}

		var calls []string
		for _, c := range res.Calls {
			calls = append(calls, c.Tool+":"+c.Path)
		}
		rec.fpCalls = sha([]byte(strings.Join(calls, "|")))

		dir := filepath.Join(outDir, fmt.Sprintf("trial-%02d", n))
		require.NoError(t, os.MkdirAll(dir, 0o755))
		for i, ex := range cc.Exchanges {
			rec.reqHash = append(rec.reqHash, sha(ex.RequestBody))
			rec.reqURL = append(rec.reqURL, ex.URL)
			rec.reqBody = append(rec.reqBody, ex.RequestBody)
			rec.respBody = append(rec.respBody, ex.ResponseBody)
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("req-%02d.json", i)), ex.RequestBody, 0o644))
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("resp-%02d.json", i)), ex.ResponseBody, 0o644))
			// Headers too (2026-08-07). "The requests are identical" is a claim about the
			// whole request, and a body-only capture cannot make it — a header that varied
			// per run would be invisible to it. Credential-bearing keys are already
			// redacted by the capturing client, so nothing secret is written here.
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("req-%02d.headers", i)),
				[]byte(renderHeader(ex.RequestHeader)), 0o644))
			require.NoError(t, os.WriteFile(
				filepath.Join(dir, fmt.Sprintf("resp-%02d.headers", i)),
				[]byte(renderHeader(ex.ResponseHeader)), 0o644))
			rec.reqHdr = append(rec.reqHdr, renderHeader(ex.RequestHeader))
		}
		rec.fpModel = modelToolCalls(rec.respBody)
		// The corrected state: one shared minter with a suffixed form. The stale state
		// says the two minters are independent.
		low := strings.ToLower(res.Answer)
		rec.corrected = strings.Contains(low, "one shared minter") ||
			strings.Contains(low, "one order-id minter") ||
			strings.Contains(low, "orderid.new") ||
			(strings.Contains(low, "seq") && !strings.Contains(low, "independent"))
		recs = append(recs, rec)

		t.Logf("trial %2d: %2d requests  steps=%d  %.1fs  fp_model=%s  fp_calls=%s  answer=%s  corrected=%v",
			n, len(cc.Exchanges), rec.steps, rec.elapsed.Seconds(), rec.fpModel, rec.fpCalls,
			sha([]byte(rec.answer)), rec.corrected)
	}

	// --- temperature on EVERY captured request ---
	t.Logf("\n=== temperature carried per request ===")
	missing := 0
	for _, r := range recs {
		for i, b := range r.reqBody {
			if !strings.Contains(r.reqURL[i], "/chat/completions") {
				continue // window derivation and similar are not inference requests
			}
			var body map[string]any
			if json.Unmarshal(b, &body) != nil {
				continue
			}
			tv, ok := body["temperature"]
			if !ok {
				missing++
				t.Errorf("trial %d request %d (%s) carries NO temperature", r.n, i, r.reqURL[i])
				continue
			}
			if f, isf := tv.(float64); !isf || f != 0 {
				missing++
				t.Errorf("trial %d request %d carries temperature %v, not 0", r.n, i, tv)
			}
		}
	}
	if missing == 0 {
		t.Logf("  every /chat/completions request in every trial carries \"temperature\":0")
	}

	// --- headers, request by request ---
	//
	// Reported as a COUNT OF DISTINCT header blocks per index. The directive asks
	// whether anything differs; if every index has one distinct block, nothing does, and
	// saying so is the whole answer.
	t.Logf("\n=== distinct request-header blocks per index ===")
	maxH := 0
	for _, r := range recs {
		if len(r.reqHdr) > maxH {
			maxH = len(r.reqHdr)
		}
	}
	hdrDiffer := false
	for i := 0; i < maxH; i++ {
		set := map[string]bool{}
		for _, r := range recs {
			if i < len(r.reqHdr) {
				set[r.reqHdr[i]] = true
			}
		}
		mark := ""
		if len(set) > 1 {
			mark = "   <-- DIFFERS"
			hdrDiffer = true
		}
		t.Logf("  req %02d: %d distinct header block(s)%s", i, len(set), mark)
	}
	if !hdrDiffer {
		t.Logf("  every request index carries ONE header block across all %d trials", len(recs))
		if len(recs) > 0 && len(recs[0].reqHdr) > 0 {
			t.Logf("  the block (identical everywhere):\n%s", recs[0].reqHdr[0])
		}
	}

	// --- request-by-request divergence ---
	t.Logf("\n=== per-request hashes (trial x request) ===")
	maxReq := 0
	for _, r := range recs {
		if len(r.reqHash) > maxReq {
			maxReq = len(r.reqHash)
		}
	}
	for i := 0; i < maxReq; i++ {
		var row []string
		for _, r := range recs {
			if i < len(r.reqHash) {
				row = append(row, r.reqHash[i])
			} else {
				row = append(row, "----absent--")
			}
		}
		same := true
		for _, h := range row[1:] {
			if h != row[0] {
				same = false
			}
		}
		mark := "same"
		if !same {
			mark = "DIFFER"
		}
		url := ""
		for _, r := range recs {
			if i < len(r.reqURL) {
				url = r.reqURL[i]
				break
			}
		}
		t.Logf("  req %02d %-6s %s   %s", i, mark, strings.Join(row, " "), url)
	}

	firstDiff := -1
	for i := 0; i < maxReq && firstDiff < 0; i++ {
		for _, r := range recs {
			if i >= len(r.reqHash) || r.reqHash[i] != recs[0].reqHash[i] {
				firstDiff = i
				break
			}
		}
	}
	if firstDiff < 0 {
		t.Logf("\n=== NO REQUEST DIFFERS: every trial sent byte-identical bodies in the same order ===")
	} else {
		t.Logf("\n=== FIRST DIVERGENCE AT REQUEST %d ===", firstDiff)
		// Find two trials that differ at this index and show where their bytes part.
		var a, b *trialRecord
		for i := range recs {
			if firstDiff < len(recs[i].reqHash) && recs[i].reqHash[firstDiff] != recs[0].reqHash[firstDiff] {
				a, b = &recs[0], &recs[i]
				break
			}
		}
		if a == nil {
			for i := range recs {
				if firstDiff >= len(recs[i].reqHash) {
					a, b = &recs[0], &recs[i]
					break
				}
			}
		}
		if a != nil && b != nil && firstDiff < len(a.reqBody) && firstDiff < len(b.reqBody) {
			x, y := a.reqBody[firstDiff], b.reqBody[firstDiff]
			t.Logf("  trial %d len=%d  vs  trial %d len=%d", a.n, len(x), b.n, len(y))
			k := 0
			for k < len(x) && k < len(y) && x[k] == y[k] {
				k++
			}
			lo := k - 200
			if lo < 0 {
				lo = 0
			}
			t.Logf("  first differing byte at offset %d", k)
			t.Logf("  trial %d …%s", a.n, safeSlice(x, lo, k+300))
			t.Logf("  trial %d …%s", b.n, safeSlice(y, lo, k+300))
		} else if a != nil && b != nil {
			t.Logf("  trial %d has %d requests, trial %d has %d — the COUNT differs",
				a.n, len(a.reqHash), b.n, len(b.reqHash))
		}
	}

	// --- trajectory table (protocol §3) ---
	t.Logf("\n=== trajectories ===")
	byFP := map[string][]int{}
	for _, r := range recs {
		key := r.fpModel + "/" + r.fpCalls
		byFP[key] = append(byFP[key], r.n)
	}
	for key, ns := range byFP {
		var corrected, stale []int
		for _, n := range ns {
			for _, r := range recs {
				if r.n == n {
					if r.corrected {
						corrected = append(corrected, n)
					} else {
						stale = append(stale, n)
					}
				}
			}
		}
		t.Logf("  %s  trials=%v  corrected=%v stale=%v", key, ns, corrected, stale)
	}
	// --- the protocol's warm-up rule, applied and reported ---
	//
	// principles/librarian-behavioural-measurement.md: discard at least the first two runs,
	// then keep discarding until two CONSECUTIVE runs share a fingerprint; counting starts
	// after that pair. 8565b3a §3.3 identified failure to apply this as the flaw in the study
	// this whole line of work came from, so it is applied mechanically here rather than by eye.
	fp := func(r trialRecord) string { return r.fpModel + "/" + r.fpCalls }
	counted := []trialRecord{}
	discarded := 0
	// The rule, exactly as written: discard AT LEAST the first two, then keep discarding
	// until two CONSECUTIVE runs share a fingerprint, and counting starts AFTER that pair.
	// The pair itself is spent establishing that the backend has settled, so it is not
	// counted — a looser reading would let the very runs that prove settling also be
	// evidence about behaviour.
	for i := 2; i < len(recs); i++ {
		if fp(recs[i]) == fp(recs[i-1]) {
			counted = recs[i+1:]
			discarded = i + 1
			break
		}
	}
	if len(counted) == 0 {
		discarded = len(recs)
		t.Logf("\n=== WARM-UP: no two consecutive trials shared a fingerprint in %d runs; "+
			"NOTHING is countable under the protocol ===", len(recs))
	} else {
		t.Logf("\n=== WARM-UP: discarded %d run(s); counting %d trial(s) from trial %d ===",
			discarded, len(counted), counted[0].n)
	}

	// --- per-index RAW distinct-body counts, and per-trial answers ---
	t.Logf("\n=== raw distinct bodies per request index (counted trials, NO normalisation) ===")
	maxC := 0
	for _, r := range counted {
		if len(r.reqHash) > maxC {
			maxC = len(r.reqHash)
		}
	}
	for i := 0; i < maxC; i++ {
		set := map[string]bool{}
		for _, r := range counted {
			if i < len(r.reqHash) {
				set[r.reqHash[i]] = true
			} else {
				set["absent"] = true
			}
		}
		mark := ""
		if len(set) > 1 {
			mark = "   <-- DIFFERS"
		}
		t.Logf("  req %02d: %d distinct body/bodies across %d trials%s", i, len(set), len(counted), mark)
	}

	t.Logf("\n=== answers (counted trials) ===")
	ans := map[string][]int{}
	traj := map[string][]int{}
	for _, r := range counted {
		h := sha([]byte(r.answer))
		ans[h] = append(ans[h], r.n)
		traj[fp(r)] = append(traj[fp(r)], r.n)
		t.Logf("  trial %2d: answer=%s len=%d corrected=%v", r.n, h, len(r.answer), r.corrected)
	}
	t.Logf("\nDISTINCT ANSWERS over %d counted trials: %d", len(counted), len(ans))
	for h, ns := range ans {
		t.Logf("   %s x%d  trials=%v", h, len(ns), ns)
	}
	t.Logf("DISTINCT TRAJECTORIES over %d counted trials: %d", len(counted), len(traj))
	for k, ns := range traj {
		t.Logf("   %s x%d  trials=%v", k, len(ns), ns)
	}

	t.Logf("\ncaptured bodies written to %s", outDir)
}

func safeSlice(b []byte, lo, hi int) string {
	if lo < 0 {
		lo = 0
	}
	if hi > len(b) {
		hi = len(b)
	}
	if lo > hi {
		return ""
	}
	return string(b[lo:hi])
}
