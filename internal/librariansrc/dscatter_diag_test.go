package librariansrc_test

// Does d1's scatter change a ranking (directive 2026-10-17-does-d1s-scatter-matter)
//
// d1 keeps oneDNN on and returns slightly different probabilities for the same request. The question
// is not whether it scatters but whether the scatter changes the ranking: every candidate set a
// matrix run recorded (summary.json, one per embedder) is handed to d1's Choice layout - the query
// as the state, the candidates in the recorded (fused) order as the options under c01.., the whole
// candidate text as the description, rankInstr as the instruction, exactly the request
// TestDiagDecisionLayouts sends for layChoice - and the SAME request is sent once per repeat. The
// repeats are PASSES over all sets (pass r asks every set once), so a headline figure per repeat is
// a whole-corpus figure. Every probability vector is written as returned; the figures are computed
// from the records afterwards, and nothing is tolerated or fitted here.
//
// Entered by name (the head refuses the hermetic scope, as the other diagnostics do):
//
//	SHOKA_DSCATTER_SETS='nomic-embed-text=<summary.json>,embeddinggemma-2=<summary.json>' \
//	SHOKA_DSCATTER_REPEATS=<n> SHOKA_DSCATTER_OUT=<dir> \
//	go test ./internal/librariansrc -run '^TestDiagDScatter$' -count=1 -v -timeout 4h

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type dscatterRow struct {
	Embedder string     `json:"embedder"`
	Set      int        `json:"set"`
	Case     string     `json:"case"`
	Pass     int        `json:"pass"`
	OK       bool       `json:"ok"`
	Error    string     `json:"error,omitempty"`
	Probs    []*float64 `json:"probabilities,omitempty"`
	Tokens   int        `json:"input_tokens,omitempty"`
	Model    string     `json:"model,omitempty"`
	LatMS    float64    `json:"latency_ms"`
	At       string     `json:"at"`
}

func TestDiagDScatter(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	dcfg := loadDecisionConfig(t)
	setsEnv := os.Getenv("SHOKA_DSCATTER_SETS")
	if setsEnv == "" {
		t.Fatalf("DIAG FAIL: SHOKA_DSCATTER_SETS names no summary.json (embedder=path,...)")
	}
	repeats, err := strconv.Atoi(os.Getenv("SHOKA_DSCATTER_REPEATS"))
	if err != nil || repeats < 2 {
		t.Fatalf("DIAG FAIL: SHOKA_DSCATTER_REPEATS must be an integer of at least 2")
	}
	out := os.Getenv("SHOKA_DSCATTER_OUT")
	if out == "" {
		out = filepath.Join(os.TempDir(), "shoka-dscatter")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	if len(dcfg.Models) != 1 {
		t.Fatalf("DIAG FAIL: testdata/decision.yaml names %d decision models, want the one", len(dcfg.Models))
	}
	embedders := map[string][]qwenSet{}
	var order []string
	for _, kv := range strings.Split(setsEnv, ",") {
		name, path, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("DIAG FAIL: SHOKA_DSCATTER_SETS entry %q is not embedder=path", kv)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
		var sum struct {
			By map[string]struct {
				Sets []qwenSet `json:"sets"`
			} `json:"by_embedder"`
		}
		if err := json.Unmarshal(raw, &sum); err != nil {
			t.Fatalf("DIAG FAIL: %s: %v", path, err)
		}
		embedders[name] = sum.By[name].Sets
		order = append(order, name)
	}
	logf, err := os.Create(filepath.Join(out, "trials.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer logf.Close()
	rowsf, err := os.Create(filepath.Join(out, "rankings.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)

	c := dcfg
	c.Model = dcfg.Models[0]
	// DERIVED: the client's own ceiling is the configured request ceiling.
	client := &d1Client{cfg: c, log: logf, http: &http.Client{Timeout: cfg.RequestTimeout}}
	// DERIVED: a hang bound over the whole diagnostic: repeats x sets x embedders requests, each at
	// most the request ceiling; the go test -timeout bounds the run too.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()

	for _, E := range order {
		sets := embedders[E]
		bad := 0
		for pass := 0; pass < repeats; pass++ {
			for si, s := range sets {
				texts := make([]string, len(s.Call.Candidates))
				for i, cd := range s.Call.Candidates {
					texts[i] = dmExcerptOf(cd.Text, dcfg.ExcerptChars[0])
				}
				items := dmIdentityItems(texts)
				req := client.layoutRequest(layChoice, s.Call.Phrase, items)
				rctx, rc := context.WithTimeout(ctx, cfg.RequestTimeout) // DERIVED: one request ceiling
				res := client.ask(rctx, "dscatter", E+" "+s.Case+" pass "+strconv.Itoa(pass), req)
				rc()
				row := dscatterRow{Embedder: E, Set: si, Case: s.Case, Pass: pass, OK: res.ok(), Error: res.ErrMsg,
					Tokens: res.InputTokens, Model: res.Model, LatMS: float64(res.Latency) / float64(time.Millisecond),
					At: time.Now().Format(time.RFC3339Nano)}
				if res.Transport != nil {
					row.Error = res.Transport.Error()
				}
				if res.ok() {
					row.Probs = dmLayoutScores(layChoice, res, items, len(texts))
				} else {
					bad++
				}
				if err := enc.Encode(row); err != nil {
					t.Fatalf("DIAG FAIL: %v", err)
				}
			}
			t.Logf("%-18s pass %d of %d done, requests not answered so far: %d (%s)", E, pass+1, repeats, bad, time.Now().Format("15:04:05"))
		}
	}
}
