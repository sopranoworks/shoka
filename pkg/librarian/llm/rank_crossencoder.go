package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

// The cross-encoder provider: a self-hosted server speaking the `/v1/rerank` shape that
// llama.cpp (`--reranking`), text-embeddings-inference and vLLM serve — `{query,
// documents, top_n, model?}` in, `{results:[{index, relevance_score}]}` out — addressed
// by `rerank_url`. Until 2026-09-07 this was the whole of the ranking role
// (pkg/librarian/crossencoder.go); it is one provider now, and everything in this file is
// what is THIS SERVER FAMILY's and not the role's:
//
//   - the wire above;
//   - the ONE-PAIR-PER-REQUEST form and the VERIFICATION RE-READ (rank, verify), both
//     measured on llama-server and argued from its source, and neither carried to a
//     service that scores a list in one call;
//   - the pool default of ONE (DefaultRankInFlight), argued from the same family's decode.
//
// Its CREDENTIAL used to be here too — optional, because most such servers run without
// one — and since 2026-09-08 that is the ROLE's rule for every provider at an address the
// operator gave (rank_credential.go, RerankKeyEnv): the Authorization header is sent when
// the key is set (llama.cpp's `--api-key`, vLLM's `--api-key`) and omitted when it is not,
// which is what every deployment that has set `rerank_url` since 2026-08-07 does. This
// provider is simply always on that arm, because it has no other endpoint to be at.
//
// # What the measurements established, and what they did not
//
// The one-pair form: two byte-identical pairs in one request score differently by
// position — sixty copies of one passage alternate between two values (d09e40b) — so an
// ordering built over a shared batch compares numbers that are functions of WHERE a
// passage sat. Sending each pair alone removes the position for the artefact to depend
// on: there is no index but 0, and the request bytes for a passage are identical whatever
// else is being scored (progress/2026-09-07-rerank-is-one-request.md §2.2, twice and in
// ten fresh processes).
//
// The re-read: the score is a function of the UBATCH the pair was evaluated in, not of
// the request it arrived in — llama-server fills one batch from every slot that is
// processing, so a SECOND CALLER's pair shares the decode exactly as a second document of
// one request would. Measured (2026-08-11): with one slot a pair scores identically
// however many documents a request carries and whoever else is calling; with four or
// sixteen slots the same pair, sent alone, still scores identically while this process is
// the only caller — and moves once another client is issuing requests to the same server
// (up to 0.08 in logit space). No request-level parameter closes that gap, so this
// provider verifies rather than assumes: after scoring, it re-reads ONE pair and reports
// ErrJudgeNotReproducible if the server does not reproduce its own reading. The check is
// a detector and not a guarantee: sustained co-tenancy is what it sees, and a burst that
// touches one other pair can pass under it.
//
// Whether TEI or vLLM score a batch position-free is NOT established — the instrument
// exists (internal/librariansrc, TestCrossEncoderIndependence) and has not been run against
// either — so the one-pair form is this provider's for every server it addresses, and it
// is not claimed for cross-encoders in general.
//
// The requests are issued sequentially by one pool worker. The measured backend
// serialises scoring regardless of request shape (54e79061: two concurrent single-pair
// requests take the same wall as two sequential), so concurrent requests would buy
// queueing rather than speed; and the pool is what keeps two of this process's rankings
// from occupying two slots at once (DefaultRankInFlight).

type crossEncoderRanker struct {
	url   string
	model string
	cred  credential
	t     *rankTransport
}

// newCrossEncoderRanker builds the provider for `rerank_url`, which is required: this
// provider has no documented endpoint of its own to default to.
func newCrossEncoderRanker(cfg LLMConfig) (*crossEncoderRanker, error) {
	u := strings.TrimSpace(cfg.BaseURL)
	if u == "" {
		return nil, fmt.Errorf("ranking provider %q needs rerank_url: the address of the /v1/rerank server", RankProviderCrossEncoder)
	}
	return &crossEncoderRanker{
		url:   u,
		model: strings.TrimSpace(cfg.Model),
		// This provider has no documented endpoint, so `rerank_url` is required and
		// the operator's arm of the credential rule is the only one it can be on:
		// RerankKeyEnv when set, no Authorization header when not. That was this
		// provider's peculiarity until 2026-09-08 and is now the role's rule
		// (rank_credential.go) — the same one voyage, cohere and google meet at an
		// address the operator gave.
		cred: credentialFor(cfg, nil),
		t:    newRankTransport(RankProviderCrossEncoder),
	}, nil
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
// Only this provider has one. A ranking that is ONE request (the hosted list services and
// the systemone provider, rank_systemone.go) answers every candidate together, so there is
// no second reading of the same thing in the same call to compare, and none is made.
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
	h, err := c.cred.headers(ctx)
	if err != nil {
		return 0, err
	}
	var reply crossEncoderReply
	if err := c.t.post(ctx, c.url, h, body, &reply); err != nil {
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
