package librarian

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// A cross-encoder is a THIRD API shape, and that is the whole reason this file exists.
//
// It is neither chat nor embeddings: it takes a query and a list of passages and returns
// a relevance score per passage from a single model that reads both together. The
// measurements are unambiguous that this is a different kind of judge and not merely a
// smaller one — over the recorded 13 phrasings, `bge-reranker-v2-m3` put the answering
// document in the three auto-read slots on 11, against 6 for gpt-oss:20b asked to pick
// from a batch, 0 for Qwen3-Reranker-4B asked for a yes/no judgement, and 2 for the fused
// ranking alone. It is also the only judge measured that crosses the "selectable" barrier
// (4 of 5 phrasings, against 0 of 5 for every other method).
//
// None of that makes it reachable through the client the librarian already has. Shoka's
// configured LLM style cannot address a rerank endpoint, so this is its own client with
// its own configuration, and it is ABSENT by default: with nothing configured, the
// librarian behaves exactly as it did before this file existed.

// CrossEncoder scores passages against a query. Implementations return one score per
// passage, in the order the passages were given, where a higher score is more relevant.
//
// It is an interface rather than a struct so a caller can supply its own transport — and
// so the absence of one is expressible as a nil, which is the default.
type CrossEncoder interface {
	Rerank(ctx context.Context, query string, passages []string) ([]float64, error)
}

// ErrNoCrossEncoder is returned by a client constructed without an address. It exists so
// "not configured" is a value the caller can branch on rather than a nil-pointer panic.
var ErrNoCrossEncoder = errors.New("librarian: no cross-encoder endpoint configured")

const (
	// crossEncoderTimeout bounds one rerank call. A cross-encoder scores a 30-passage
	// batch in about 5s on a GPU and about 32s on a CPU (measured), so this is generous
	// by design: the failure it guards against is a hung endpoint, not a slow one, and
	// timing out a working reranker would degrade a query for no reason.
	crossEncoderTimeout = 5 * time.Minute
)

// HTTPCrossEncoder speaks the /v1/rerank request shape that llama.cpp, TEI and the
// hosted rerank APIs share: {query, documents, top_n} in, {results:[{index, relevance_score}]}
// out. The model field is sent only when configured, because a single-model server
// rejects or ignores it.
type HTTPCrossEncoder struct {
	url    string
	model  string
	client *http.Client
}

// NewHTTPCrossEncoder returns a client for url, or nil when url is empty.
//
// Returning a NIL INTERFACE for an empty address is deliberate: "absent" must be
// representable, and the caller's check is then `if ce != nil`, with no second flag to
// keep in sync with the first. A constructor that returned a non-nil client which always
// errored would turn a missing configuration into a degraded query.
func NewHTTPCrossEncoder(url, model string) CrossEncoder {
	if strings.TrimSpace(url) == "" {
		return nil
	}
	return &HTTPCrossEncoder{
		url:    strings.TrimSpace(url),
		model:  strings.TrimSpace(model),
		client: &http.Client{Timeout: crossEncoderTimeout},
	}
}

// Endpoint reports the configured address, for logs and traces. It never returns a
// credential because none is carried: a rerank endpoint is addressed by URL alone.
func (c *HTTPCrossEncoder) Endpoint() string {
	if c == nil {
		return ""
	}
	return c.url
}

type crossEncoderResult struct {
	Index int     `json:"index"`
	Score float64 `json:"relevance_score"`
}

type crossEncoderReply struct {
	Results []crossEncoderResult `json:"results"`
	Error   json.RawMessage      `json:"error"`
}

// Rerank scores every passage and returns the scores in passage order.
//
// It returns an error rather than a partial or invented result on every unhappy path —
// unreachable endpoint, non-200, unparseable body, wrong number of results, an index out
// of range. The caller's contract is that an error means "keep the ranking you had", so a
// half-answer must never reach it: a ranking assembled from some real scores and some
// zeros looks measured and is not.
func (c *HTTPCrossEncoder) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	if c == nil {
		return nil, ErrNoCrossEncoder
	}
	if len(passages) == 0 {
		return nil, nil
	}
	body := map[string]any{"query": query, "documents": passages, "top_n": len(passages)}
	if c.model != "" {
		body["model"] = c.model
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(buf))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rerank %s: %w", c.url, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rerank %s: status %d: %s", c.url, resp.StatusCode, snippet(raw))
	}
	var reply crossEncoderReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, fmt.Errorf("rerank %s: unparseable reply: %v: %s", c.url, err, snippet(raw))
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return nil, fmt.Errorf("rerank %s: backend error: %s", c.url, snippet(reply.Error))
	}
	if len(reply.Results) != len(passages) {
		return nil, fmt.Errorf("rerank %s: scored %d of %d passages", c.url, len(reply.Results), len(passages))
	}
	out := make([]float64, len(passages))
	seen := make([]bool, len(passages))
	for _, r := range reply.Results {
		if r.Index < 0 || r.Index >= len(passages) {
			return nil, fmt.Errorf("rerank %s: index %d out of range for %d passages", c.url, r.Index, len(passages))
		}
		if seen[r.Index] {
			return nil, fmt.Errorf("rerank %s: index %d scored twice", c.url, r.Index)
		}
		seen[r.Index] = true
		out[r.Index] = r.Score
	}
	return out, nil
}

// snippet bounds an error message so a backend that returns a page of HTML cannot fill
// the log with it.
func snippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	if len(s) > 200 {
		return s[:200] + "…"
	}
	return s
}
