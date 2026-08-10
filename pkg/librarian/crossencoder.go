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
	// crossEncoderTimeout bounds one HTTP request, which since 2026-08-10 carries ONE
	// (query, passage) pair. A pair scores in well under a second on a GPU and a few
	// seconds on a CPU, so this is generous by design: the failure it guards against is
	// a hung endpoint, not a slow one, and timing out a working reranker would degrade
	// a query for no reason. The whole scoring loop is additionally bounded by the
	// caller's context.
	crossEncoderTimeout = 5 * time.Minute
)

// HTTPCrossEncoder speaks the /v1/rerank request shape that llama.cpp, TEI and the
// hosted rerank APIs share: {query, documents, top_n} in, {results:[{index, relevance_score}]}
// out — with a ONE-ELEMENT document list per request; see Rerank for why the batch
// dimension is deliberately unused. The model field is sent only when configured,
// because a single-model server rejects or ignores it.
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
// ONE (query, passage) PAIR PER REQUEST. A cross-encoder is a function of one pair; the
// batch dimension exists to amortise a forward pass, and the endpoint this client serves
// was measured breaking exactly there (d09e40b): two byte-identical pairs in one request
// score differently by position — sixty copies of one passage alternate between two
// values — so an ordering built over a shared batch compares numbers that are functions
// of WHERE a passage sat, not only of what it says. Sending each pair alone removes the
// position for the artefact to depend on: there is no index but 0, and the request bytes
// for a passage are identical whatever else is being scored.
//
// The requests are issued SEQUENTIALLY, which is a decision rather than an accident: the
// measured backend serialises scoring regardless of request shape (9194dd1), so
// concurrent requests would buy queueing rather than speed, and a burst of parallel
// calls is the one client behaviour that could pressure a single-model server into
// evicting what it has resident. Sequential requests cost the same total compute and
// keep the client incapable of that.
//
// It returns an error rather than a partial or invented result on every unhappy path —
// unreachable endpoint, non-200, unparseable body, no score, more than one score, an
// index other than 0, a failure on any pair mid-loop. The caller's contract is that an
// error means "keep the ranking you had", so a half-answer must never reach it: a
// ranking assembled from some real scores and some zeros looks measured and is not.
func (c *HTTPCrossEncoder) Rerank(ctx context.Context, query string, passages []string) ([]float64, error) {
	if c == nil {
		return nil, ErrNoCrossEncoder
	}
	if len(passages) == 0 {
		return nil, nil
	}
	out := make([]float64, len(passages))
	for i, p := range passages {
		score, err := c.scorePair(ctx, query, p)
		if err != nil {
			return nil, fmt.Errorf("rerank %s: passage %d of %d: %w", c.url, i+1, len(passages), err)
		}
		out[i] = score
	}
	return out, nil
}

// scorePair scores one (query, passage) pair in its own request. The payload is the same
// /v1/rerank shape as before with a one-element document list, so the endpoint contract
// is unchanged — only the batching is gone.
func (c *HTTPCrossEncoder) scorePair(ctx context.Context, query, passage string) (float64, error) {
	body := map[string]any{"query": query, "documents": []string{passage}, "top_n": 1}
	if c.model != "" {
		body["model"] = c.model
	}
	buf, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url, bytes.NewReader(buf))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("status %d: %s", resp.StatusCode, snippet(raw))
	}
	var reply crossEncoderReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return 0, fmt.Errorf("unparseable reply: %v: %s", err, snippet(raw))
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return 0, fmt.Errorf("backend error: %s", snippet(reply.Error))
	}
	if len(reply.Results) != 1 {
		return 0, fmt.Errorf("scored %d results for 1 passage", len(reply.Results))
	}
	if reply.Results[0].Index != 0 {
		return 0, fmt.Errorf("index %d out of range for 1 passage", reply.Results[0].Index)
	}
	return reply.Results[0].Score, nil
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
