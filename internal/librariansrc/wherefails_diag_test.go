package librariansrc_test

// Where retrieval fails: what each ranking arm does with it (directive 2026-10-18-where-retrieval-fails, 2 and 4)
//
// Two modes, one capture. In both, a question is asked through the path's own door
// (libbench.AskSetQuestion -> SearchFilesForAnswer) with a judge installed on the store that RECORDS
// what the ranking stage hands it - the pool in the order handed over, each candidate's fused score
// (Candidate.Evaluation) - and, with a ranker inside it, asks that ranker and records its scores in the
// SAME search and returns its verdict untouched. Nothing is paired afterwards: the index is rebuilt on
// each run and a pool from another run is not this pool (reports/2026-10-18-added-not-substituted.md,
// section 0). The arms (replace, add by rank, add by score) are computed from these rows by the
// analysis, from the rule the stage applies; this file sends nothing the product would not.
//
// MODE measure (SHOKA_WF_MODE=measure): the corpus is the dataset-questions corpus without the removed
// documents plus the documents made for the failure material (SHOKA_WF_MATERIAL, the file
// TestDiagGenerateFailureMaterial writes), written in the rounds the material names with a pause that
// puts the rounds on distinct commit seconds, so that the commit instant is the only date a "commit"
// note has. Every question is asked under two phrases - the question as written ("q") and the query the
// librarian's model issued for it ("lib", when it issued one that differs) - and under each arm:
//
//	fused         the capture alone (no ranker): the pool, the fused scores, the recency place's reading
//	bge, s1       the cross-encoder, and the decision model's Choice (the product's systemone provider)
//	self          the hypothetical judge: the chat model writes a passage for the phrase and the
//	              candidates are scored by cosine against its embedding (the passage is recorded)
//	kind 1 only, in place of bge and s1, each with and without the date in the passage the ranker
//	is sent (the edit is made in this diagnostic and in no product code):
//	              bge.with bge.without s1.with s1.without s1per.with s1per.without
//	              s1per = the same decision model, one question per candidate (the "noul" layout of
//	              reports/2026-10-14-two-decision-models.md), s1 = its Choice over all
//
// Kind 1x is the same with six notes to a group (its own material file and its own corpus: the dataset-questions
// corpus plus those notes), so that the latest can be outside the first three places and the recency place has
// something to act on; its rounds run to six.
//
// The text variant of kind 1 already has its date in the passage ("with" is as written, "without"
// strips the line); the commit variant has none ("without" is as written, "with" prepends the date the
// note stands for, a line "Date: YYYY-MM-DD", the form the text variant uses).
//
// `self` is asked under the question as written always, and under the librarian's query only where the
// answer was not in the first three of the pool under that phrase (it costs a generation each).
//
// MODE demote (SHOKA_WF_MODE=demote, SHOKA_WF_DEPTHS=4,10,20): the dataset-questions corpus alone. Where
// the fused order has the answering document at place 1, the pool is handed to the ranker with that
// document moved to each depth (the others keep their order), inside the same search: the judge permutes
// the candidates it asks the ranker about and maps the scores back, so the stage's own verdict is the
// ranker's about the ORIGINAL order and nothing downstream sees a permutation. Each row records the pool
// in the order the ranker was asked in. Depth 0 is the ranker over the order as it came. Rankers: bge, s1.
//
// MODE recency (SHOKA_WF_MODE=recency, SHOKA_WF_MATERIAL as in measure): the same corpus, and each question asked
// under each phrase with NO judge installed at all, recording the answer's order and its reading. The recency
// place declines a seat the judge promoted (pkg/search/reading.go), and the capture judge of the other modes
// scores the fused order descending, so every one of its top five is "promoted": the reading recorded there is
// not the shipped no-ranking reading. This mode is.
//
// No ranker is a judge of what is kept. Which questions are "failed" is read from the capture's pool in
// the analysis. The store's capacity rung does not read the endpoint's metadata (nometadata_test.go).
//
//	SHOKA_WF_MODE=measure SHOKA_WF_MATERIAL=<material.json> \
//	SHOKA_WF_WORK=<dir> SHOKA_WF_OUT=<dir> SHOKA_WF_EMBEDDERS=nomic-embed-text,embeddinggemma-2 \
//	shoka-test -scope diag -diag TestDiagWhereRetrievalFails -i-understand-this-reaches-a-backend

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/storage/storagetest"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
)

type wfRow struct {
	Embedder string    `json:"embedder"`
	ID       string    `json:"id"`
	Kind     string    `json:"kind"`
	Variant  string    `json:"variant,omitempty"`
	Phrase   string    `json:"phrase"` // q | lib
	Arm      string    `json:"arm"`
	Depth    int       `json:"depth,omitempty"` // demote mode: the place the answer was moved to; 0 = as it came
	Pool     []string  `json:"pool"`            // in the order the ranker was asked (the order handed over, or the demoted one)
	Evals    []float64 `json:"evals"`           // Candidate.Evaluation of each, in that order
	Scores   []float64 `json:"scores,omitempty"`
	Refusal  string    `json:"refusal,omitempty"`
	Asked    int       `json:"asked"`
	Paths    []string  `json:"paths"`
	AnswerAt int       `json:"answer_rank"`
	Read     []string  `json:"read"`
	Hypo     string    `json:"hypothetical,omitempty"`
	JudgeMS  float64   `json:"judge_ms,omitempty"`
}

// wfCapture records the pool; with an inner judge it asks it and records the scores, returning the
// verdict untouched. With perm set, the inner judge is asked about the pool in the order perm names
// (perm[i] = the index in the handed-over pool placed at position i) and the scores are mapped back.
type wfCapture struct {
	mu      sync.Mutex
	inner   search.Judge
	perm    []int
	asked   int
	pool    []string
	evals   []float64
	scores  []float64
	refusal string
	ms      float64
}

func (c *wfCapture) reset() {
	c.mu.Lock()
	c.inner, c.perm = nil, nil
	c.asked, c.pool, c.evals, c.scores, c.refusal, c.ms = 0, nil, nil, nil, "", 0
	c.mu.Unlock()
}

func (c *wfCapture) Rank(ctx context.Context, phrase string, cs []search.Candidate) ([]search.Score, error) {
	c.mu.Lock()
	c.asked++
	c.pool, c.evals, c.scores, c.refusal = nil, nil, nil, ""
	order := c.perm
	if len(order) != len(cs) {
		order = nil
	}
	asked := cs
	if order != nil {
		asked = make([]search.Candidate, len(cs))
		for i, j := range order {
			asked[i] = cs[j]
		}
	}
	for _, it := range asked {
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
	got, err := inner.Rank(ctx, phrase, asked)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ms = float64(time.Since(t0)) / float64(time.Millisecond)
	if err != nil {
		c.refusal = err.Error()
		return nil, err
	}
	c.scores = make([]float64, len(asked))
	for _, sc := range got {
		if sc.At >= 0 && sc.At < len(c.scores) {
			c.scores[sc.At] = sc.Value
		}
	}
	if order == nil {
		return got, nil
	}
	back := make([]search.Score, 0, len(got))
	for _, sc := range got {
		if sc.At >= 0 && sc.At < len(order) {
			back = append(back, search.Score{At: order[sc.At], Value: sc.Value})
		}
	}
	return back, nil
}

// wfEdit is a ranking service that changes the passages before the real one sees them.
type wfEdit struct {
	inner interface {
		Rerank(ctx context.Context, query string, passages []string) ([]float64, error)
	}
	edit func(p string) string
}

func (e wfEdit) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	ps := make([]string, len(passages))
	for i, p := range passages {
		ps[i] = e.edit(p)
	}
	return e.inner.Rerank(ctx, query, ps)
}

// wfPerCandidate is the decision model asked one question per candidate (the "noul" layout).
type wfPerCandidate struct{ c *d1Client }

func (w wfPerCandidate) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	items := dmIdentityItems(passages)
	res := w.c.ask(ctx, "wf", "per-candidate", w.c.layoutRequest(layNoul, query, items))
	if !res.ok() {
		return nil, fmt.Errorf("decision model: status %d: %v %s", res.Status, res.Transport, res.ErrMsg)
	}
	sc := dmLayoutScores(layNoul, res, items, len(passages))
	out := make([]float64, len(sc))
	for i, p := range sc {
		if p == nil {
			return nil, fmt.Errorf("decision model: no answer for candidate %d", i+1)
		}
		out[i] = *p
	}
	return out, nil
}

// wfWriter records what the hypothetical judge's writer wrote.
type wfWriter struct {
	inner diagChatWriter
	mu    sync.Mutex
	last  string
}

func (w *wfWriter) Write(ctx context.Context, system, question string) (string, error) {
	s, err := w.inner.Write(ctx, system, question)
	w.mu.Lock()
	w.last = s
	w.mu.Unlock()
	return s, err
}

var wfDateLine = regexp.MustCompile(`(?m)^Date: \d{4}-\d{2}-\d{2}[ \t]*\n?`)

func TestDiagWhereRetrievalFails(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	work, out := os.Getenv("SHOKA_WF_WORK"), os.Getenv("SHOKA_WF_OUT")
	embs := strings.Split(os.Getenv("SHOKA_WF_EMBEDDERS"), ",")
	mode := os.Getenv("SHOKA_WF_MODE")
	if work == "" || out == "" || os.Getenv("SHOKA_WF_EMBEDDERS") == "" || (mode != "measure" && mode != "demote" && mode != "recency") {
		t.Fatalf("DIAG FAIL: SHOKA_WF_WORK, SHOKA_WF_OUT, SHOKA_WF_EMBEDDERS and SHOKA_WF_MODE (measure|demote|recency) are all required")
	}
	if cached, what := libbench.QuestionSetCached(); !cached {
		t.Fatalf("NOT RUN: the datasets are not cached - %s. This diagnostic never fetches.", what)
	}
	for _, d := range []string{work, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
	}
	var mat wfMaterial
	if mode == "measure" || mode == "recency" {
		b, err := os.ReadFile(os.Getenv("SHOKA_WF_MATERIAL"))
		if err != nil {
			t.Fatalf("DIAG FAIL: SHOKA_WF_MATERIAL: %v", err)
		}
		if err := json.Unmarshal(b, &mat); err != nil {
			t.Fatalf("DIAG FAIL: material: %v", err)
		}
	}
	depths := []int{}
	if mode == "demote" {
		for _, s := range strings.Split(os.Getenv("SHOKA_WF_DEPTHS"), ",") {
			n, err := strconv.Atoi(strings.TrimSpace(s))
			if err != nil || n < 2 {
				t.Fatalf("DIAG FAIL: SHOKA_WF_DEPTHS=%q, want places >= 2", os.Getenv("SHOKA_WF_DEPTHS"))
			}
			depths = append(depths, n)
		}
		if len(depths) == 0 {
			t.Fatalf("DIAG FAIL: SHOKA_WF_DEPTHS is required in demote mode")
		}
	}
	// DERIVED: a hang bound over the whole diagnostic; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Hour)
	defer cancel()

	// the rankers
	bgeSvc, err := libbench.RankingService(cfg)
	if err != nil {
		t.Fatalf("DIAG FAIL: the configured cross-encoder: %v", err)
	}
	dcfg := loadDecisionConfig(t)
	if len(dcfg.Models) < 1 {
		t.Fatalf("DIAG FAIL: testdata/decision.yaml names no decision model")
	}
	s1Svc, err := llm.NewRanker(llm.LLMConfig{Provider: llm.RankProviderSystemOne, BaseURL: dcfg.URL, Model: dcfg.Models[0], RequestTimeout: cfg.RequestTimeout})
	if err != nil {
		t.Fatalf("DIAG FAIL: the systemone provider: %v", err)
	}
	dcfg.Model = dcfg.Models[0]
	devnull, _ := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	defer devnull.Close()
	per := wfPerCandidate{c: &d1Client{cfg: dcfg, log: devnull, http: &http.Client{Timeout: cfg.RequestTimeout}}}
	chatClient, err := llm.NewClient(llm.LLMConfig{Provider: cfg.Provider, BaseURL: cfg.BaseURL, Model: cfg.Model, Temperature: 0, RequestTimeout: cfg.RequestTimeout})
	if err != nil {
		t.Fatalf("DIAG FAIL: chat client: %v", err)
	}

	rowsf, err := os.OpenFile(filepath.Join(out, "rows.jsonl"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	enc := json.NewEncoder(rowsf)

	// dates of the commit-variant notes, by an opening of the note, for the "with" edit
	type dated struct{ key, date string }
	var datedNotes []dated
	for _, d := range mat.Docs {
		if strings.HasPrefix(d.Kind, "1") && strings.HasSuffix(d.Kind, "-commit") {
			body := d.Content
			if i := strings.Index(body, "\n\n"); i >= 0 {
				body = body[i+2:]
			}
			datedNotes = append(datedNotes, dated{genFold(body)[:min(60, len(genFold(body)))], d.Date})
		}
	}
	withDate := func(p string) string {
		if wfDateLine.MatchString(p) {
			return p
		}
		f := genFold(p)
		for _, n := range datedNotes {
			if strings.Contains(f, n.key) {
				return "Date: " + n.date + "\n" + p
			}
		}
		return p
	}
	withoutDate := func(p string) string { return wfDateLine.ReplaceAllString(p, "") }

	// the questions
	type wq struct {
		SetQuestion libbench.SetQuestion
		Kind, Var   string
		Lib         string
	}
	var qs []wq
	if mode == "measure" || mode == "recency" {
		for _, q := range mat.Questions {
			qs = append(qs, wq{libbench.SetQuestion{ID: q.ID, Source: "wf", Origin: "generated", Query: q.Query, Answers: q.Answers}, q.Kind, q.Variant, q.LibQuery})
		}
	} else {
		sc := libbench.SetCases()["dataset-questions"]
		dq, err := sc.Questions()
		if err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
		for _, q := range dq {
			qs = append(qs, wq{SetQuestion: q, Kind: q.Source})
		}
	}
	limit := 0
	if v := os.Getenv("SHOKA_WF_LIMIT"); v != "" {
		fmt.Sscanf(v, "%d", &limit)
	}
	if limit > 0 && limit < len(qs) {
		qs = qs[:limit]
	}
	t.Logf("configured: embed endpoint %s; limit %d, read places %d; mode %s; %d questions; depths %v", cfg.BaseURL, libbench.RankLimit(), libbench.RankSeatCut(), mode, len(qs), depths)

	const ns, proj = "wf", "set"
	capt := &wfCapture{}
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
		docs, derr := libbench.QuestionSetDocs()
		if derr != nil {
			t.Fatalf("DIAG FAIL: %v", derr)
		}
		removed := map[string]bool{}
		for _, p := range mat.Removed {
			removed[p] = true
		}
		round := map[int][]wfDoc{}
		for _, d := range mat.Docs {
			round[d.Round] = append(round[d.Round], d)
		}
		for _, d := range docs {
			if !removed[d.Path] {
				if err := w.Write(d.Path, d.Content); err != nil {
					t.Fatalf("DIAG FAIL: %v", err)
				}
			}
		}
		for _, d := range round[0] {
			if err := w.Write(d.Path, d.Content); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
		}
		if !w.Sync() {
			t.Fatalf("DIAG FAIL: the WAL did not drain")
		}
		var rounds []int
		for r := range round {
			if r > 0 {
				rounds = append(rounds, r)
			}
		}
		sort.Ints(rounds)
		for _, r := range rounds {
			// DERIVED: a commit's time has the resolution of a second; the next round is written
			// after the second has passed so the rounds differ on the record.
			time.Sleep(1200 * time.Millisecond)
			for _, d := range round[r] {
				if err := w.Write(d.Path, d.Content); err != nil {
					t.Fatalf("DIAG FAIL: %v", err)
				}
			}
			if !w.Sync() {
				t.Fatalf("DIAG FAIL: the WAL did not drain")
			}
		}
		t.Logf("%-18s corpus: %d documents written (%d removed, %d added)", E, w.Count(), len(mat.Removed), len(mat.Docs))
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
		if mode == "recency" {
			// no judge at all: the shipped no-ranking path, whose reading is the one the recency place decides
			s.SetRerankJudge(nil)
		}
		wr := &wfWriter{inner: diagChatWriter{to: chatClient}}
		selfJudge, serr2 := search.Hypothetical(wr, built)
		if serr2 != nil {
			t.Fatalf("DIAG FAIL: the hypothetical judge: %v", serr2)
		}

		type arm struct {
			name  string
			judge search.Judge
			self  bool
		}
		plain := []arm{{"bge", search.Sending(bgeSvc), false}, {"s1", search.Sending(s1Svc), false}}
		kind1 := []arm{
			{"bge.with", search.Sending(wfEdit{bgeSvc, withDate}), false}, {"bge.without", search.Sending(wfEdit{bgeSvc, withoutDate}), false},
			{"s1.with", search.Sending(wfEdit{s1Svc, withDate}), false}, {"s1.without", search.Sending(wfEdit{s1Svc, withoutDate}), false},
			{"s1per.with", search.Sending(wfEdit{per, withDate}), false}, {"s1per.without", search.Sending(wfEdit{per, withoutDate}), false},
		}
		ask := func(q wq, phrase, phraseName, armName string, j search.Judge, depth int, perm []int) wfRow {
			capt.reset()
			capt.mu.Lock()
			capt.inner, capt.perm = j, perm
			capt.mu.Unlock()
			sq := q.SetQuestion
			sq.Query = phrase
			wr.mu.Lock()
			wr.last = ""
			wr.mu.Unlock()
			ans := libbench.AskSetQuestion(ctx, s, ns, proj, sq)
			capt.mu.Lock()
			defer capt.mu.Unlock()
			wr.mu.Lock()
			hypo := wr.last
			wr.mu.Unlock()
			row := wfRow{Embedder: E, ID: sq.ID, Kind: q.Kind, Variant: q.Var, Phrase: phraseName, Arm: armName, Depth: depth,
				Pool: capt.pool, Evals: capt.evals, Scores: capt.scores, Refusal: capt.refusal, Asked: capt.asked,
				Paths: ans.Paths, AnswerAt: ans.AnswerAt, Read: ans.Read, Hypo: hypo, JudgeMS: capt.ms}
			if err := enc.Encode(row); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
			return row
		}
		placeOf := func(row wfRow, answers []string) int {
			for i, k := range row.Pool {
				for _, a := range answers {
					if k == a {
						return i + 1
					}
				}
			}
			return 0
		}

		for qi, q := range qs {
			if mode == "demote" {
				cap0 := ask(q, q.SetQuestion.Query, "q", "fused", nil, 0, nil)
				if placeOf(cap0, q.SetQuestion.Answers) == 1 && len(cap0.Pool) >= depths[len(depths)-1] {
					for _, a := range plain {
						ask(q, q.SetQuestion.Query, "q", a.name, a.judge, 0, nil)
						for _, d := range depths {
							perm := make([]int, 0, len(cap0.Pool))
							for i := 1; i < d; i++ {
								perm = append(perm, i)
							}
							perm = append(perm, 0)
							for i := d; i < len(cap0.Pool); i++ {
								perm = append(perm, i)
							}
							ask(q, q.SetQuestion.Query, "q", a.name, a.judge, d, perm)
						}
					}
				}
			} else if mode == "recency" {
				ask(q, q.SetQuestion.Query, "q", "nojudge", nil, 0, nil)
				if q.Lib != "" && strings.TrimSpace(q.Lib) != strings.TrimSpace(q.SetQuestion.Query) {
					ask(q, q.Lib, "lib", "nojudge", nil, 0, nil)
				}
			} else {
				phrases := []struct{ name, text string }{{"q", q.SetQuestion.Query}}
				if q.Lib != "" && strings.TrimSpace(q.Lib) != strings.TrimSpace(q.SetQuestion.Query) {
					phrases = append(phrases, struct{ name, text string }{"lib", q.Lib})
				}
				arms := plain
				if strings.HasPrefix(q.Kind, "1") {
					arms = kind1
				}
				for _, ph := range phrases {
					base := ask(q, ph.text, ph.name, "fused", nil, 0, nil)
					for _, a := range arms {
						ask(q, ph.text, ph.name, a.name, a.judge, 0, nil)
					}
					if p := placeOf(base, q.SetQuestion.Answers); ph.name == "q" || p == 0 || p > 3 {
						ask(q, ph.text, ph.name, "self", selfJudge, 0, nil)
					}
				}
			}
			if (qi+1)%25 == 0 || qi == len(qs)-1 {
				t.Logf("%-18s %d of %d questions done", E, qi+1, len(qs))
			}
		}
		s.SetRerankJudge(nil)
	}
}
