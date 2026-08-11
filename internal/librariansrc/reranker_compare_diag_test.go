package librariansrc_test

// A dedicated cross-encoder against the 13 recorded phrasings (2026-08-07).
//
// 2026-08-04-design-c5-ranking measured reranking as the only intervention that moved
// the auto-read set, and recorded that no dedicated cross-encoder was present on the
// host. Two are now available, so the comparison it could not make can be made: same
// corpus copy, same 13 phrasings, same target, same top-30 candidate set from
// RRF(cosine, BM25) whose recall@30 was 13/13.
//
// The candidate set and the passages are built the way the SHIPPED reranker builds
// them (pkg/librarian/rerank.go: 30 candidates, read at the hit's offset, 30 lines,
// 700 chars) so the numbers compare against gpt-oss:20b's rather than merely being new.
//
// NOTHING here is keyed to a particular backend. The endpoint, the model name and the
// label all come from the environment with the defaults stated below, and a backend
// that does not answer fails the test naming exactly what was configured — a reranker
// column must never be filled by a silent fallback.
//
// The call shape is the /v1/rerank contract (query + documents -> index + score), which
// is what a cross-encoder exposes; it is NOT Shoka's chat API, and that difference is
// itself part of the finding.
//
// INERT unless SHOKA_XRERANK is set.
//
//	SHOKA_XRERANK=1 SHOKA_DIAG_DATA=<copy>/data \
//	SHOKA_XRERANK_URL=http://127.0.0.1:18123/v1/rerank SHOKA_XRERANK_LABEL=bge-reranker-v2-m3 \
//	  go test ./internal/librariansrc/ -run TestRerankerCompareDiag -v -count=1 -timeout 60m

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

const (
	// These mirror pkg/librarian/rerank.go's rerankCandidates / rerankPassageLines /
	// rerankPassageChars. They are repeated rather than exported because this measures
	// the shipped shape; it must not change it.
	xrerankCandidates   = 30
	xrerankPassageLines = 30
	xrerankPassageChars = 700
)

// xrerankPhrasings are the thirteen recorded in 2026-08-04-design-c5-ranking §1.2, in
// that order. Twelve are phrasings the model itself issued; the last is the user's
// question verbatim. Five contain the word "selectable" and eight do not, and the
// directive requires those two groups to be reported apart.
var xrerankPhrasings = []string{
	"Handler",
	"handler_agent",
	"Handler agent",
	"handler agent per",
	"handler agent per order",
	"handler agent per Order",
	"Handler agent per Order",
	"Handler agent selectable",
	"Handler agent selectable per Order",
	"per Order handler",
	"selectable Handler",
	"selectable per Order",
	"Is the Handler agent selectable per Order, or is it a single fixed configuration?",
}

// xrerankQuestion is what the reranker is told the user asked. The shipped reranker is
// given the QUESTION, not the search query, so this is held constant across phrasings
// exactly as production does it.
const xrerankQuestion = "Is the Handler agent selectable per Order, or is it a single fixed configuration?"

// xrerankAnswerLiteral is the literal that makes the target answer the question. §3.2
// of the directive asks whether a reranker ever surfaces the passage containing it
// rather than the document.
const xrerankAnswerLiteral = "--model haiku"

func xrerankSelectable(q string) bool {
	return strings.Contains(strings.ToLower(q), "selectable")
}

// xrerankDecoys are the documents the recorded measurements named as the wall. Two of
// them are the ONLY documents in that corpus containing the word "selectable", and both
// are about a UI tile for switching agents rather than about the Handler; the other two
// are what gpt-oss:20b scored a full 10/10 when asked pointwise. Tracking where a
// reranker puts them is what separates "it crossed the barrier" from "it got lucky on
// the target": a judge that still ranks these top has hit the same wall.
//
// They are a default, not a constant — a different corpus has different decoys, and
// SHOKA_XRERANK_DECOYS (comma-separated) replaces the list.
var xrerankDefaultDecoys = []string{
	// The only two documents in the corpus containing "selectable" (design §1.1).
	"directives/2026-07-22-verify-switch-agent-tile-ux.md",
	"directives/2026-07-19-recheck-button-tile-against-design-text.md",
	// Scored 10/10 by gpt-oss:20b asked pointwise (design §3.3), and the top of the
	// cosine ranking for the hardest phrasing (design §2.4).
	"design/2026-07-20-outstanding-unimplemented-items.md",
	"directives/2026-07-22-wire-switch-agent-timeline.md",
	"reports/2026-07-22-wire-switch-agent-timeline-complete.md",
	"reports/2026-07-22-expose-switch-agent-retry-complete.md",
}

func xrerankDecoys() []string {
	if v := os.Getenv("SHOKA_XRERANK_DECOYS"); v != "" {
		var out []string
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
		return out
	}
	return xrerankDefaultDecoys
}

type xrerankHit struct {
	Index int     `json:"index"`
	Score float64 `json:"relevance_score"`
}

type xrerankReply struct {
	Results []xrerankHit `json:"results"`
	Error   any          `json:"error"`
}

// xrerankConfig is the whole of what this harness knows about the backend. Everything
// is an environment variable with a stated default so the measurement is not keyed to
// the host it first ran on.
type xrerankConfig struct {
	url   string
	model string
	label string
	style string // "rerank" (a /v1/rerank cross-encoder) or "qwen3" (yes/no logprobs)
}

// xrerankStyleQwen3 drives a Qwen3-Reranker the way its model card documents: the pair is
// put in a fixed prompt, ONE token is generated, and the judgement is read from the
// logprobs of "yes" against "no". It needs no rerank endpoint — only an ordinary
// completion call that returns logprobs and does not impose a chat template.
const xrerankStyleQwen3 = "qwen3"

func xrerankConf() xrerankConfig {
	style := slotEnv("SHOKA_XRERANK_STYLE", "rerank")
	url := "http://127.0.0.1:18123/v1/rerank"
	model := ""
	if style == xrerankStyleQwen3 {
		url = "http://localhost:11434/api/generate"
		model = "dengcao/Qwen3-Reranker-4B:Q4_K_M"
	}
	return xrerankConfig{
		url:   slotEnv("SHOKA_XRERANK_URL", url),
		model: slotEnv("SHOKA_XRERANK_MODEL", model), // omitted from a rerank request when empty
		label: slotEnv("SHOKA_XRERANK_LABEL", "cross-encoder"),
		style: style,
	}
}

// The prompt is the Qwen3-Reranker model card's, verbatim, including the pre-closed
// thinking block that puts the judgement at the very first generated token.
const (
	xqwenPrefix = "<|im_start|>system\nJudge whether the Document meets the requirements based " +
		"on the Query and the Instruct provided. Note that the answer can only be \"yes\" or " +
		"\"no\".<|im_end|>\n<|im_start|>user\n"
	xqwenSuffix   = "<|im_end|>\n<|im_start|>assistant\n<think>\n\n</think>\n\n"
	xqwenInstruct = "Given a web search query, retrieve relevant passages that answer the query"
	// xqwenTopLogprobs is ollama's documented maximum; asking for more is a 400.
	xqwenTopLogprobs = 20
)

type xqwenToken struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
}

type xqwenReply struct {
	Response string `json:"response"`
	Error    string `json:"error"`
	Logprobs []struct {
		xqwenToken
		Top []xqwenToken `json:"top_logprobs"`
	} `json:"logprobs"`
}

// scoreQwen3One returns logprob(yes) - logprob(no) for one pair, and whether a floor had
// to stand in for a token the top-20 did not contain.
//
// ollama caps top_logprobs at 20, so a clearly irrelevant passage returns no case-variant
// of "yes" at all. Treating that as probability zero would tie every such passage at
// exactly the same score and destroy the ordering this exists to produce; the smallest
// logprob actually returned is a true upper bound on the missing one and is used instead.
// How often that happens is counted and reported — an approximation nobody counts is an
// assumption.
func (c xrerankConfig) scoreQwen3One(ctx context.Context, query, doc string) (float64, bool, error) {
	body := map[string]any{
		"model":  c.model,
		"prompt": xqwenPrefix + "<Instruct>: " + xqwenInstruct + "\n<Query>: " + query + "\n<Document>: " + doc + xqwenSuffix,
		"raw":    true, "stream": false,
		"options":      map[string]any{"temperature": 0, "num_predict": 1},
		"logprobs":     true,
		"top_logprobs": xqwenTopLogprobs,
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(buf))
	if err != nil {
		return 0, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 20 * time.Minute}).Do(req)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return 0, false, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var reply xqwenReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return 0, false, fmt.Errorf("unparseable reply: %v: %s", err, strings.TrimSpace(string(raw)))
	}
	if reply.Error != "" {
		return 0, false, fmt.Errorf("backend error: %s", reply.Error)
	}
	if len(reply.Logprobs) == 0 || len(reply.Logprobs[0].Top) == 0 {
		return 0, false, fmt.Errorf("no logprobs returned (response %q)", reply.Response)
	}
	var yes, no *float64
	floor := reply.Logprobs[0].Top[0].Logprob
	for _, t := range reply.Logprobs[0].Top {
		if t.Logprob < floor {
			floor = t.Logprob
		}
		switch strings.ToLower(strings.TrimSpace(t.Token)) {
		case "yes":
			if yes == nil {
				v := t.Logprob
				yes = &v
			}
		case "no":
			if no == nil {
				v := t.Logprob
				no = &v
			}
		}
	}
	if yes == nil && no == nil {
		// Neither token anywhere in the top 20 means this is not judging the question it
		// was asked. Refusing here is what stops a uniform-noise model from producing a
		// plausible-looking ranking table, which is exactly how the 0.6B GGUF failed.
		return 0, false, fmt.Errorf("neither \"yes\" nor \"no\" in the top %d tokens (first token %q)",
			xqwenTopLogprobs, reply.Logprobs[0].Token)
	}
	floored := yes == nil || no == nil
	if yes == nil {
		yes = &floor
	}
	if no == nil {
		no = &floor
	}
	return *yes - *no, floored, nil
}

// score sends one (query, passages) batch and returns the scores in candidate order.
// It returns an error rather than a partial result: a reranker that half-answered would
// produce a ranking that looks measured and is not.
// score returns one relevance score per candidate, in candidate order, plus how long the
// whole batch took and how many pairs needed the logprob floor (always 0 for a rerank
// endpoint, which returns a real score for every pair).
func (c xrerankConfig) score(ctx context.Context, query string, docs []string) ([]float64, time.Duration, int, error) {
	if c.style == xrerankStyleQwen3 {
		start := time.Now()
		out := make([]float64, len(docs))
		floored := 0
		for i, d := range docs {
			v, fl, err := c.scoreQwen3One(ctx, query, d)
			if err != nil {
				return nil, time.Since(start), floored, err
			}
			if fl {
				floored++
			}
			out[i] = v
		}
		return out, time.Since(start), floored, nil
	}
	s, took, err := c.scoreRerank(ctx, query, docs)
	return s, took, 0, err
}

// scoreRerank mirrors the SHIPPED client's shape (pkg/librarian/crossencoder.go): one
// (query, passage) pair per request, sequentially. It changed 2026-08-10 when the
// shipped client did, because this harness measures the shipped shape and a harness
// still batching would measure the position artefact the fix removed.
func (c xrerankConfig) scoreRerank(ctx context.Context, query string, docs []string) ([]float64, time.Duration, error) {
	out := make([]float64, len(docs))
	var total time.Duration
	for i, d := range docs {
		score, took, err := c.scoreRerankOne(ctx, query, d)
		total += took
		if err != nil {
			return nil, total, fmt.Errorf("passage %d of %d: %w", i+1, len(docs), err)
		}
		out[i] = score
	}
	// The shipped client verifies that the judge reproduces one of its own readings
	// before a ranking is used (2026-08-11). Mirrored here for the same reason the
	// one-pair shape is: this harness measures the SHIPPED shape, and a table taken
	// while the judge was packing candidates with another caller's traffic would be a
	// table of numbers the product would have refused.
	if len(docs) > 0 {
		again, took, err := c.scoreRerankOne(ctx, query, docs[0])
		total += took
		if err != nil {
			return nil, total, fmt.Errorf("verifying passage 1: %w", err)
		}
		if again != out[0] {
			return nil, total, fmt.Errorf("judge did not reproduce its own score for passage 1: %v then %v", out[0], again)
		}
	}
	return out, total, nil
}

func (c xrerankConfig) scoreRerankOne(ctx context.Context, query, doc string) (float64, time.Duration, error) {
	body := map[string]any{"query": query, "documents": []string{doc}, "top_n": 1}
	if c.model != "" {
		body["model"] = c.model
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(buf))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	xrerankCapture("req", buf, req.Header)

	start := time.Now()
	resp, err := (&http.Client{Timeout: 20 * time.Minute}).Do(req)
	if err != nil {
		return 0, time.Since(start), err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	took := time.Since(start)
	xrerankCapture("resp", raw, resp.Header)
	if resp.StatusCode != http.StatusOK {
		return 0, took, fmt.Errorf("status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var reply xrerankReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return 0, took, fmt.Errorf("unparseable reply: %v: %s", err, strings.TrimSpace(string(raw)))
	}
	if reply.Error != nil {
		return 0, took, fmt.Errorf("backend error: %v", reply.Error)
	}
	if len(reply.Results) != 1 {
		return 0, took, fmt.Errorf("scored %d results for 1 passage", len(reply.Results))
	}
	if reply.Results[0].Index != 0 {
		return 0, took, fmt.Errorf("index %d out of range for 1 passage", reply.Results[0].Index)
	}
	return reply.Results[0].Score, took, nil
}

// xrerankOrder returns the candidate indices sorted by descending score, ties broken by
// the retrieval order so a backend that scores everything equally reproduces the input
// ranking rather than an arbitrary one.
func xrerankOrder(scores []float64) []int {
	idx := make([]int, len(scores))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
	return idx
}

// xrerankBest reduces per-window scores to per-candidate scores by taking the best
// window, exactly as the shipped reranker does.
func xrerankBest(scores []float64, owner []int, n int) []float64 {
	best := make([]float64, n)
	seen := make([]bool, n)
	for i, s := range scores {
		if i >= len(owner) {
			break
		}
		o := owner[i]
		if !seen[o] || s > best[o] {
			best[o], seen[o] = s, true
		}
	}
	return best
}

// xrerankPassage builds one candidate's excerpt exactly as the shipped reranker does.
func xrerankPassage(ctx context.Context, c librarian.Corpus, h librarian.Hit) string {
	return xrerankPassageAt(ctx, c, h, h.Offset, xrerankPassageChars)
}

// xrerankDistinctSorted returns the distinct positions in ascending order, so a passage
// reads the way its document does.
func xrerankDistinctSorted(in []int) []int {
	seen := map[int]bool{}
	out := in[:0:0]
	for _, n := range in {
		if !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func xrerankHas(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}

// xrerankPassageAt is xrerankPassage at an arbitrary line, so the two windows differ in
// nothing but where they start.
func xrerankPassageAt(ctx context.Context, c librarian.Corpus, h librarian.Hit, offset, limit int) string {
	text := h.Snippet
	if data, err := c.Read(ctx, h.Path, offset, xrerankPassageLines); err == nil && len(data) > 0 {
		text = string(data)
	}
	text = strings.Join(strings.Fields(text), " ")
	if trimmed, dropped := librarian.TruncateToChars(text, limit); dropped > 0 {
		return trimmed + "…"
	}
	return text
}

type xrerankRow struct {
	query      string
	selectable bool
	before     int // 1-based rank of the target in the fused candidate set, -1 if absent
	after      int // 1-based rank after reranking, -1 if absent
	took       time.Duration
	windows    int      // passages actually scored for this query (candidates + second windows)
	above      []string // what the reranker put above the target
	decoyBest  int      // best rank any named decoy reached after reranking, -1 if none present
	decoyPath  string
	floored    int // pairs whose yes/no probability needed the logprob floor (qwen3 style only)
}

func xrerankAgg(rows []xrerankRow, get func(xrerankRow) int) string {
	var le3, le5, le10 int
	var ranks []int
	for _, r := range rows {
		v := get(r)
		if v < 0 {
			continue
		}
		ranks = append(ranks, v)
		if v <= 3 {
			le3++
		}
		if v <= 5 {
			le5++
		}
		if v <= 10 {
			le10++
		}
	}
	med := "—"
	if len(ranks) > 0 {
		sort.Ints(ranks)
		med = fmt.Sprintf("%d", ranks[len(ranks)/2])
	}
	return fmt.Sprintf("<=3 %d/%d | <=5 %d/%d | <=10 %d/%d | median %s",
		le3, len(rows), le5, len(rows), le10, len(rows), med)
}

// --- The candidate-window rules, shipped and rejected, in one harness ---------------
//
// A reranker judges each candidate on an excerpt, and WHICH excerpt is a design decision
// that has been made three ways. This table exists so all three are runnable side by side
// against the acceptance case, rather than two of them surviving as prose in a doc comment
// (2026-08-08 "clean the mainline"). It follows temporal_slot_diag_test.go's `rules` table,
// which does the same for the recency slot's rejected eligibility rules.
//
// Run every rule with SHOKA_XRERANK_RULES=all; the default measures the shipped one only,
// so the acceptance case costs what it always did.
type xrerankWindowRule struct {
	name string
	// extra returns the lines, besides the hit's own, that a candidate is judged at.
	extra func(h librarian.Hit) []int
	// verdict is what this rule scored and why it lost, carried WITH the code so a reader
	// of the artifact learns it without finding the report.
	verdict string
}

var xrerankWindowRules = []xrerankWindowRule{
	{
		name:  "hit-only",
		extra: func(librarian.Hit) []int { return nil },
		verdict: "SUPERSEDED (until 2026-08-08, fe4c0a4). One 30-line window at the hit's " +
			"offset. Judges a document on the wrong page when its match and its answer are " +
			"in different places: 125681f measured the same corrective at cross-encoder " +
			"rank 3 on one query and 4 on another, identical fused rank 8, purely because " +
			"offset 179 reads \"convert hosted repositories from non-bare to bare\" and " +
			"offset 23 reads \"pull-from-seed WORKS today\". Scored <=3 11/13 | WITHOUT " +
			"selectable 7/8 | WITH selectable 4/5, at 1.00 windows per candidate and 4.15s " +
			"per search. See reports/2026-08-08-where-does-the-corrective-land-complete.md.",
	},
	{
		name: "hit + best chunk",
		extra: func(h librarian.Hit) []int {
			if h.ChunkOffset == nil || *h.ChunkOffset == h.Offset {
				return nil
			}
			return []int{*h.ChunkOffset}
		},
		verdict: "SUPERSEDED (until 2026-08-10) — was the shipped rule from fe4c0a4. Adds the " +
			"document's best chunk against the QUERY when the corpus determined a different " +
			"place, which is only an exact hit. Scored <=3 11/13 | WITHOUT 7/8 | WITH 4/5 — " +
			"every row identical to hit-only on this corpus — at 1.08 windows per candidate " +
			"and 4.50s per search. Superseded because both its anchors belong to the QUERY " +
			"while the judge is asked about the QUESTION: on the generated q005 both name " +
			"the title page and the answer sits at line 98. See " +
			"reports/2026-08-08-judge-on-more-than-one-window-complete.md and the 2026-08-10 " +
			"fix-the-two-losses report.",
	},
	{
		name: "hit + best chunk + question chunk",
		extra: func(h librarian.Hit) []int {
			var out []int
			if h.ChunkOffset != nil && *h.ChunkOffset != h.Offset {
				out = append(out, *h.ChunkOffset)
			}
			if h.QuestionOffset != nil && *h.QuestionOffset != h.Offset {
				out = append(out, *h.QuestionOffset)
			}
			return out
		},
		verdict: "SHIPPED (2026-08-10) — mirrors passageLines. Adds the document's best " +
			"stored chunk against the QUESTION, from vectors the index already holds (one " +
			"question embedding per Ask, no per-candidate embedding). The judge is asked " +
			"about the question, so at least one window is anchored by it; a hit with no " +
			"question anchor keeps the anchors it had. The probe record shows this cannot " +
			"alone re-rank the generated q005 (the value line scores 2.33 against a " +
			"near-miss window at 3.07, and dilution costs more) — it is the coherent " +
			"construction, not a corpus-specific rescue. See the 2026-08-10 " +
			"fix-the-two-losses report.",
	},
	{
		name: "hit + best chunk + opening",
		extra: func(h librarian.Hit) []int {
			var out []int
			if h.ChunkOffset != nil && *h.ChunkOffset != h.Offset {
				out = append(out, *h.ChunkOffset)
			}
			if h.Offset != 0 {
				dup := false
				for _, n := range out {
					if n == 0 {
						dup = true
					}
				}
				if !dup {
					out = append(out, 0)
				}
			}
			return out
		},
		verdict: "REJECTED (2026-08-08). Also judges every candidate at its opening. " +
			"IMPROVES this acceptance case — <=3 12/13 | <=5 13/13 | WITHOUT 8/8 | WITH " +
			"<=5 5/5, with \"selectable per Order\" moving 23 -> 5, which no method but bge " +
			"had ever moved — and REGRESSES the case the work existed for: on the pinned " +
			"`GitCote bare` set the corrective falls from rerank rank 3 to 5, out of the " +
			"auto-read seats, and the answer from 5 of 5 correct to 1 of 5. Cost 1.97 " +
			"windows per candidate and 8.13s per search. A blanket window does not add " +
			"evidence about one document; it changes what all of them are compared on, and " +
			"the documents with the most on-topic OPENINGS are the ones that discuss the " +
			"question rather than resolve it. See " +
			"reports/2026-08-08-judge-on-more-than-one-window-complete.md §3.",
	},
}

// xrerankSelectedRules is the shipped rule by default, or every rule under
// SHOKA_XRERANK_RULES=all, so a re-test of a rejected construction is one variable away.
func xrerankSelectedRules() []xrerankWindowRule {
	if os.Getenv("SHOKA_XRERANK_RULES") == "all" {
		return xrerankWindowRules
	}
	for _, r := range xrerankWindowRules {
		if r.name == "hit + best chunk + question chunk" {
			return []xrerankWindowRule{r}
		}
	}
	return xrerankWindowRules
}

func TestRerankerCompareDiag(t *testing.T) {
	if os.Getenv("SHOKA_XRERANK") == "" {
		t.Skip("SHOKA_XRERANK unset — reranker measurement, not part of the gate")
	}
	conf := xrerankConf()
	target := slotEnv("SHOKA_XRERANK_TARGET", "reports/2026-07-17-initial-vertical-slice-complete.md")
	s, corpus, ns, proj := slotDiagCorpus(t)
	defer s.Close()
	// The chunk filter carries the QUESTION, and since 2026-08-10 it is also what lets
	// Search populate each hit's QuestionOffset — the shipped rule's third anchor. The
	// harness measures the shipped shape, so it wires the filter exactly as production
	// does; without this the question-chunk rule would silently measure the superseded
	// two-anchor construction.
	if xe, xerr := llm.NewEmbedder(llm.LLMConfig{Provider: "openai",
		BaseURL: slotEnv("SHOKA_DIAG_BASE", "http://localhost:11434/v1"),
		Model:   slotEnv("SHOKA_DIAG_EMBED", "nomic-embed-text")}); xerr == nil {
		corpus.WithChunkFilter(replayEmbed{xe}, xrerankQuestion)
	} else {
		t.Logf("chunk-filter embedder unavailable (%v): hits carry no question anchor", xerr)
	}
	t.Logf("reranker=%q url=%s model=%q | corpus=%s/%s target=%s",
		conf.label, conf.url, conf.model, ns, proj, target)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()

	// Prove the backend answers BEFORE any measurement, and fail naming what was
	// configured. A column filled by a backend that was never reached is worse than an
	// empty one.
	probe, _, _, err := conf.score(ctx, "probe", []string{"alpha", "beta"})
	require.NoError(t, err, "reranker %q at %s did not answer — nothing is substituted for it",
		conf.label, conf.url)
	require.Len(t, probe, 2, "reranker %q at %s scored the wrong number of passages", conf.label, conf.url)
	t.Logf("backend answers: probe scores %v", probe)

	decoys := map[string]bool{}
	for _, p := range xrerankDecoys() {
		decoys[p] = true
	}
	t.Logf("decoys tracked (%d): %s", len(decoys), strings.Join(xrerankDecoys(), ", "))

	for _, rule := range xrerankSelectedRules() {
		t.Logf("\n############ window rule %q ############\n  %s", rule.name, rule.verdict)
		xrerankMeasure(ctx, t, corpus, conf, target, decoys, rule)
	}
}

// xrerankMeasure is one full pass of the 13 phrasings under one window rule. It is the
// body TestRerankerCompareDiag used to inline; extracting it is what lets the rejected
// window constructions run beside the shipped one instead of being described in a comment.
func xrerankMeasure(ctx context.Context, t *testing.T, corpus librarian.Corpus,
	conf xrerankConfig, target string, decoys map[string]bool, rule xrerankWindowRule) {
	t.Helper()
	var rows []xrerankRow
	var total time.Duration
	for _, q := range xrerankPhrasings {
		hits, herr := corpus.Search(ctx, q, xrerankCandidates)
		require.NoError(t, herr)

		row := xrerankRow{query: q, selectable: xrerankSelectable(q), before: -1, after: -1}
		for i, h := range hits {
			if h.Path == target {
				row.before = i + 1
			}
		}
		// ONE passage per candidate, built from the positions THIS rule names, sharing
		// the candidate's single budget — mirroring (*reranker).passage. A document
		// appears exactly once in the set the endpoint is asked to order.
		docs := make([]string, 0, len(hits))
		owner := make([]int, 0, len(hits))
		windowsBuilt := 0
		for i, h := range hits {
			at := append([]int{h.Offset}, rule.extra(h)...)
			at = xrerankDistinctSorted(at)
			per := xrerankPassageChars / len(at)
			parts := make([]string, 0, len(at))
			for _, off := range at {
				w := xrerankPassageAt(ctx, corpus, h, off, per)
				if w != "" && !xrerankHas(parts, w) {
					parts = append(parts, w)
				}
			}
			windowsBuilt += len(parts)
			docs = append(docs, strings.Join(parts, " … "))
			owner = append(owner, i)
		}
		windows := windowsBuilt
		scores, took, floored, serr := conf.score(ctx, xrerankQuestion, docs)
		require.NoError(t, serr, "reranker %q at %s failed on %q", conf.label, conf.url, q)
		row.took = took
		row.floored = floored
		row.windows = windows
		total += took

		order := xrerankOrder(xrerankBest(scores, owner, len(hits)))
		for pos, ci := range order {
			if hits[ci].Path == target {
				row.after = pos + 1
				break
			}
		}
		if row.after > 1 {
			n := row.after - 1
			if n > 3 {
				n = 3
			}
			for _, ci := range order[:n] {
				row.above = append(row.above, fmt.Sprintf("%s (%.2f)", hits[ci].Path, scores[ci]))
			}
		}
		row.decoyBest = -1
		for pos, ci := range order {
			if decoys[hits[ci].Path] {
				row.decoyBest, row.decoyPath = pos+1, hits[ci].Path
				break
			}
		}
		rows = append(rows, row)
		t.Logf("  %-82q candidates=%2d windows=%2d  fused=%3d -> reranked=%3d  best decoy=%3d  floored=%2d/%2d  %.1fs",
			q, len(hits), row.windows, row.before, row.after, row.decoyBest, floored, len(docs), took.Seconds())
	}

	t.Logf("\n=== target rank, %s ===", conf.label)
	t.Logf("  %-82s %8s %10s", "phrasing", "fused", "reranked")
	for _, r := range rows {
		mark := " "
		if r.selectable {
			mark = "S"
		}
		t.Logf("%s %-82q %8d %10d", mark, r.query, r.before, r.after)
	}

	var with, without []xrerankRow
	for _, r := range rows {
		if r.selectable {
			with = append(with, r)
		} else {
			without = append(without, r)
		}
	}
	t.Logf("\n=== aggregates, NEVER a single number over both groups ===")
	t.Logf("  ALL 13         fused    : %s", xrerankAgg(rows, func(r xrerankRow) int { return r.before }))
	t.Logf("  ALL 13         reranked : %s", xrerankAgg(rows, func(r xrerankRow) int { return r.after }))
	t.Logf("  WITHOUT selectable (%d) fused    : %s", len(without), xrerankAgg(without, func(r xrerankRow) int { return r.before }))
	t.Logf("  WITHOUT selectable (%d) reranked : %s", len(without), xrerankAgg(without, func(r xrerankRow) int { return r.after }))
	t.Logf("  WITH    selectable (%d) fused    : %s", len(with), xrerankAgg(with, func(r xrerankRow) int { return r.before }))
	t.Logf("  WITH    selectable (%d) reranked : %s", len(with), xrerankAgg(with, func(r xrerankRow) int { return r.after }))
	totalFloored, totalPairs := 0, 0
	for _, r := range rows {
		totalFloored += r.floored
		totalPairs += xrerankCandidates
	}
	totalWindows := 0
	for _, r := range rows {
		totalWindows += r.windows
	}
	t.Logf("  cost: %.2fs per search mean over %d searches (total %.1fs); "+
		"%d passages for %d candidates (one each), built from %d windows "+
		"(%.2f per candidate, sharing one budget)",
		total.Seconds()/float64(len(rows)), len(rows), total.Seconds(),
		len(rows)*xrerankCandidates, len(rows)*xrerankCandidates, totalWindows,
		float64(totalWindows)/float64(len(rows)*xrerankCandidates))
	t.Logf("  logprob floor used on %d of %d pairs (rerank style never needs it)", totalFloored, totalPairs)

	// The wall, stated directly: gpt-oss:20b answered "is the Handler selectable per
	// Order" with the Switch-Agent documents. Whether this reranker does the same is
	// the difference between crossing the barrier and getting lucky on the target.
	t.Logf("\n=== the decoys: does it hit the SAME wall? ===")
	beat := 0
	for _, r := range rows {
		if !r.selectable {
			continue
		}
		verdict := "target ABOVE every decoy"
		if r.decoyBest >= 0 && (r.after < 0 || r.decoyBest < r.after) {
			verdict = "decoy above the target"
		} else {
			beat++
		}
		t.Logf("  S %-82q target=%3d bestDecoy=%3d (%s) -> %s",
			r.query, r.after, r.decoyBest, r.decoyPath, verdict)
	}
	t.Logf("  target beats every decoy on %d of %d `selectable` phrasings", beat, len(with))

	t.Logf("\n=== what it put above the target, where it still fails rank<=3 ===")
	for _, r := range rows {
		if r.after >= 1 && r.after <= 3 {
			continue
		}
		t.Logf("  %q (rank %d):", r.query, r.after)
		for _, a := range r.above {
			t.Logf("      %s", a)
		}
	}
}

// TestRerankerChunkLevelDiag is §3.2: the candidate set above is DOCUMENTS. Whether a
// cross-encoder can surface the answering CHUNK — the passage carrying "--model haiku"
// — is a distinct question, and a cross-encoder makes it cheap to ask because it scores
// (query, passage) pairs and does not care what a passage is a passage OF.
func TestRerankerChunkLevelDiag(t *testing.T) {
	if os.Getenv("SHOKA_XRERANK") == "" {
		t.Skip("SHOKA_XRERANK unset — reranker measurement, not part of the gate")
	}
	conf := xrerankConf()
	target := slotEnv("SHOKA_XRERANK_TARGET", "reports/2026-07-17-initial-vertical-slice-complete.md")
	s, corpus, ns, proj := slotDiagCorpus(t)
	defer s.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Minute)
	defer cancel()

	for _, q := range xrerankPhrasings {
		res, err := s.VectorSearch(ctx, ns, proj, q, xrerankCandidates)
		require.NoError(t, err)
		if len(res) == 0 {
			t.Logf("  %-82q no chunk candidates", q)
			continue
		}
		docs := make([]string, 0, len(res))
		carries := -1
		for i, r := range res {
			lines := r.EndLine - r.StartLine + 1
			if lines < 1 {
				lines = xrerankPassageLines
			}
			text := ""
			if data, rerr := corpus.Read(ctx, r.Path, r.StartLine, lines); rerr == nil {
				text = string(data)
			}
			if carries < 0 && r.Path == target && strings.Contains(text, xrerankAnswerLiteral) {
				carries = i
			}
			text = strings.Join(strings.Fields(text), " ")
			if trimmed, dropped := librarian.TruncateToChars(text, xrerankPassageChars); dropped > 0 {
				text = trimmed + "…"
			}
			docs = append(docs, text)
		}
		scores, took, floored, serr := conf.score(ctx, xrerankQuestion, docs)
		require.NoError(t, serr, "reranker %q at %s failed on %q", conf.label, conf.url, q)
		order := xrerankOrder(scores)
		_ = floored

		answerRank, targetRank := -1, -1
		for pos, ci := range order {
			if ci == carries && answerRank < 0 {
				answerRank = pos + 1
			}
			if res[ci].Path == target && targetRank < 0 {
				targetRank = pos + 1
			}
		}
		inPool := "no"
		if carries >= 0 {
			inPool = fmt.Sprintf("yes (retrieval rank %d)", carries+1)
		}
		t.Logf("  %-82q chunks=%2d  answering chunk in pool: %-24s reranked: answering=%3d anyTargetChunk=%3d  %.1fs",
			q, len(res), inPool, answerRank, targetRank, took.Seconds())
	}
}

// --- wire capture, for locating a cross-process difference (2026-08-08) ----------------
//
// e714626 recorded the same window rule scoring 12/13 in one process and 11/13 in another
// on an unchanged tree, and filed it as a backend property without a mechanism. A hash
// cannot tell "Shoka sent different bytes" from "the server answered differently"; only the
// bodies can. Set SHOKA_XRERANK_CAPTURE to a directory and every rerank request and
// response is written there in call order, so two processes can be diffed byte for byte.
//
// INERT unless the variable is set. Headers are captured too: a claim that two requests are
// identical is a claim about the whole request.
var xrerankCaptureN int

func xrerankCapture(kind string, body []byte, hdr http.Header) {
	dir := os.Getenv("SHOKA_XRERANK_CAPTURE")
	if dir == "" {
		return
	}
	if kind == "req" {
		xrerankCaptureN++
	}
	_ = os.MkdirAll(dir, 0o755)
	base := filepath.Join(dir, fmt.Sprintf("%03d-%s", xrerankCaptureN, kind))
	_ = os.WriteFile(base+".json", body, 0o644)
	keys := make([]string, 0, len(hdr))
	for k := range hdr {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		vs := append([]string(nil), hdr[k]...)
		sort.Strings(vs)
		fmt.Fprintf(&b, "%s: %s\n", k, strings.Join(vs, ", "))
	}
	_ = os.WriteFile(base+".headers", []byte(b.String()), 0o644)
}
