package librariansrc_test

// Is systemone's preference for options c11 and c21 the SPELLING of the ids or the POSITION
// (directive 2026-10-17-questions-over-the-datasets, section 2)
//
// reports/2026-10-17-the-rankers-on-the-datasets.md section 4: where the decision model did not put
// the MMLU answer first, its top option was at fused index 10 (c11) in 29 of 30 cases under one
// embedder and index 20 (c21) in 9 of 12 under the other, with near-flat probabilities. Two things
// move together in the provider's request: an option's id is spelled from its position (c%02d of
// i+1) and the options are written in the fused order. This diagnostic separates them on the SAME
// material - the 120 MMLU rows' own questions over the mmlu-recall corpus, per embedder, candidate
// set as the path builds it - by sending the decision wire its own request with the ids and the
// order varied independently.
//
// The candidate sets are captured through the path's own door (SearchFilesForAnswer) with a judge
// that records what the stage hands a ranker - the query, and each candidate's path and text, in the
// stage's order - and scores them in that order so the search proceeds unchanged. Nothing about the
// questions is chosen.
//
// Each captured set is then sent to the decision endpoint (testdata/decision.yaml) in a grid:
//
//	ORDER   identity (the fused order) | reversed | shuffle 1 | shuffle 2 (seeded by decision.yaml's seed)
//	LABELS  c01-pos   c%02d of the request position + 1 (the provider's own spelling)
//	        c01-travel the id c%02d of the candidate's FUSED index + 1 stays on that candidate
//	        c00-pos   c%02d of the request position (zero based: c10 sits where c11 did)
//	        num-pos   1, 2, ... by request position
//	        let-pos   A, B, ... Z, AA, ... by request position
//	        opq-pos   fixed seeded four-character ids, bound to the request position
//	        opq-travel the same ids, bound to the fused index (they travel with the candidate)
//
// "pos" labels follow the request position, so with a fixed order they ask whether the preference
// follows a SPELLING (the same label sits on another position when the spelling is shifted) or a
// POSITION; "travel" labels follow the candidate, so under another order they ask whether the
// preference follows a LABEL (the label c11 now sits on another position) or the position. The
// identity-order c01-pos cell is the provider's request, sent twice (the repeat is the endpoint's
// own noise). The duplicates (identity order with travelling labels is the same request as with
// positional ones) are not sent.
//
// The request is the provider's wire (rank_systemone.go): {state, questions:{q:{type:"choice",
// instructions, criteria:{id: text...}}}, model} with the instruction the provider's constant. The
// criteria object is written in request order by hand.
//
// Entered by name (the head refuses the hermetic scope):
//
//	SHOKA_LBL_WORK=<dir for the stores> SHOKA_LBL_OUT=<dir> \
//	SHOKA_LBL_EMBEDDERS=nomic-embed-text,embeddinggemma-2 \
//	shoka-test -scope diag -diag TestDiagSystemOneLabels -i-understand-this-reaches-a-backend

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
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

// lblSystemOneInstruction is the provider's constant, rank_systemone.go systemOneInstruction.
const lblSystemOneInstruction = "Choose the document that best answers the question in the state."

type lblSet struct {
	Embedder   string   `json:"embedder"`
	ID         string   `json:"id"`
	Query      string   `json:"query"`
	Answer     string   `json:"answer"`
	Paths      []string `json:"paths"`
	Texts      []string `json:"texts"`
	AnswerAt   int      `json:"fused_answer_position"` // 1-based among the candidates; 0 = not a candidate
	RowsSearch int      `json:"rows_returned"`
}

type lblRow struct {
	Embedder string             `json:"embedder"`
	ID       string             `json:"id"`
	Order    string             `json:"order"`
	Labels   string             `json:"labels"`
	Repeat   int                `json:"repeat"`
	Perm     []int              `json:"perm"` // fused index of the candidate written at request position i
	IDs      []string           `json:"ids"`  // the id written at request position i
	Probs    map[string]float64 `json:"probs"`
	Top      string             `json:"top_id"`
	TopPos   int                `json:"top_request_position"` // 0-based
	TopFused int                `json:"top_fused_index"`      // 0-based
	AnswerP  float64            `json:"answer_probability"`
	Status   int                `json:"status"`
	Err      string             `json:"error,omitempty"`
	MS       float64            `json:"ms"`
}

// lblCapture is a judge that records what the stage hands it and scores the candidates in the order
// handed over, so the search goes on with the fused order.
type lblCapture struct {
	mu     sync.Mutex
	phrase string
	paths  []string
	texts  []string
}

func (c *lblCapture) Rank(_ context.Context, phrase string, cs []search.Candidate) ([]search.Score, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.phrase, c.paths, c.texts = phrase, nil, nil
	out := make([]search.Score, len(cs))
	for i, it := range cs {
		c.paths = append(c.paths, it.Key())
		c.texts = append(c.texts, it.Chunk().Text())
		out[i] = search.Score{At: i, Value: float64(len(cs) - i)}
	}
	return out, nil
}

func lblLetters(i int) string { // A..Z, AA..AZ, BA..
	s := ""
	for n := i + 1; n > 0; n = (n - 1) / 26 {
		s = string(rune('A'+(n-1)%26)) + s
	}
	return s
}

func lblOpaque(seed int64, n int) []string {
	rng := rand.New(rand.NewSource(seed))
	const alpha = "abcdefghijklmnopqrstuvwxyz0123456789"
	seen := map[string]bool{}
	out := make([]string, 0, n)
	for len(out) < n {
		b := make([]byte, 4)
		for i := range b {
			b[i] = alpha[rng.Intn(len(alpha))]
		}
		if s := string(b); !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

func TestDiagSystemOneLabels(t *testing.T) {
	cfg := gateBenchConfig(t) // a ladder head: refuses in the hermetic scope by construction
	dcfg := loadDecisionConfig(t)
	work, out := os.Getenv("SHOKA_LBL_WORK"), os.Getenv("SHOKA_LBL_OUT")
	embs := strings.Split(os.Getenv("SHOKA_LBL_EMBEDDERS"), ",")
	if work == "" || out == "" || os.Getenv("SHOKA_LBL_EMBEDDERS") == "" {
		t.Fatalf("DIAG FAIL: SHOKA_LBL_WORK, SHOKA_LBL_OUT and SHOKA_LBL_EMBEDDERS are all required")
	}
	if len(dcfg.Models) != 1 {
		t.Fatalf("DIAG FAIL: testdata/decision.yaml names %d decision models, want the one", len(dcfg.Models))
	}
	if cached, what := libbench.DatasetCached(); !cached {
		t.Fatalf("NOT RUN: the downloaded datasets are not cached - %s. This diagnostic never fetches.", what)
	}
	for _, d := range []string{work, out} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
	}

	// ---- the questions: every MMLU row's own, as the dataset gives it ------------------------------
	type q struct{ id, query, answer string }
	var qs []q
	cats, _ := filepath.Glob(filepath.Join(libbench.DatasetCacheDirs()[0], "*.json"))
	sort.Strings(cats)
	if len(cats) != 6 {
		t.Fatalf("DIAG FAIL: %d mmlu category files, want 6", len(cats))
	}
	for _, f := range cats {
		cat := strings.TrimSuffix(filepath.Base(f), ".json")
		var rows []struct {
			Question string `json:"question"`
		}
		dsReadJSON(t, f, &rows)
		for i, r := range rows {
			qs = append(qs, q{cat + "/q" + fmt3(i+1), r.Question, "benchmark/" + cat + "/q" + fmt3(i+1) + ".md"})
		}
	}
	if len(qs) != 120 {
		t.Fatalf("DIAG FAIL: %d MMLU questions, want 120", len(qs))
	}

	setsf, err := os.Create(filepath.Join(out, "sets.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer setsf.Close()
	rowsf, err := os.Create(filepath.Join(out, "rows.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer rowsf.Close()
	setsEnc, rowsEnc := json.NewEncoder(setsf), json.NewEncoder(rowsf)

	// DERIVED: a hang bound over the whole diagnostic; go test -timeout bounds it too.
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Hour)
	defer cancel()
	places, limit := librarian.AutoReadPlaces(), libbench.RankLimit()
	opaque := lblOpaque(dcfg.Seed, 64)
	forms := []string{"c01-pos", "c01-travel", "c00-pos", "num-pos", "let-pos", "opq-pos", "opq-travel"}
	orders := []string{"identity", "reversed", "shuffle1", "shuffle2"}
	t.Logf("configured: embed endpoint %s, decision endpoint %s model %q; limit %d, read places %d; grid %d orders x %d label forms",
		cfg.BaseURL, dcfg.URL, dcfg.Models[0], limit, places, len(orders), len(forms))

	reqlog, err := os.Create(filepath.Join(out, "requests.jsonl"))
	if err != nil {
		t.Fatalf("DIAG FAIL: %v", err)
	}
	defer reqlog.Close()
	hc := &d1Client{cfg: dcfg, http: &http.Client{Timeout: cfg.RequestTimeout}, log: reqlog}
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
		const ns, proj = "lbl", "recall"
		if err := s.CreateProject(ns, proj); err != nil {
			t.Fatalf("DIAG FAIL: %v", err)
		}
		w := libbench.NewStoreWriter(s, ns, proj)
		if err := libbench.Cases["mmlu-recall"].Build(ctx, w); err != nil {
			t.Fatalf("DIAG FAIL: building mmlu-recall: %v", err)
		}
		t.Logf("%-18s corpus: %d documents written", E, w.Count())
		if !s.WaitForWAL(storage.WALDrainCeiling) {
			t.Fatalf("DIAG FAIL: the WAL did not drain")
		}
		// The store's capacity rung is not allowed to read the endpoint's metadata (nometadata_test.go).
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

		capt := &lblCapture{}
		s.SetRerankJudge(capt)
		var sets []lblSet
		for _, qq := range qs {
			res, qerr := s.SearchFilesForAnswer(ctx, ns, proj, qq.query, "content", limit, "", "", search.Band(""), places, nil)
			if qerr != nil {
				t.Fatalf("DIAG FAIL: search %s: %v", qq.id, qerr)
			}
			capt.mu.Lock()
			set := lblSet{Embedder: E, ID: qq.id, Query: qq.query, Answer: qq.answer, Paths: capt.paths, Texts: capt.texts, RowsSearch: len(res.Matches)}
			phrase := capt.phrase
			capt.mu.Unlock()
			if len(set.Paths) == 0 {
				t.Fatalf("DIAG FAIL: %s %s: the stage handed the judge nothing", E, qq.id)
			}
			if phrase != qq.query {
				t.Fatalf("DIAG FAIL: %s %s: the judge was handed the phrase %q, not the question", E, qq.id, phrase)
			}
			for i, p := range set.Paths {
				if p == qq.answer && set.AnswerAt == 0 {
					set.AnswerAt = i + 1
				}
			}
			sets = append(sets, set)
			if err := setsEnc.Encode(set); err != nil {
				t.Fatalf("DIAG FAIL: %v", err)
			}
		}
		s.SetRerankJudge(nil)
		t.Logf("%-18s captured %d candidate sets", E, len(sets))

		// ---- the grid ------------------------------------------------------------------------------
		sent := 0
		for si, set := range sets {
			n := len(set.Paths)
			for _, ord := range orders {
				perm := make([]int, n)
				for i := range perm {
					perm[i] = i
				}
				switch ord {
				case "reversed":
					for i := range perm {
						perm[i] = n - 1 - i
					}
				case "shuffle1", "shuffle2":
					k := int64(1)
					if ord == "shuffle2" {
						k = 2
					}
					rng := rand.New(rand.NewSource(dcfg.Seed*1000003 + int64(si)*31 + k))
					rng.Shuffle(n, func(a, b int) { perm[a], perm[b] = perm[b], perm[a] })
				}
				for _, form := range forms {
					if ord == "identity" && (form == "c01-travel" || form == "opq-travel") {
						continue // the same request as the positional form under the identity order
					}
					reps := 1
					if ord == "identity" && form == "c01-pos" {
						reps = 2 // the provider's own request, twice: the endpoint's noise
					}
					ids := make([]string, n)
					for pos := 0; pos < n; pos++ {
						switch form {
						case "c01-pos":
							ids[pos] = fmt.Sprintf("c%02d", pos+1)
						case "c01-travel":
							ids[pos] = fmt.Sprintf("c%02d", perm[pos]+1)
						case "c00-pos":
							ids[pos] = fmt.Sprintf("c%02d", pos)
						case "num-pos":
							ids[pos] = strconv.Itoa(pos + 1)
						case "let-pos":
							ids[pos] = lblLetters(pos)
						case "opq-pos":
							ids[pos] = opaque[pos]
						case "opq-travel":
							ids[pos] = opaque[perm[pos]]
						}
					}
					for r := 0; r < reps; r++ {
						row := lblAsk(ctx, hc, dcfg, set, ord, form, r, perm, ids)
						row.Embedder, row.ID = E, set.ID
						if err := rowsEnc.Encode(row); err != nil {
							t.Fatalf("DIAG FAIL: %v", err)
						}
						sent++
						if row.Err != "" {
							t.Logf("%s %s %s/%s: %s", E, set.ID, ord, form, row.Err)
						}
					}
				}
			}
			if (si+1)%20 == 0 || si == len(sets)-1 {
				t.Logf("%-18s %d of %d sets done, %d requests sent", E, si+1, len(sets), sent)
			}
		}
	}
}

// lblAsk sends one request: the candidates in the order perm, under the ids ids.
func lblAsk(ctx context.Context, hc *d1Client, dcfg decisionConfig, set lblSet, ord, form string, rep int, perm []int, ids []string) lblRow {
	row := lblRow{Order: ord, Labels: form, Repeat: rep, Perm: perm, IDs: ids}
	crit := dmOrderedObject(ids, func(k string) []byte {
		for pos, id := range ids {
			if id == k {
				return dmJsonOf(set.Texts[perm[pos]])
			}
		}
		return []byte("null")
	})
	body := dmJsonOf(map[string]any{
		"state": set.Query,
		"questions": map[string]any{"q": map[string]json.RawMessage{
			"type":         dmJsonOf("choice"),
			"instructions": dmJsonOf(lblSystemOneInstruction),
			"criteria":     crit,
		}},
		"model": dcfg.Models[0],
	})
	res := hc.ask(ctx, "labels", ord+"/"+form, body)
	row.Status, row.MS = res.Status, float64(res.Latency)/float64(time.Millisecond)
	switch {
	case res.Transport != nil:
		row.Err = res.Transport.Error()
		return row
	case !res.ok():
		row.Err = fmt.Sprintf("status %d: %s", res.Status, res.ErrMsg)
		return row
	}
	ans, ok := res.Answers["q"]
	if !ok {
		row.Err = "no answer to q"
		return row
	}
	row.Probs = ans.Probabilities
	best := -1.0
	for pos, id := range ids { // ties go to the earlier request position, as the stage's stable sort does
		p := ans.Probabilities[id]
		if p > best {
			best, row.Top, row.TopPos, row.TopFused = p, id, pos, perm[pos]
		}
	}
	for pos, id := range ids {
		if set.Paths[perm[pos]] == set.Answer {
			row.AnswerP = ans.Probabilities[id]
		}
	}
	return row
}
