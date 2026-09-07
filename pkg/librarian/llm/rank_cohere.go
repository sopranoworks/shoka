package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
)

// The Cohere provider: Cohere's hosted reranker, a service with no host of the operator's
// and the origin of the `/v1/rerank` wire the self-hosted family copied.
//
// From https://docs.cohere.com/reference/rerank: `POST https://api.cohere.com/v2/rerank`,
// `Authorization: Bearer <key>`; body `model` (required — rerank-v3.5, rerank-v4.0-pro),
// `query` (required), `documents` (required, at most 1000), `top_n` (default all),
// `max_tokens_per_doc` (default 4096, a longer document is truncated by the service);
// reply `results:[{index, relevance_score}]` ordered by relevance, `relevance_score` in
// [0, 1], `index` the position in the input list. The request sent is the three required
// fields. The key's variable is the one Cohere's own SDKs read, CO_API_KEY
// (https://github.com/cohere-ai/cohere-python).
//
// One request carries the whole list; the cross-encoder provider's one-pair form and
// re-read are not inherited.

const (
	cohereRerankURL = "https://api.cohere.com/v2/rerank"
	// CohereKeyEnv is the environment variable the Cohere provider reads its key from —
	// the name Cohere's SDKs read.
	CohereKeyEnv = "CO_API_KEY"
)

type cohereRanker struct {
	url   string
	model string
	key   string
	t     *rankTransport
}

// newCohereRanker builds the provider. `rerank_model` is required (the service requires
// it); `rerank_url` overrides the documented endpoint and is otherwise unset.
func newCohereRanker(cfg LLMConfig) (*cohereRanker, error) {
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, errors.New("ranking provider cohere needs rerank_model: the service requires one (rerank-v3.5, rerank-v4.0-pro, …)")
	}
	u := strings.TrimSpace(cfg.BaseURL)
	if u == "" {
		u = cohereRerankURL
	}
	return &cohereRanker{
		url:   u,
		model: model,
		key:   os.Getenv(CohereKeyEnv),
		t:     newRankTransport(RankProviderCohere, cfg.RequestTimeout),
	}, nil
}

type cohereReply struct {
	Results []struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	} `json:"results"`
}

func (c *cohereRanker) rank(ctx context.Context, query string, passages []string) ([]float64, error) {
	if c.key == "" {
		return nil, &MissingCredentialError{Provider: RankProviderCohere, Vars: []string{CohereKeyEnv}}
	}
	body := map[string]any{"model": c.model, "query": query, "documents": passages}
	var reply cohereReply
	if err := c.t.post(ctx, c.url, bearer(c.key), body, &reply); err != nil {
		return nil, err
	}
	out := make([]float64, len(passages))
	seen := make([]bool, len(passages))
	for _, r := range reply.Results {
		if r.Index < 0 || r.Index >= len(passages) || seen[r.Index] {
			return nil, &RankError{Provider: RankProviderCohere, StatusCode: http.StatusOK, Problem: fmt.Sprintf("index %d out of range or repeated for %d passages", r.Index, len(passages))}
		}
		seen[r.Index] = true
		out[r.Index] = r.Score
	}
	if len(reply.Results) != len(passages) {
		return nil, &RankError{Provider: RankProviderCohere, StatusCode: http.StatusOK, Problem: fmt.Sprintf("scored %d passages of %d", len(reply.Results), len(passages))}
	}
	return out, nil
}
