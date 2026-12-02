package librariansrc_test

// The rankers on the dataset question set (directive 2026-10-17-questions-over-the-datasets, 3)
//
// The bench's set case `dataset-questions` (libbench/datasetset.go) is built into a store per
// embedder - the corpus of documents that hold only their source text - and every question of the
// saved set is asked through the path's own door (libbench.AskSetQuestion, which is
// SearchFilesForAnswer, the call Corpus.hybridSearch makes), under three arms installed as the
// store's judge between searches:
//
//	fused      no judge: the fused order is the answer
//	bge        the configured cross-encoder through the path's own provider (llm.NewRanker)
//	systemone  the decision-model provider (llm.NewRanker, wire "systemone") at decision.yaml's
//	           address and model - whatever form of the ids the provider has when this runs
//
// Each (question, arm) is asked `repeats` times. Per search it records the ordered paths, the
// answering document's place, the paths the answer says to read, and what the judge was asked,
// scored and cost. No question is selected, rephrased or dropped here: the set is the saved file.
//
// The store's capacity rung does not read the endpoint's metadata (nometadata_test.go).
//
//	SHOKA_DQ_WORK=<dir> SHOKA_DQ_OUT=<dir> \
//	SHOKA_DQ_EMBEDDERS=nomic-embed-text,embeddinggemma-2 SHOKA_DQ_REPEATS=2 [SHOKA_DQ_ARMS=fused] \
//	shoka-test -scope diag -diag TestDiagRankersOnDatasetQuestions -i-understand-this-reaches-a-backend

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

type dqRow struct {
	Embedder string    `json:"embedder"`
	Source   string    `json:"source"`
	ID       string    `json:"id"`
	Arm      string    `json:"arm"`
	Repeat   int       `json:"repeat"`
	At       string    `json:"at"`
	Paths    []string  `json:"paths"`
	AnswerAt int       `json:"answer_rank"` // 1-based, best among the answering documents; 0 = not returned
	Read     []string  `json:"read"`
	Asked    int       `json:"judge_asked"`
	Scores   []float64 `json:"judge_scores,omitempty"`
	Refusal  string    `json:"judge_refusal,omitempty"`
	JudgeMS  float64   `json:"judge_ms,omitempty"`
	TotalMS  float64   `json:"search_ms"`
	Degraded bool      `json:"degraded"`
	Notice   string    `json:"notice,omitempty"`
}

func TestDiagRankersOnDatasetQuestions(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	dcfg := loadDecisionConfig(t)
	work, out := os.Getenv("SHOKA_DQ_WORK"), os.Getenv("SHOKA_DQ_OUT")
	embs := strings.Split(os.Getenv("SHOKA_DQ_EMBEDDERS"), ",")
	repeats, err := strconv.Atoi(os.Getenv("SHOKA_DQ_REPEATS"))
	if work == "" || out == "" || os.Getenv("SHOKA_DQ_EMBEDDERS") == "" || err != nil || repeats < 1 {
		t.Fatalf("DIAG FAIL: SHOKA_DQ_WORK, SHOKA_DQ_EMBEDDERS, SHOKA_DQ_OUT and SHOKA_DQ_REPEATS (>= 1) are all required")
	}
	if len(dcfg.Models) != 1 {
		t.Fatalf("DIAG FAIL: testdata/decision.yaml names %d decision models, want the one", len(dcfg.Models))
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
	qf, _ := json.MarshalIndent(qs, "", " ")
	if err := os.WriteFile(filepath.Join(out, "questions.json"), qf, 0o644); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	bySource := map[string]int{}
	for _, q := range qs {
		bySource[q.Source]++
	}
	t.Logf("questions: %d %v", len(qs), bySource)

	rowsf, err := os.Create(filepath.Join(out, "rows.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)

	// DERIVED: a hang bound over the whole diagnostic; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 24*time.Hour)
	defer cancel()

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
	type dqArm struct {
		name string
		rec  *recordingRanker
	}
	allArms := []dqArm{{"fused", nil}, {"bge", bge}, {"systemone", d1}}
	// SHOKA_DQ_ARMS narrows the arms (a census of the fused order asks no judge); unset, all three.
	var arms []dqArm
	for _, a := range allArms {
		if v := os.Getenv("SHOKA_DQ_ARMS"); v == "" || strings.Contains(","+v+",", ","+a.name+",") {
			arms = append(arms, a)
		}
	}
	if len(arms) == 0 {
		t.Fatalf("DIAG FAIL: SHOKA_DQ_ARMS=%q names no arm of fused, bge, systemone", os.Getenv("SHOKA_DQ_ARMS"))
	}
	t.Logf("configured: embed endpoint %s, cross-encoder %q, decision wire %s model %q; limit %d, read places %d, repeats %d",
		cfg.BaseURL, cfg.RerankModel, llm.RankProviderSystemOne, dcfg.Models[0], libbench.RankLimit(), librarian.AutoReadPlaces(), repeats)

	const ns, proj = "dq", "set"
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
		for _, q := range qs { // every answering path is a document the corpus holds
			for _, a := range q.Answers {
				if _, rerr := s.ReadFile(ns, proj, a); rerr != nil {
					t.Fatalf("DIAG FAIL: %s %s: answering document %s is not in the corpus: %v", q.Source, q.ID, a, rerr)
				}
			}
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
		for qi, q := range qs {
			for _, arm := range arms {
				for r := 0; r < repeats; r++ {
					if arm.rec == nil {
						s.SetRerankJudge(nil)
					} else {
						arm.rec.reset()
						s.SetRerankJudge(search.Sending(arm.rec))
					}
					t1 := time.Now()
					ans := libbench.AskSetQuestion(ctx, s, ns, proj, q)
					row := dqRow{Embedder: E, Source: q.Source, ID: q.ID, Arm: arm.name, Repeat: r, At: time.Now().Format(time.RFC3339),
						TotalMS: float64(time.Since(t1)) / float64(time.Millisecond), Paths: ans.Paths, AnswerAt: ans.AnswerAt,
						Read: ans.Read, Degraded: ans.Degraded, Notice: ans.Notice, Refusal: ans.Err}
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
			if (qi+1)%100 == 0 || qi == len(qs)-1 {
				t.Logf("%-18s %d of %d questions done", E, qi+1, len(qs))
			}
		}
		s.SetRerankJudge(nil)
	}
}
