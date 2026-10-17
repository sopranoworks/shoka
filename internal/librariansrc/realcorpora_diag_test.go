package librariansrc_test

// A decision model as a ranking provider, over the operator's corpora
// (directive 2026-10-17-a-decision-model-ranks, section 2)
//
// The questions are the ones this branch established a known answering document for
// (reports/progress/2026-09-09-y-the-stopwords-before-the-run.md, from 7a3f7f7f section 1.1):
// two over rohrpost/rohrpost-dev and one over shoka/maintenance. NO question is written here
// to make up a number; the operator supplies more if more are wanted.
//
// Each embedder gets its own prepared copy of the two projects (the caller `cp -a`s the
// projects out of test_data, leaving the vector and index databases out, so the index is built
// from nothing; test_data itself is never opened). The store is opened over the copy, the
// embedder built from the configuration, the index built, and then every question is asked
// through the path's own door - SearchFilesForAnswer, the call Corpus.hybridSearch makes -
// under three arms, by installing a different judge in the store between searches:
//
//	fused      no judge: the fused order is the answer
//	bge        the configured cross-encoder, through the path's own provider (llm.NewRanker)
//	systemone  the decision-model provider (llm.NewRanker, wire "systemone"), at decision.yaml's
//	           address and model
//
// Each (question, arm) is asked `repeats` times. Per search it records the ordered paths, the
// answering document's place, the paths the answer says to read, and - from a recorder placed
// round the ranker - whether the judge was asked, what it scored, and whether it refused (a
// refusal keeps the fused order; the arm's row then equals the fused one, and says so).
//
// Entered by name (the head refuses the hermetic scope):
//
//	SHOKA_REAL_ROOT=<dir holding <embedder-slug>/ copies> SHOKA_REAL_EMBEDDERS=a,b \
//	SHOKA_REAL_OUT=<dir> SHOKA_REAL_REPEATS=5 \
//	go test ./internal/librariansrc -run '^TestDiagRealCorpora$' -count=1 -v -timeout 6h

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

type realQuestion struct {
	ID, NS, Project, Query, Answer string
}

var realQuestions = []realQuestion{
	{"q1-nameable", "rohrpost", "rohrpost-dev", "Which agent harness is recommended for the Handler role?", "design/2026-07-17-recommended-agent-harness.md"},
	{"q2-nameable", "rohrpost", "rohrpost-dev", "How does the GitCote registration UI add a site?", "design/2027-07-21-gitcote-registration-ui_ja.md"},
	{"s5-nameable", "shoka", "maintenance", "How was the lost and found worker made disposable?", "directives/2026-06-02-shoka-lost-found-worker-and-disposable.md"},
}

// recordingRanker records what the judge was asked and answered, round a real ranker.
type recordingRanker struct {
	inner llm.Ranker
	mu    sync.Mutex
	asked int
	last  []float64
	err   string
	ms    float64
}

func (r *recordingRanker) Rerank(ctx context.Context, q string, ps []string) ([]float64, error) {
	t0 := time.Now()
	s, err := r.inner.Rerank(ctx, q, ps)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.asked++
	r.last, r.err = s, ""
	r.ms = float64(time.Since(t0)) / float64(time.Millisecond)
	if err != nil {
		r.err = err.Error()
	}
	return s, err
}

func (r *recordingRanker) reset() {
	r.mu.Lock()
	r.asked, r.last, r.err = 0, nil, ""
	r.mu.Unlock()
}

type realRow struct {
	Embedder string    `json:"embedder"`
	Question string    `json:"question"`
	Arm      string    `json:"arm"`
	Repeat   int       `json:"repeat"`
	At       string    `json:"at"`
	Paths    []string  `json:"paths"`
	AnswerAt int       `json:"answer_rank"` // 1-based among the rows returned; 0 = not returned
	Read     []string  `json:"read"`
	Rows     int       `json:"rows"`
	Asked    int       `json:"judge_asked"`
	Scores   []float64 `json:"judge_scores,omitempty"`
	Refusal  string    `json:"judge_refusal,omitempty"`
	JudgeMS  float64   `json:"judge_ms,omitempty"`
	Degraded bool      `json:"degraded"`
	Notice   string    `json:"notice,omitempty"`
}

func TestDiagRealCorpora(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	dcfg := loadDecisionConfig(t)
	root := os.Getenv("SHOKA_REAL_ROOT")
	embs := strings.Split(os.Getenv("SHOKA_REAL_EMBEDDERS"), ",")
	out := os.Getenv("SHOKA_REAL_OUT")
	repeats, err := strconv.Atoi(os.Getenv("SHOKA_REAL_REPEATS"))
	if root == "" || out == "" || os.Getenv("SHOKA_REAL_EMBEDDERS") == "" || err != nil || repeats < 1 {
		t.Fatalf("DIAG FAIL: SHOKA_REAL_ROOT, SHOKA_REAL_EMBEDDERS, SHOKA_REAL_OUT and SHOKA_REAL_REPEATS (>= 1) are all required")
	}
	if len(dcfg.Models) != 1 {
		t.Fatalf("DIAG FAIL: testdata/decision.yaml names %d decision models, want the one", len(dcfg.Models))
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	rowsf, err := os.Create(filepath.Join(out, "rows.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)

	// DERIVED: a hang bound over the whole diagnostic: two index builds per embedder and a few
	// hundred searches, each at most the request ceiling per request; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()

	// The two judges, built by the product's own constructor and recorded.
	bgeSvc, err := libbench.RankingService(cfg)
	if err != nil {
		t.Fatalf("DIAG FAIL: the configured cross-encoder: %v", err)
	}
	d1Svc, err := llm.NewRanker(llm.LLMConfig{Provider: llm.RankProviderSystemOne, BaseURL: dcfg.URL, Model: dcfg.Models[0],
		RequestTimeout: cfg.RequestTimeout})
	if err != nil {
		t.Fatalf("DIAG FAIL: the systemone provider: %v", err)
	}
	bge, d1 := &recordingRanker{inner: bgeSvc}, &recordingRanker{inner: d1Svc}
	arms := []struct {
		name string
		rec  *recordingRanker
	}{{"fused", nil}, {"bge", bge}, {"systemone", d1}}
	places := librarian.AutoReadPlaces()
	limit := libbench.RankLimit()
	t.Logf("configured: embed endpoint %s, cross-encoder %q, decision wire %s model %q; limit %d, read places %d, repeats %d",
		cfg.BaseURL, cfg.RerankModel, llm.RankProviderSystemOne, dcfg.Models[0], limit, places, repeats)

	for _, E := range embs {
		slug := E
		base := filepath.Join(root, slug)
		built, berr := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: E, RequestTimeout: cfg.RequestTimeout})
		if berr != nil {
			t.Fatalf("DIAG FAIL: embedder %q: %v", E, berr)
		}
		if _, perr := built.Embed(ctx, "probe"); perr != nil {
			t.Fatalf("STOP (never.md, Stopping): embedder %q did not answer a probe: %v", E, perr)
		}
		s, serr := storage.NewFSGitStorage(base)
		if serr != nil {
			t.Fatalf("DIAG FAIL: store over %s: %v", base, serr)
		}
		defer s.Close()
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: built, Model: E, Provider: cfg.Provider, BaseURL: cfg.BaseURL})
		s.StartVectorWorker(ctx, 0)
		for _, pr := range [][2]string{{"rohrpost", "rohrpost-dev"}, {"shoka", "maintenance"}} {
			t0 := time.Now()
			unindexed, werr := s.WaitVectorReady(ctx, pr[0], pr[1])
			t.Logf("%-18s %s/%s index ready after %s: unindexed=%d err=%v", E, pr[0], pr[1], time.Since(t0).Round(time.Second), unindexed, werr)
			if werr != nil {
				t.Fatalf("DIAG FAIL: index build %s/%s: %v", pr[0], pr[1], werr)
			}
		}
		for _, q := range realQuestions {
			for _, arm := range arms {
				for r := 0; r < repeats; r++ {
					if arm.rec == nil {
						s.SetRerankJudge(nil)
					} else {
						arm.rec.reset()
						s.SetRerankJudge(search.Sending(arm.rec))
					}
					res, qerr := s.SearchFilesForAnswer(ctx, q.NS, q.Project, q.Query, "content", limit, "", "", search.Band(""), places, nil)
					row := realRow{Embedder: E, Question: q.ID, Arm: arm.name, Repeat: r, At: time.Now().Format(time.RFC3339), Rows: len(res.Matches),
						Degraded: res.Degraded, Notice: res.Notice}
					if qerr != nil {
						row.Refusal = "SEARCH: " + qerr.Error()
					}
					for i, m := range res.Matches {
						row.Paths = append(row.Paths, m.Path)
						if m.Path == q.Answer && row.AnswerAt == 0 {
							row.AnswerAt = i + 1
						}
					}
					for _, i := range res.Reading {
						if i >= 0 && i < len(res.Matches) {
							row.Read = append(row.Read, res.Matches[i].Path)
						}
					}
					if arm.rec != nil {
						arm.rec.mu.Lock()
						row.Asked, row.Scores, row.JudgeMS = arm.rec.asked, arm.rec.last, arm.rec.ms
						if arm.rec.err != "" {
							row.Refusal = arm.rec.err
						}
						arm.rec.mu.Unlock()
					}
					if err := enc.Encode(row); err != nil {
						t.Fatalf("DIAG FAIL: %v", err)
					}
				}
			}
			t.Logf("%-18s %s done", E, q.ID)
		}
		s.SetRerankJudge(nil)
	}
}
