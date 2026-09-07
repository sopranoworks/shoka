package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// The cross-encoder provider: a self-hosted server speaking the `/v1/rerank` shape that
// llama.cpp (`--reranking`), text-embeddings-inference and vLLM serve — `{query,
// documents, top_n, model?}` in, `{results:[{index, relevance_score}]}` out — addressed
// by `rerank_url`. It is one provider of the ranking role, and everything in this file is
// what is THIS SERVER FAMILY's and not the role's:
//
//   - the wire above;
//   - the ONE-PAIR-PER-REQUEST form and the VERIFICATION RE-READ (rank, verify), both
//     measured on a common self-hosted ranking server and argued from its source, and
//     neither carried to a service that scores a list in one call;
//   - the pool default of ONE (DefaultRankInFlight), argued from the same family's decode;
//   - a credential that is OPTIONAL, because most such servers run without one: the
//     Authorization header is sent when CrossEncoderKeyEnv is set (such servers' own
//     `--api-key` option) and omitted when it is not, which suits a deployment that sets
//     only `rerank_url`.
//
// # What the measurements established, and what they did not
//
// The re-read: the score is a function of the UBATCH the pair was evaluated in, not of
// the request it arrived in — the model server fills one batch from every slot that is
// processing, so a SECOND CALLER's pair shares the decode exactly as a second document of
// one request would. Measured: with one slot a pair scores identically
// however many documents a request carries and whoever else is calling; with four or
// sixteen slots the same pair, sent alone, still scores identically while this process is
// the only caller — and moves once another client is issuing requests to the same server
// (up to 0.08 in logit space). No request-level parameter closes that gap, so this
// provider verifies rather than assumes: after scoring, it re-reads ONE pair and reports
// ErrJudgeNotReproducible if the server does not reproduce its own reading. The check is
// a detector and not a guarantee: sustained co-tenancy is what it sees, and a burst that
// touches one other pair can pass under it.
//
// Whether TEI or vLLM score a batch position-free is NOT established: neither has been
// measured — so the one-pair form is this provider's for every server it addresses, and it
// is not claimed for cross-encoders in general.
//
// The requests are issued sequentially by one pool worker.

// CrossEncoderKeyEnv is the environment variable the cross-encoder provider reads its
// bearer key from. Optional: absent, no Authorization header is sent. It is Shoka's name
// rather than a server's because the family has no common one (llama.cpp reads
// LLAMA_API_KEY for its OWN flag; vLLM has VLLM_API_KEY; TEI has none), and what it
// authenticates is Shoka's request to whichever of them is configured.
const CrossEncoderKeyEnv = "SHOKA_RERANK_API_KEY"

type crossEncoderRanker struct {
	url   string
	model string
	key   string
	t     *rankTransport
}

// newCrossEncoderRanker builds the provider for `rerank_url`, which is required: this
// provider has no documented endpoint of its own to default to.
func newCrossEncoderRanker(cfg LLMConfig) (*crossEncoderRanker, error) {
	u := strings.TrimSpace(cfg.BaseURL)
	if u == "" {
		return nil, errors.New("ranking provider crossencoder needs rerank_url: the address of the /v1/rerank server")
	}
	return &crossEncoderRanker{
		url:   u,
		model: strings.TrimSpace(cfg.Model),
		key:   os.Getenv(CrossEncoderKeyEnv),
		t:     newRankTransport(RankProviderCrossEncoder, cfg.RequestTimeout),
	}, nil
}

func (c *crossEncoderRanker) headers() http.Header {
	if c.key == "" {
		return nil
	}
	return bearer(c.key)
}

type crossEncoderResult struct {
	Index int     `json:"index"`
	Score float64 `json:"relevance_score"`
}

type crossEncoderReply struct {
	Results []crossEncoderResult `json:"results"`
	Error   json.RawMessage      `json:"error"`
}

// rank scores every passage, one pair per request, then verifies the first reading.
func (c *crossEncoderRanker) rank(ctx context.Context, query string, passages []string) ([]float64, error) {
	out := make([]float64, len(passages))
	for i, p := range passages {
		score, err := c.scorePair(ctx, query, p)
		if err != nil {
			return nil, fmt.Errorf("passage %d of %d: %w", i+1, len(passages), err)
		}
		out[i] = score
	}
	// The verification re-reads the pair that was SENT, not the one that was given: the
	// role bounded the passages before they reached this provider, so passages[0] is the
	// bounded form, and comparing scores of two different pairs would report company that
	// never happened.
	if err := c.verify(ctx, query, passages[0], out[0]); err != nil {
		return nil, err
	}
	return out, nil
}

// verify re-scores one pair and compares it with the reading taken a moment ago.
//
// ONE extra request per ranking, not one per pair: the condition being detected is a
// property of the server's traffic during the call, not of a particular passage, so a
// second reading of any pair samples it. A comparison on exact bits is the right test —
// the same pair evaluated alone is bit-stable on every backend measured, so any difference
// at all is company, not noise.
func (c *crossEncoderRanker) verify(ctx context.Context, query, passage string, first float64) error {
	again, err := c.scorePair(ctx, query, passage)
	if err != nil {
		return fmt.Errorf("verifying passage 1: %w", err)
	}
	if again != first {
		return fmt.Errorf("%w: pair 1 scored %v then %v", ErrJudgeNotReproducible, first, again)
	}
	return nil
}

// scorePair scores one (query, passage) pair in its own request: a one-element document
// list, `top_n` of one, and the model only when configured, because a single-model server
// rejects or ignores it.
func (c *crossEncoderRanker) scorePair(ctx context.Context, query, passage string) (float64, error) {
	body := map[string]any{"query": query, "documents": []string{passage}, "top_n": 1}
	if c.model != "" {
		body["model"] = c.model
	}
	var reply crossEncoderReply
	if err := c.t.post(ctx, c.url, c.headers(), body, &reply); err != nil {
		return 0, err
	}
	if len(reply.Error) > 0 && string(reply.Error) != "null" {
		return 0, &RankError{Provider: RankProviderCrossEncoder, StatusCode: http.StatusOK, Problem: "backend error", Body: snippet(reply.Error)}
	}
	if len(reply.Results) != 1 {
		return 0, &RankError{Provider: RankProviderCrossEncoder, StatusCode: http.StatusOK, Problem: fmt.Sprintf("scored %d results for 1 passage", len(reply.Results))}
	}
	if reply.Results[0].Index != 0 {
		return 0, &RankError{Provider: RankProviderCrossEncoder, StatusCode: http.StatusOK, Problem: fmt.Sprintf("index %d out of range for 1 passage", reply.Results[0].Index)}
	}
	return reply.Results[0].Score, nil
}
