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
	"fmt"
	"os"
	"path/filepath"
	"sort"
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
		built, berr := llm.NewEmbedder(llm.LLMConfig{Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(), Model: E, RequestTimeout: cfg.RequestTimeout})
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
		// The store's ladder is run on an embedder that does not ask the endpoint's METADATA: that rung
		// issues GET <base>/models, GET <base>/models/<id>, POST /api/show and GET /api/v0/models, and
		// the directives forbid /v1/models. Every other rung runs unchanged (nometadata_test.go pins both).
		storeEmbedder := llm.Embedder(dmNoMetadataEmbedder{inner: built})
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: storeEmbedder, Model: E, Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(),
			ModelIdentity: "diagnostic:" + E})
		storagetest.StartVectorWorker(t, s, 0)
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

// The rankers over the downloaded datasets (directive 2026-10-17-the-rankers-on-the-datasets)
//
// The same three arms, through the same door, over the corpora the bench builds from downloaded
// datasets (libbench.Cases["mmlu-recall"] and ["mmlu-multifact"], built into a store by the same
// writer a trial uses). Two question sets, never merged:
//
//	bench    the four questions the mmlu-* cases ask (planted; the answering documents are the ones
//	         the case plants and names)
//	mmlu     every MMLU row's own question, as the dataset gives it; the answering document is that
//	         row's own rendering
//	quality  every QuALITY row's own question, as the dataset gives it; the answering documents are
//	         the documents holding that row's article (the dataset states the article answers it;
//	         10 rows are two articles), and the row's own document is recorded beside them
//
// No question is written, rephrased or filtered. The datasets are READ from the cache under
// os.TempDir() (libbench.DatasetCached); a cache that is not there is NOT RUN and never a fetch -
// tools/bench-datasets is the setup step.
//
//	SHOKA_DS_WORK=<dir for the stores> SHOKA_DS_EMBEDDERS=a,b \
//	SHOKA_DS_OUT=<dir> SHOKA_DS_REPEATS=3 \
//	go test ./internal/librariansrc -run '^TestDiagRankersOnDatasets$' -count=1 -v -timeout 6h

type dsQuestion struct {
	Set     string   `json:"set"`
	ID      string   `json:"id"`
	Corpus  string   `json:"corpus"`
	Query   string   `json:"query"`
	Answers []string `json:"answers"`
	Own     string   `json:"own,omitempty"`
}

type dsRow struct {
	Embedder string    `json:"embedder"`
	Set      string    `json:"set"`
	ID       string    `json:"id"`
	Arm      string    `json:"arm"`
	Repeat   int       `json:"repeat"`
	At       string    `json:"at"`
	Paths    []string  `json:"paths"`
	AnswerAt int       `json:"answer_rank"` // 1-based, best among Answers; 0 = not returned
	OwnAt    int       `json:"own_rank,omitempty"`
	Read     []string  `json:"read"`
	Asked    int       `json:"judge_asked"`
	Scores   []float64 `json:"judge_scores,omitempty"`
	Refusal  string    `json:"judge_refusal,omitempty"`
	JudgeMS  float64   `json:"judge_ms,omitempty"`
	TotalMS  float64   `json:"search_ms"`
	Degraded bool      `json:"degraded"`
	Notice   string    `json:"notice,omitempty"`
}

func dsReadJSON(t *testing.T, path string, into any) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	if err := json.Unmarshal(b, into); err != nil {
		t.Fatalf("DIAG FAIL: %s: %v", path, err)
	}
}

func TestDiagRankersOnDatasets(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	dcfg := loadDecisionConfig(t)
	work, out := os.Getenv("SHOKA_DS_WORK"), os.Getenv("SHOKA_DS_OUT")
	embs := strings.Split(os.Getenv("SHOKA_DS_EMBEDDERS"), ",")
	repeats, err := strconv.Atoi(os.Getenv("SHOKA_DS_REPEATS"))
	if work == "" || out == "" || os.Getenv("SHOKA_DS_EMBEDDERS") == "" || err != nil || repeats < 1 {
		t.Fatalf("DIAG FAIL: SHOKA_DS_WORK, SHOKA_DS_EMBEDDERS, SHOKA_DS_OUT and SHOKA_DS_REPEATS (>= 1) are all required")
	}
	if len(dcfg.Models) != 1 {
		t.Fatalf("DIAG FAIL: testdata/decision.yaml names %d decision models, want the one", len(dcfg.Models))
	}
	if cached, what := libbench.DatasetCached(); !cached {
		t.Fatalf("NOT RUN: the downloaded datasets are not cached - %s. This diagnostic never fetches; "+
			"run tools/bench-datasets, which writes libbench.DatasetRoot().", what)
	}
	for _, d := range []string{work, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
	}

	// ---- the questions ------------------------------------------------------------------------
	dirs := libbench.DatasetCacheDirs() // mmlu, quality, legal
	var qs []dsQuestion
	qs = append(qs,
		dsQuestion{"bench", "mmlu-recall", "recall", libbench.Cases["mmlu-recall"].Question(), []string{libbench.NeedlePath}, ""},
		dsQuestion{"bench", "mmlu-multifact", "synth", libbench.Cases["mmlu-multifact"].Question(), []string{libbench.SynthRevertPath, libbench.SynthReaddPath}, ""},
		dsQuestion{"bench", "mmlu-confusion", "synth", libbench.Cases["mmlu-confusion"].Question(), []string{libbench.SynthStackPath}, ""},
		dsQuestion{"bench", "mmlu-compound", "synth", libbench.Cases["mmlu-compound"].Question(),
			[]string{libbench.SynthMigrationPath, libbench.SynthRebuildPath, libbench.SynthReviewPath}, ""},
	)
	cats, _ := filepath.Glob(filepath.Join(dirs[0], "*.json"))
	sort.Strings(cats)
	if len(cats) != 6 {
		t.Fatalf("DIAG FAIL: %d mmlu category files in %s, want 6", len(cats), dirs[0])
	}
	for _, f := range cats {
		cat := strings.TrimSuffix(filepath.Base(f), ".json")
		var rows []struct {
			Question string `json:"question"`
		}
		dsReadJSON(t, f, &rows)
		for i, r := range rows {
			p := "benchmark/" + cat + "/q" + fmt3(i+1) + ".md"
			qs = append(qs, dsQuestion{"mmlu", cat + "/q" + fmt3(i+1), "recall", r.Question, []string{p}, p})
		}
	}
	var qrows []struct {
		Article  string `json:"article"`
		Question string `json:"question"`
	}
	dsReadJSON(t, filepath.Join(dirs[1], "quality-10.json"), &qrows)
	for i, r := range qrows {
		var same []string
		for j, o := range qrows {
			if o.Article == r.Article {
				same = append(same, "benchmark/quality/article"+fmt3(j+1)+".md")
			}
		}
		qs = append(qs, dsQuestion{"quality", "article" + fmt3(i+1), "recall", r.Question, same, "benchmark/quality/article" + fmt3(i+1) + ".md"})
	}
	qf, _ := json.MarshalIndent(qs, "", " ")
	if err := os.WriteFile(filepath.Join(out, "questions.json"), qf, 0o644); err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	t.Logf("questions: %d (bench %d, mmlu %d, quality %d)", len(qs), 4, 120, len(qrows))

	rowsf, err := os.Create(filepath.Join(out, "rows.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)

	// DERIVED: a hang bound over the whole diagnostic; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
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
	arms := []struct {
		name string
		rec  *recordingRanker
	}{{"fused", nil}, {"bge", bge}, {"systemone", d1}}
	places, limit := librarian.AutoReadPlaces(), libbench.RankLimit()
	t.Logf("configured: embed endpoint %s, cross-encoder %q, decision wire %s model %q; limit %d, read places %d, repeats %d",
		cfg.BaseURL, cfg.RerankModel, llm.RankProviderSystemOne, dcfg.Models[0], limit, places, repeats)

	const ns = "ds"
	corpora := map[string]string{"recall": "mmlu-recall", "synth": "mmlu-multifact"}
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
		for proj, cs := range corpora {
			if err := s.CreateProject(ns, proj); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
			w := libbench.NewStoreWriter(s, ns, proj)
			if err := libbench.Cases[cs].Build(ctx, w); err != nil {
				t.Fatalf("DIAG FAIL: building %s: %v", cs, err)
			}
			t.Logf("%-18s corpus %-6s (%s): %d documents written", E, proj, cs, w.Count())
		}
		if !s.WaitForWAL(storage.WALDrainCeiling) {
			t.Fatalf("DIAG FAIL: the WAL did not drain")
		}
		for _, q := range qs { // every answering path is a document the corpus holds
			for _, a := range q.Answers {
				if _, rerr := s.ReadFile(ns, q.Corpus, a); rerr != nil {
					t.Fatalf("DIAG FAIL: %s %s: answering document %s is not in the %s corpus: %v", q.Set, q.ID, a, q.Corpus, rerr)
				}
			}
		}
		// The store's ladder is run on an embedder that does not ask the endpoint's METADATA: that rung
		// issues GET <base>/models, GET <base>/models/<id>, POST /api/show and GET /api/v0/models, and
		// the directives forbid /v1/models. Every other rung runs unchanged (nometadata_test.go pins both).
		storeEmbedder := llm.Embedder(dmNoMetadataEmbedder{inner: built})
		s.SetVectorConfig(&storage.VectorIndexConfig{Embedder: storeEmbedder, Model: E, Provider: cfg.EmbedderProvider(), BaseURL: cfg.EmbedderBaseURL(),
			ModelIdentity: "diagnostic:" + E})
		storagetest.StartVectorWorker(t, s, 0)
		for proj := range corpora {
			t0 := time.Now()
			unindexed, werr := s.WaitVectorReady(ctx, ns, proj)
			t.Logf("%-18s %s index ready after %s: unindexed=%d err=%v", E, proj, time.Since(t0).Round(time.Second), unindexed, werr)
			if werr != nil || unindexed != 0 {
				t.Fatalf("DIAG FAIL: index build %s: unindexed=%d err=%v", proj, unindexed, werr)
			}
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
					t0 := time.Now()
					res, qerr := s.SearchFilesForAnswer(ctx, ns, q.Corpus, q.Query, "content", limit, "", "", search.Band(""), places, nil)
					row := dsRow{Embedder: E, Set: q.Set, ID: q.ID, Arm: arm.name, Repeat: r, At: time.Now().Format(time.RFC3339),
						TotalMS: float64(time.Since(t0)) / float64(time.Millisecond), Degraded: res.Degraded, Notice: res.Notice}
					if qerr != nil {
						row.Refusal = "SEARCH: " + qerr.Error()
					}
					isAnswer := map[string]bool{}
					for _, a := range q.Answers {
						isAnswer[a] = true
					}
					for i, m := range res.Matches {
						row.Paths = append(row.Paths, m.Path)
						if isAnswer[m.Path] && row.AnswerAt == 0 {
							row.AnswerAt = i + 1
						}
						if q.Own != "" && m.Path == q.Own && row.OwnAt == 0 {
							row.OwnAt = i + 1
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
			if (qi+1)%20 == 0 || qi == len(qs)-1 {
				t.Logf("%-18s %d of %d questions done", E, qi+1, len(qs))
			}
		}
		s.SetRerankJudge(nil)
	}
}

func fmt3(n int) string { return fmt.Sprintf("%03d", n) }
