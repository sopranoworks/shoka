package librariansrc_test

// What Shoka does to a cross-encoder
//
// Two questions, both answered from the bytes:
//
//  1. WIRE. The path's own provider (llm.NewRanker, one pair per request, then one re-read) is
//     pointed at a recording forwarder instead of at the endpoint. Every request body it sends and
//     every response body it reads is kept, so "which model received it, what was sent as query
//     and documents, what came back" is a record and not a reading of the code. The first
//     request and its response are the pair to replay with curl.
//
//  2. THE PAIRS. Every candidate set a matrix run recorded (summary.json, one per embedder) is
//     scored with the provider's request shape — one pair per request, `top_n` 1, the model
//     named — and the re-read of pair 1 is taken, but the re-read is RECORDED, not enforced. This
//     is the provider minus its refusal: what the cross-encoder says of the same pairs when a
//     differing re-read does not discard the ranking, and how often the re-read differs when this
//     process is the one client of the process it controls. Nothing is tolerated and nothing is
//     fitted; the scores are written as returned.
//
// Entered by name (the head refuses the hermetic scope, as the other diagnostics do):
//
//	SHOKA_LOGPROB_SETS='nomic-embed-text=<summary.json>,embeddinggemma-2=<summary.json>' \
//	SHOKA_LOGPROB_OUT=<dir> go test ./internal/librariansrc -run '^TestDiagLogprobWire$' -count=1 -v
//
// The reranker names are testdata/decision.yaml's (the configured one, then extra_rerank_models).

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

type logprobWireRec struct {
	Request  json.RawMessage `json:"request"`
	Status   int             `json:"status"`
	Response json.RawMessage `json:"response"`
}

// logprobForwarder forwards every POST to the endpoint and keeps the bodies.
type logprobForwarder struct {
	to string
	hc *http.Client
	mu sync.Mutex
	rs []logprobWireRec
}

func (f *logprobForwarder) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, f.to, bytes.NewReader(body))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	req.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	resp, err := f.hc.Do(req)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(resp.Body)
	f.mu.Lock()
	f.rs = append(f.rs, logprobWireRec{Request: json.RawMessage(body), Status: resp.StatusCode, Response: json.RawMessage(out)})
	f.mu.Unlock()
	w.Header().Set("Content-Type", resp.Header.Get("Content-Type"))
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
}

type logprobSet struct {
	Case  string   `json:"case"`
	Query string   `json:"query"`
	Known []string `json:"known_answering_documents"`
	Call  struct {
		Phrase     string `json:"phrase"`
		Candidates []struct {
			Path string `json:"path"`
			Text string `json:"text"`
		} `json:"candidates"`
	} `json:"call"`
}

type logprobPairRow struct {
	Embedder string    `json:"embedder"`
	Index    int       `json:"set"`
	Case     string    `json:"case"`
	Ranker   string    `json:"ranker"`
	Scores   []float64 `json:"scores"`
	Reread   float64   `json:"reread_of_pair_1"`
	Same     bool      `json:"reread_bit_identical"`
	Err      string    `json:"error,omitempty"`
}

func TestDiagLogprobWire(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	dcfg := loadDecisionConfig(t)
	setsEnv := os.Getenv("SHOKA_LOGPROB_SETS")
	if setsEnv == "" {
		t.Fatalf("DIAG FAIL: SHOKA_LOGPROB_SETS names no summary.json (embedder=path,...)")
	}
	out := os.Getenv("SHOKA_LOGPROB_OUT")
	if out == "" {
		out = filepath.Join(os.TempDir(), "shoka-example-model")
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	rerankers := append([]string{cfg.RerankModel}, dcfg.ExtraRerankModels...)

	// DERIVED: a hang bound over the whole diagnostic: per embedder and ranker, one request per
	// pair (some 362 sets of 30) and one re-read, each at most the request ceiling; the
	// go test -timeout bounds the run too.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	hc := &http.Client{Timeout: cfg.RequestTimeout}

	// ---- 1. the wire of the path's own provider ----------------------------------------------
	var firstSets []logprobSet
	embedders := map[string][]logprobSet{}
	var order []string
	for _, kv := range strings.Split(setsEnv, ",") {
		name, path, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("DIAG FAIL: SHOKA_LOGPROB_SETS entry %q is not embedder=path", kv)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
		var sum struct {
			By map[string]struct {
				Sets []logprobSet `json:"sets"`
			} `json:"by_embedder"`
		}
		if err := json.Unmarshal(raw, &sum); err != nil {
			t.Fatalf("DIAG FAIL: %s: %v", path, err)
		}
		embedders[name] = sum.By[name].Sets
		order = append(order, name)
		if firstSets == nil {
			firstSets = sum.By[name].Sets
		}
	}
	if len(firstSets) == 0 {
		t.Fatalf("DIAG FAIL: no recorded sets")
	}
	wire := map[string]any{}
	for _, rm := range rerankers {
		fw := &logprobForwarder{to: cfg.RerankURL, hc: hc}
		srv := httptest.NewServer(fw)
		rc := cfg
		rc.RerankURL = srv.URL
		rc.RerankProvider = diagRerankProvider()
		rc.RerankModel = rm
		svc, err := libbench.RankingService(rc)
		if err != nil {
			srv.Close()
			t.Fatalf("DIAG FAIL: ranking service for %q: %v", rm, err)
		}
		s := firstSets[0]
		ps := make([]string, len(s.Call.Candidates))
		for i, c := range s.Call.Candidates {
			ps[i] = c.Text
		}
		rctx, rcancel := context.WithTimeout(ctx, cfg.RequestTimeout*time.Duration(len(ps)+2)) // DERIVED: one ceiling per request of a ranking (pairs + the re-read)
		scores, rerr := svc.Rerank(rctx, s.Call.Phrase, ps)
		rcancel()
		srv.Close()
		rec := map[string]any{"query": s.Call.Phrase, "passages": len(ps), "requests": len(fw.rs), "scores": scores}
		if rerr != nil {
			rec["error"] = rerr.Error()
		}
		if n := len(fw.rs); n > 0 {
			rec["first_request"], rec["first_response"] = fw.rs[0].Request, fw.rs[0].Response
			rec["last_request"], rec["last_response"] = fw.rs[n-1].Request, fw.rs[n-1].Response
		}
		wire[rm] = rec
		t.Logf("wire %-24s requests=%d err=%v first=%s", rm, len(fw.rs), rerr, logprobSnip(rec["first_request"]))
	}
	writeLogprobJSON(t, filepath.Join(out, "wire.json"), wire)

	// ---- 2. the pairs, the provider's request shape, the re-read recorded ---------------------
	f, err := os.Create(filepath.Join(out, "pairs.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, E := range order {
		for _, rm := range rerankers {
			differ, n := 0, 0
			for i, s := range embedders[E] {
				row := logprobPairRow{Embedder: E, Index: i, Case: s.Case, Ranker: rm}
				for _, c := range s.Call.Candidates {
					v, perr := logprobScorePair(ctx, hc, cfg.RerankURL, rm, s.Call.Phrase, c.Text)
					if perr != nil {
						row.Err = perr.Error()
						break
					}
					row.Scores = append(row.Scores, v)
				}
				if row.Err == "" && len(row.Scores) > 0 {
					v, perr := logprobScorePair(ctx, hc, cfg.RerankURL, rm, s.Call.Phrase, s.Call.Candidates[0].Text)
					if perr != nil {
						row.Err = perr.Error()
					} else {
						row.Reread, row.Same = v, v == row.Scores[0]
						n++
						if !row.Same {
							differ++
						}
					}
				}
				if err := enc.Encode(row); err != nil {
					t.Fatalf("DIAG FAIL: %v", err)
				}
			}
			t.Logf("%-20s %-24s re-read of pair 1 differs in %d of %d rankings", E, rm, differ, n)
		}
	}
}

// logprobScorePair is the provider's request shape (rank_crossencoder.go, scorePair): one passage,
// top_n 1, the model named; the score is read by `index`.
func logprobScorePair(ctx context.Context, hc *http.Client, url, model, query, passage string) (float64, error) {
	st, out, err := dmPostJSON(ctx, hc, url, map[string]any{"query": query, "documents": []string{passage}, "top_n": 1, "model": model})
	if err != nil {
		return 0, err
	}
	if st != http.StatusOK {
		return 0, &logprobStatusError{st}
	}
	res, _ := out["results"].([]any)
	if len(res) != 1 {
		return 0, &logprobStatusError{-len(res)}
	}
	m, _ := res[0].(map[string]any)
	if ix, _ := m["index"].(float64); ix != 0 {
		return 0, &logprobStatusError{-1000}
	}
	sc, _ := m["relevance_score"].(float64)
	return sc, nil
}

type logprobStatusError struct{ code int }

func (e *logprobStatusError) Error() string {
	return "rerank: unexpected answer, code " + strconv.Itoa(e.code)
}

func logprobSnip(v any) string {
	b, _ := json.Marshal(v)
	if len(b) > 240 {
		return string(b[:240]) + "..."
	}
	return string(b)
}

func writeLogprobJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.MarshalIndent(v, "", " ")
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
}
