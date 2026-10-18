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
// The recorded paths are the fused order of the pool and are compared, by the analysis, with the
// paths of the earlier run's fused arm: a question whose pool or order differs is reported and its
// recorded ranker scores are not paired with these evaluations.
//
// The store's capacity rung does not read the endpoint's metadata (nometadata_test.go).
//
//	TMPDIR=<root holding shoka-*-cache> SHOKA_FS_WORK=<dir> SHOKA_FS_OUT=<dir> \
//	SHOKA_FS_EMBEDDERS=nomic-embed-text,embeddinggemma-2 \
//	shoka-test -scope diag -diag TestDiagFusedScoresOfTheSet -i-understand-this-reaches-a-backend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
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
}

// fsCapture records the pool and keeps its order (descending scores in the order handed over).
type fsCapture struct {
	mu    sync.Mutex
	asked int
	pool  []string
	evals []float64
}

func (c *fsCapture) reset() {
	c.mu.Lock()
	c.asked, c.pool, c.evals = 0, nil, nil
	c.mu.Unlock()
}

func (c *fsCapture) Rank(_ context.Context, _ string, cs []search.Candidate) ([]search.Score, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asked++
	c.pool, c.evals = nil, nil
	out := make([]search.Score, len(cs))
	for i, it := range cs {
		c.pool = append(c.pool, it.Key())
		c.evals = append(c.evals, it.Evaluation())
		out[i] = search.Score{At: i, Value: float64(len(cs) - i)}
	}
	return out, nil
}

func TestDiagFusedScoresOfTheSet(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	work, out := os.Getenv("SHOKA_FS_WORK"), os.Getenv("SHOKA_FS_OUT")
	embs := strings.Split(os.Getenv("SHOKA_FS_EMBEDDERS"), ",")
	if work == "" || out == "" || os.Getenv("SHOKA_FS_EMBEDDERS") == "" {
		t.Fatalf("DIAG FAIL: SHOKA_FS_WORK, SHOKA_FS_EMBEDDERS and SHOKA_FS_OUT are all required")
	}
	if cached, what := libbench.QuestionSetCached(); !cached {
		t.Fatalf("NOT RUN: the datasets are not cached - %s. This diagnostic never fetches; run cmd/bench-datasets with the TMPDIR it is given.", what)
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
	t.Logf("configured: embed endpoint %s; limit %d, read places %d; %d questions; no ranker is contacted",
		cfg.BaseURL, libbench.RankLimit(), librarian.AutoReadPlaces(), len(qs))

	const ns, proj = "dq", "set"
	capt := &fsCapture{}
	for _, E := range embs {
		built, berr := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: E, RequestTimeout: cfg.RequestTimeout})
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
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: storeEmbedder, Model: E, Provider: cfg.Provider, BaseURL: cfg.BaseURL,
			ModelIdentity: "diagnostic:" + E})
		s.StartVectorWorker(ctx, 0)
		t0 := time.Now()
		unindexed, werr := s.WaitVectorReady(ctx, ns, proj)
		t.Logf("%-18s index ready after %s: unindexed=%d err=%v", E, time.Since(t0).Round(time.Second), unindexed, werr)
		if werr != nil || unindexed != 0 {
			t.Fatalf("DIAG FAIL: index build: unindexed=%d err=%v", unindexed, werr)
		}
		s.SetRerankJudge(capt)
		for qi, q := range qs {
			capt.reset()
			ans := libbench.AskSetQuestion(ctx, s, ns, proj, q)
			capt.mu.Lock()
			row := fsRow{Embedder: E, Source: q.Source, ID: q.ID, At: time.Now().Format(time.RFC3339),
				Pool: capt.pool, Evals: capt.evals, Paths: ans.Paths, AnswerAt: ans.AnswerAt, Asked: capt.asked}
			capt.mu.Unlock()
			if err := enc.Encode(row); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
			if (qi+1)%200 == 0 || qi == len(qs)-1 {
				t.Logf("%-18s %d of %d questions done", E, qi+1, len(qs))
			}
		}
		s.SetRerankJudge(nil)
	}
}
