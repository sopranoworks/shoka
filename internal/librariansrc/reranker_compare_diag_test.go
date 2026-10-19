package librariansrc_test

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
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

const (
	// These mirror pkg/librarian/rerank.go's rerankCandidates / rerankPassageLines /
	// rerankPassageChars. They are repeated rather than exported because this measures
	// the shipped shape; it must not change it.
	xrerankCandidates   = 30
	xrerankPassageLines = 30
	xrerankPassageChars = 700
)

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
	style string // "rerank" (a /v1/rerank cross-encoder) or "logprob3" (yes/no logprobs)
}

// xrerankStyleLogprob3 drives a reranker that answers yes or no and is scored by the
// log-probabilities of the two, with the prompt its model card publishes: the pair is put
// in that fixed prompt, ONE token is generated, and the judgement is read from the
// logprobs of "yes" against "no". It needs no rerank endpoint — only an ordinary
// completion call that returns logprobs and does not impose a chat template.
const xrerankStyleLogprob3 = "logprob3"

// The prompt is the one that model card publishes, verbatim, including the pre-closed
// thinking block that puts the judgement at the very first generated token.
const (
	xlogprobPrefix = "<|im_start|>system\nJudge whether the Document meets the requirements based " +
		"on the Query and the Instruct provided. Note that the answer can only be \"yes\" or " +
		"\"no\".<|im_end|>\n<|im_start|>user\n"
	xlogprobSuffix   = "<|im_end|>\n<|im_start|>assistant\n<think>\n\n</think>\n\n"
	xlogprobInstruct = "Given a web search query, retrieve relevant passages that answer the query"
	// xlogprobTopLogprobs is ollama's documented maximum; asking for more is a 400.
	xlogprobTopLogprobs = 20
)

type xlogprobToken struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
}

type xlogprobReply struct {
	Response string `json:"response"`
	Error    string `json:"error"`
	Logprobs []struct {
		xlogprobToken
		Top []xlogprobToken `json:"top_logprobs"`
	} `json:"logprobs"`
}

// scoreLogprob3One returns logprob(yes) - logprob(no) for one pair, and whether a floor had
// to stand in for a token the top-20 did not contain.
//
// ollama caps top_logprobs at 20, so a clearly irrelevant passage returns no case-variant
// of "yes" at all. Treating that as probability zero would tie every such passage at
// exactly the same score and destroy the ordering this exists to produce; the smallest
// logprob actually returned is a true upper bound on the missing one and is used instead.
// How often that happens is counted and reported — an approximation nobody counts is an
// assumption.
func (c xrerankConfig) scoreLogprob3One(ctx context.Context, query, doc string) (float64, bool, error) {
	body := map[string]any{
		"model":  c.model,
		"prompt": xlogprobPrefix + "<Instruct>: " + xlogprobInstruct + "\n<Query>: " + query + "\n<Document>: " + doc + xlogprobSuffix,
		"raw":    true, "stream": false,
		"options":      map[string]any{"temperature": 0, "num_predict": 1},
		"logprobs":     true,
		"top_logprobs": xlogprobTopLogprobs,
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
	var reply xlogprobReply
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
		// was asked. Refusing here is what stops a uniform-noise model (a broken GGUF
		// conversion, say) from producing a plausible-looking ranking table.
		return 0, false, fmt.Errorf("neither \"yes\" nor \"no\" in the top %d tokens (first token %q)",
			xlogprobTopLogprobs, reply.Logprobs[0].Token)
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
	if c.style == xrerankStyleLogprob3 {
		start := time.Now()
		out := make([]float64, len(docs))
		floored := 0
		for i, d := range docs {
			v, fl, err := c.scoreLogprob3One(ctx, query, d)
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

// scoreRerank mirrors the SHIPPED provider's shape (pkg/librarian/llm/rank_crossencoder.go): one
// (query, passage) pair per request, sequentially, because
// this harness measures the shipped shape and a harness
// that batched would measure a position artefact.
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
	// before a ranking is used. Mirrored here for the same reason the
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

// --- wire capture, for locating a cross-process difference ----------------
//
// A hash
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
