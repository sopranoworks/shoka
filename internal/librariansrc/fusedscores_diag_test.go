package librariansrc_test

// The fused score of every candidate the ranking stage is handed (directive 2026-10-18,
// added-not-substituted, 1)
//
// The records of TestDiagRankersOnDatasetQuestions hold, per candidate, the fused POSITION and the
// ranker's score; they do not hold the fused SCORE (the reciprocal-rank sum, Candidate.Evaluation),
// and it cannot be rebuilt from the position: it is the sum of a term rank and a meaning rank, and
// only their sum survived. This diagnostic asks every question of the saved set through the path's
// own door with a judge that records what the stage hands it - the pool in the order handed over and
// each candidate's evaluation - and scores that order as it came, so the search goes on with the
// fused order. No ranker is contacted: the only server it reaches is the embedder, to build the
// index and embed each question, as the records' own run did.
//
// SHOKA_FS_RANKERS (bge, systemone; unset = none) also asks those rankers, through the same
// providers the ranking diagnostic builds, with the judge wrapped so that the SAME search records the
// pool, the evaluations and the ranker's scores: nothing is paired afterwards. The first capture of
// this diagnostic ran without rankers and was compared with the earlier run's records; the index is
// rebuilt each run, and 52 (embeddinggemma-2) and 113 (nomic-embed-text) of 1,382 questions had a
// pool in a different order, so the earlier ranker scores could not be put beside these evaluations.
//
// The store's capacity rung does not read the endpoint's metadata (nometadata_test.go).
//
//	SHOKA_FS_WORK=<dir> SHOKA_FS_OUT=<dir> \
//	SHOKA_FS_EMBEDDERS=nomic-embed-text,embeddinggemma-2 \
//	shoka-test -scope diag -diag TestDiagFusedScoresOfTheSet -i-understand-this-reaches-a-backend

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
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

type fsRow struct {
	Embedder string    `json:"embedder"`
	Source   string    `json:"source"`
	ID       string    `json:"id"`
	At       string    `json:"at"`
	Pool     []string  `json:"pool"`  // the candidates handed to the judge, in the order handed over
	Evals    []float64 `json:"evals"` // Candidate.Evaluation of each, in that order
	Paths    []string  `json:"paths"` // the answer's order, which is the pool's when the judge keeps it
	AnswerAt int       `json:"answer_rank"`
	Asked    int       `json:"judge_asked"`
	Ranker   string    `json:"ranker,omitempty"` // "" = the capture alone
	Repeat   int       `json:"repeat"`
	Scores   []float64 `json:"judge_scores,omitempty"` // the ranker's, by pool position
	Refusal  string    `json:"judge_refusal,omitempty"`
	JudgeMS  float64   `json:"judge_ms,omitempty"`
}

// fsCapture records the pool and, with no inner judge, keeps its order (descending scores in the
// order handed over). With one, it asks it and returns its verdict untouched, recording the scores.
type fsCapture struct {
	mu      sync.Mutex
	inner   search.Judge
	asked   int
	pool    []string
	evals   []float64
	scores  []float64
	refusal string
	ms      float64
}

func (c *fsCapture) reset() {
	c.mu.Lock()
	c.asked, c.pool, c.evals, c.scores, c.refusal, c.ms = 0, nil, nil, nil, "", 0
	c.mu.Unlock()
}

func (c *fsCapture) Rank(ctx context.Context, phrase string, cs []search.Candidate) ([]search.Score, error) {
	c.mu.Lock()
	c.asked++
	c.pool, c.evals, c.scores, c.refusal = nil, nil, nil, ""
	for _, it := range cs {
		c.pool = append(c.pool, it.Key())
		c.evals = append(c.evals, it.Evaluation())
	}
	inner := c.inner
	c.mu.Unlock()
	if inner == nil {
		out := make([]search.Score, len(cs))
		for i := range cs {
			out[i] = search.Score{At: i, Value: float64(len(cs) - i)}
		}
		return out, nil
	}
	t0 := time.Now()
	got, err := inner.Rank(ctx, phrase, cs)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ms = float64(time.Since(t0)) / float64(time.Millisecond)
	if err != nil {
		c.refusal = err.Error()
		return got, err
	}
	c.scores = make([]float64, len(cs))
	for _, sc := range got {
		if sc.At >= 0 && sc.At < len(c.scores) {
			c.scores[sc.At] = sc.Value
		}
	}
	return got, nil
}

func TestDiagFusedScoresOfTheSet(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	work, out := os.Getenv("SHOKA_FS_WORK"), os.Getenv("SHOKA_FS_OUT")
	embs := strings.Split(os.Getenv("SHOKA_FS_EMBEDDERS"), ",")
	if work == "" || out == "" || os.Getenv("SHOKA_FS_EMBEDDERS") == "" {
		t.Fatalf("DIAG FAIL: SHOKA_FS_WORK, SHOKA_FS_EMBEDDERS and SHOKA_FS_OUT are all required")
	}
	if cached, what := libbench.QuestionSetCached(); !cached {
		t.Fatalf("NOT RUN: the datasets are not cached - %s. This diagnostic never fetches; run tools/bench-datasets, which writes libbench.DatasetRoot().", what)
	}
	for _, d := range []string{work, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
	}
	sc := libbench.SetCases()["dataset-questions"]
	qs, err := sc.Questions()
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	rowsf, err := os.Create(filepath.Join(out, "fused.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)

	// DERIVED: a hang bound over the whole diagnostic; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	// The arms: the capture alone, and each ranker named in SHOKA_FS_RANKERS, each REPEATS times.
	type fsArm struct {
		name  string
		judge search.Judge
	}
	arms := []fsArm{{"", nil}}
	if v := os.Getenv("SHOKA_FS_RANKERS"); v != "" {
		for _, name := range strings.Split(v, ",") {
			switch name {
			case "bge":
				svc, rerr := libbench.RankingService(cfg)
				if rerr != nil {
					t.Fatalf("DIAG FAIL: the configured cross-encoder: %v", rerr)
				}
				arms = append(arms, fsArm{name, search.Sending(svc)})
			case "systemone":
				dcfg := loadDecisionConfig(t)
				if len(dcfg.Models) != 1 {
					t.Fatalf("DIAG FAIL: testdata/decision.yaml names %d decision models, want the one", len(dcfg.Models))
				}
				svc, rerr := llm.NewRanker(llm.LLMConfig{Provider: llm.RankProviderSystemOne, BaseURL: dcfg.URL, Model: dcfg.Models[0],
					RequestTimeout: cfg.RequestTimeout})
				if rerr != nil {
					t.Fatalf("DIAG FAIL: the systemone provider: %v", rerr)
				}
				arms = append(arms, fsArm{name, search.Sending(svc)})
			default:
				t.Fatalf("DIAG FAIL: SHOKA_FS_RANKERS names %q, want bge or systemone", name)
			}
		}
	}
	repeats := 1
	if v := os.Getenv("SHOKA_FS_REPEATS"); v != "" {
		n, aerr := strconv.Atoi(v)
		if aerr != nil || n < 1 {
			t.Fatalf("DIAG FAIL: SHOKA_FS_REPEATS=%q, want a count >= 1", v)
		}
		repeats = n
	}
	t.Logf("configured: embed endpoint %s; limit %d, read places %d; %d questions; %d arms (the capture alone contacts no ranker), %d repeats of each ranker",
		cfg.BaseURL, libbench.RankLimit(), librarian.AutoReadPlaces(), len(qs), len(arms), repeats)

	const ns, proj = "dq", "set"
	capt := &fsCapture{}
	for _, E := range embs {
		built, berr := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(), Model: E, RequestTimeout: cfg.RequestTimeout})
		if berr != nil {
			t.Fatalf("DIAG FAIL: embedder %q: %v", E, berr)
		}
		if _, perr := built.Embed(ctx, "probe"); perr != nil {
			t.Fatalf("STOP (never.md, Stopping): embedder %q did not answer a probe: %v", E, perr)
		}
		s, serr := storage.NewFSGitStorage(filepath.Join(work, E))
		if serr != nil {
			t.Fatalf("DIAG FAIL: store: %v", serr)
		}
		defer s.Close()
		if err := s.CreateProject(ns, proj); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
		w := libbench.NewStoreWriter(s, ns, proj)
		if err := sc.Build(ctx, w); err != nil {
			t.Fatalf("DIAG FAIL: building %s: %v", sc.Name(), err)
		}
		t.Logf("%-18s corpus: %d documents written", E, w.Count())
		if !s.WaitForWAL(storage.WALDrainCeiling) {
			t.Fatalf("DIAG FAIL: the WAL did not drain")
		}
		storeEmbedder := llm.Embedder(dmNoMetadataEmbedder{inner: built})
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: storeEmbedder, Model: E, Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(),
			ModelIdentity: "diagnostic:" + E})
		storagetest.StartVectorWorker(t, s, 0)
		t0 := time.Now()
		unindexed, werr := s.WaitVectorReady(ctx, ns, proj)
		t.Logf("%-18s index ready after %s: unindexed=%d err=%v", E, time.Since(t0).Round(time.Second), unindexed, werr)
		if werr != nil || unindexed != 0 {
			t.Fatalf("DIAG FAIL: index build: unindexed=%d err=%v", unindexed, werr)
		}
		s.SetRerankJudge(capt)
		for qi, q := range qs {
			for _, arm := range arms {
				n := repeats
				if arm.judge == nil {
					n = 1
				}
				for r := 0; r < n; r++ {
					capt.reset()
					capt.inner = arm.judge
					ans := libbench.AskSetQuestion(ctx, s, ns, proj, q)
					capt.mu.Lock()
					row := fsRow{Embedder: E, Source: q.Source, ID: q.ID, At: time.Now().Format(time.RFC3339),
						Pool: capt.pool, Evals: capt.evals, Paths: ans.Paths, AnswerAt: ans.AnswerAt, Asked: capt.asked,
						Ranker: arm.name, Repeat: r, Scores: capt.scores, Refusal: capt.refusal, JudgeMS: capt.ms}
					capt.mu.Unlock()
					if err := enc.Encode(row); err != nil {
						t.Fatalf("DIAG FAIL: %v", err)
					}
				}
			}
			if (qi+1)%200 == 0 || qi == len(qs)-1 {
				t.Logf("%-18s %d of %d questions done", E, qi+1, len(qs))
			}
		}
		s.SetRerankJudge(nil)
	}
}
