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
	"unicode/utf8"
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
// its own configuration, and it is ABSENT by default: with nothing configured, no judge is
// installed and the ranking is its fusion's own order.
//
// # Who calls it, and where the ordering happens
//
// Not this package. A CrossEncoder is a judge, and re-ranking is a stage of the SEARCH
// derivation (internal/storage/search.C.rerank), so the ordering happens there, over the
// candidates the fusion produced. This type satisfies search.Judge — same shape,
// deliberately, because internal/storage cannot import this module and must not — and
// cmd/shoka installs one on the store at startup. The librarian used to run a reranker of
// its own over results it had already received; it does not, and the whole of what is left
// here is the client.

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

// rerankGate admits ONE ranking at a time, PROCESS-WIDE.
//
// It is a package-level value and not a field, because the thing being serialised is not
// this client's use of a connection: it is the arrival of pairs at a judge that scores
// whatever it finds in one decode. A per-instance guard would be no guard at all here —
// more than one HTTPCrossEncoder demonstrably exists in a single process (the benchmark
// runner builds one to canonicalise the judge and another for the librarian; the server
// builds one per configured librarian), and two instances pointed at one endpoint are the
// exact case that must not overlap. The guard is unconditional rather than keyed by URL
// for the same reason the client does not read /props: two addresses may be one server,
// and the client is not entitled to assume otherwise.
//
// A one-place channel rather than a sync.Mutex, so a caller whose context is cancelled
// while it waits leaves rather than blocking to the end of somebody else's ranking. The
// cost of the gate is queueing, never a lost request: rerank work was already serial at
// the backend (9194dd1), so what waits here would have waited there.
var rerankGate = make(chan struct{}, 1)

// acquireRerankGate blocks until this process may issue rerank requests, or until ctx
// ends. It returns ctx.Err() in the latter case and the gate is NOT held.
func acquireRerankGate(ctx context.Context) error {
	select {
	case rerankGate <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// releaseRerankGate hands the gate to the next waiter. Every acquire must be paired with
// exactly one release on every path, including the error paths — a leaked gate does not
// degrade this process, it stops every later ranking in it.
func releaseRerankGate() { <-rerankGate }

// HTTPCrossEncoder speaks the /v1/rerank request shape that llama.cpp, TEI and the
// hosted rerank APIs share: {query, documents, top_n} in, {results:[{index, relevance_score}]}
// out — with a ONE-ELEMENT document list per request; see Rerank for why the batch
// dimension is deliberately unused. The model field is sent only when configured,
// because a single-model server rejects or ignores it.
type HTTPCrossEncoder struct {
	url       string
	model     string
	maxTokens int
	client    *http.Client
}

// NewHTTPCrossEncoder returns a client for url, or nil when url is empty.
//
// Returning a NIL INTERFACE for an empty address is deliberate: "absent" must be
// representable, and the caller's check is then `if ce != nil`, with no second flag to
// keep in sync with the first. A constructor that returned a non-nil client which always
// errored would turn a missing configuration into a degraded query.
//
// # maxPassageTokens, and why it is optional here
//
// It is librarian.rerank_input_tokens: the largest passage this endpoint is sent in one
// request, in TOKENS, or absent. Absent is what every caller but the configuration owner
// means, and absent means absent — the passage goes whole, which is what this client has
// always done.
//
// The bound is stated in tokens and reached by the CEILING: a token spans at least one
// byte, so a passage cut to N bytes is at most N tokens. See `bound`.
//
// It is variadic rather than a third parameter, and that is a trade rather than a
// convenience. A required parameter is the shape a compiler enforces, and it would put
// forty-two test call sites and four production ones in the commit that adds one
// configuration key. What bounds the cost of the softer shape is that this constructor
// is already held to ONE production caller outside libbench
// (internal/archlint/one_owner_test.go, TestTheRankingJudgeIsInstalledByItsOwnerOnly),
// so there is exactly one place a bound could be forgotten and a standing check names it.
// Only the first value is read; more than one is a caller error and the rest are ignored.
func NewHTTPCrossEncoder(url, model string, maxPassageTokens ...int) CrossEncoder {
	if strings.TrimSpace(url) == "" {
		return nil
	}
	limit := 0
	if len(maxPassageTokens) > 0 && maxPassageTokens[0] > 0 {
		limit = maxPassageTokens[0]
	}
	return &HTTPCrossEncoder{
		url:       strings.TrimSpace(url),
		model:     strings.TrimSpace(model),
		maxTokens: limit,
		client:    &http.Client{Timeout: crossEncoderTimeout},
	}
}

// bound cuts a passage to the configured limit at a RUNE boundary, or returns it unchanged
// when there is no limit or it already fits.
//
// The limit is in TOKENS and the cut is in BYTES, and one number serves both because a
// token spans at least one byte: a passage of at most N bytes is at most N tokens. That is
// the CEILING the embedder's bound uses too (internal/storage/vectorbuild.go), so an
// operator states one kind of number for every role and nothing here multiplies it by a
// bytes-per-token guess. The cut therefore errs SMALL — it sends no more than asked, and
// possibly less — which is the safe direction for a bound whose purpose is to avoid a
// refusal.
//
// A rune boundary for the reason the splitter has one (internal/chunking, linesplit.go,
// TestAnIndivisibleRuneIsNeverCut): half a rune is not text, and an endpoint tokenises
// bytes. Cutting from the HEAD keeps the beginning of the passage, which is where a
// chunk's heading and its topical anchor are.
//
// What it costs when it fires is stated rather than hidden: the judge scores a prefix and
// the tail is not read. That is a worse score than the whole passage would have got, and
// it is better than the alternative — a refusal fails the WHOLE ranking, since the
// judge's contract is that any error means "keep the order you had" (see Rerank).
func (c *HTTPCrossEncoder) bound(p string) string {
	if c.maxTokens <= 0 || len(p) <= c.maxTokens {
		return p
	}
	end := c.maxTokens
	for end > 0 && !utf8.RuneStart(p[end]) {
		end--
	}
	return p[:end]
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
// # What one pair per request does NOT buy, and why this call verifies itself
//
// The score is a function of the UBATCH the pair was evaluated in, not of the request it
// arrived in. llama-server fills one batch from every slot that is processing, so a
// SECOND CALLER's pair shares the decode exactly as a second document of this client's
// own request would. Measured on a server started for the measurement: with one slot the
// same pair scores identically however many documents a request carries and whoever else
// is calling; with four or sixteen slots the same pair, sent alone, still scores
// identically while this client is the only caller — and moves once another client is
// issuing requests to the same server (2026-08-11, up to 0.08 in logit space).
//
// No request-level parameter closes that gap. The endpoint's documented options are
// `query` and `documents` (llama.cpp tools/server/README.md, POST /reranking); the
// handler reads nothing else that affects scheduling; slot assignment and batch filling
// are server-internal; and a pair padded to fill the batch is rejected outright once it
// exceeds the physical batch size. The batching a score depends on is therefore the
// operator's to configure and no client's to control, which is why this method verifies
// rather than assumes: after scoring, it re-reads ONE pair and reports an error if the
// judge does not reproduce its own reading. The caller's contract for an error is "keep
// the ranking you had", so a reading taken while the judge was packing candidates with
// someone else's traffic is not silently turned into an ordering. The check is a detector
// and not a guarantee: sustained co-tenancy is what it sees, and a burst that touches one
// other pair can pass under it.
//
// The requests are issued SEQUENTIALLY, which is a decision rather than an accident: the
// measured backend serialises scoring regardless of request shape (9194dd1), so
// concurrent requests would buy queueing rather than speed, and a burst of parallel
// calls is the one client behaviour that could pressure a single-model server into
// evicting what it has resident. Sequential requests cost the same total compute and
// keep the client incapable of that.
//
// Sequential WITHIN a ranking is not enough, and that is what rerankGate adds: two
// concurrent rankings in this process would occupy two slots and share a decode exactly
// as two documents of one request did. The gate is held for the whole ranking — every
// pair and the verification re-read — because a re-read that races the next ranking's
// first pair is measuring the condition it exists to detect. What it cannot close is a
// SECOND PROCESS or an external client on the same endpoint; that exposure is real, it is
// what the verification re-read is for, and it is not a client's to remove.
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
	if err := acquireRerankGate(ctx); err != nil {
		return nil, fmt.Errorf("rerank %s: waiting to issue: %w", c.url, err)
	}
	defer releaseRerankGate()
	out := make([]float64, len(passages))
	for i, p := range passages {
		score, err := c.scorePair(ctx, query, c.bound(p))
		if err != nil {
			return nil, fmt.Errorf("rerank %s: passage %d of %d: %w", c.url, i+1, len(passages), err)
		}
		out[i] = score
	}
	// The verification re-reads the pair that was SENT, not the one that was given: a
	// bounded passage and its whole form are different pairs, and comparing scores of
	// two different pairs would report company that never happened.
	if err := c.verify(ctx, query, c.bound(passages[0]), out[0]); err != nil {
		return nil, err
	}
	return out, nil
}

// ErrJudgeNotReproducible reports that the endpoint gave two different scores for one
// byte-identical pair within a single ranking. It is a distinct error rather than a
// generic failure because it means something specific: the judge is evaluating pairs in
// company — with another caller's requests, since this client sends one pair at a time —
// and the scores of this ranking were therefore not all measured under the same
// conditions. The remedy is not this client's: it is the server's slot configuration.
var ErrJudgeNotReproducible = errors.New("librarian: cross-encoder did not reproduce its own score")

// verify re-scores one pair and compares it with the reading taken a moment ago.
//
// ONE extra request per ranking, not one per pair: the condition being detected is a
// property of the server's traffic during the call, not of a particular passage, so a
// second reading of any pair samples it. Thirty pairs plus one check is a 3% cost for a
// ranking that can otherwise be reordered by whoever else is using the judge, with no
// trace that anything happened. A comparison on exact bits is the right test — the same
// pair evaluated alone is bit-stable on every backend measured, so any difference at all
// is company, not noise.
func (c *HTTPCrossEncoder) verify(ctx context.Context, query, passage string, first float64) error {
	again, err := c.scorePair(ctx, query, passage)
	if err != nil {
		return fmt.Errorf("rerank %s: verifying passage 1: %w", c.url, err)
	}
	if again != first {
		return fmt.Errorf("%w: pair 1 scored %v then %v (%s)", ErrJudgeNotReproducible, first, again, c.url)
	}
	return nil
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
