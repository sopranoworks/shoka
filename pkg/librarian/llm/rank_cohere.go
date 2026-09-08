package llm

import (
	"context"
	"net/http"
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
// re-read are not inherited. The middle — the request, the scatter back into passage
// order, the refusals — is the shared list path's (rank_list.go).

const (
	cohereRerankURL = "https://api.cohere.com/v2/rerank"
	// CohereKeyEnv is the environment variable the Cohere provider reads its key from at
	// COHERE'S OWN endpoint — the name Cohere's SDKs read. At an address the operator
	// gave, RerankKeyEnv is read instead (rank_credential.go).
	CohereKeyEnv = "CO_API_KEY"
)

type cohereRanker struct {
	name  string
	url   string
	model string
	cred  credential
}

// newCohereRanker builds the provider. `rerank_model` is required (the service requires
// it); `rerank_url` overrides the documented endpoint and is otherwise unset.
func newCohereRanker(cfg LLMConfig) (*listRanker, error) {
	// The operator's name for the service, as in rank_voyage.go.
	name := rankName(cfg)
	model, err := requireModel(name, cfg.Model, "rerank-v3.5, rerank-v4.0-pro, …")
	if err != nil {
		return nil, err
	}
	return &listRanker{
		provider: name,
		svc: &cohereRanker{
			name:  name,
			url:   endpointOr(cfg.BaseURL, cohereRerankURL),
			model: model,
			cred:  credentialFor(cfg, fromEnv(name, CohereKeyEnv)),
		},
		t: newRankTransport(name, cfg.RequestTimeout),
	}, nil
}

func (c *cohereRanker) endpoint() string { return c.url }

func (c *cohereRanker) headers(ctx context.Context) (http.Header, error) { return c.cred.headers(ctx) }

func (c *cohereRanker) body(query string, passages []string) any {
	return map[string]any{"model": c.model, "query": query, "documents": passages}
}

type cohereReply struct {
	Results []struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	} `json:"results"`
}

func (c *cohereRanker) read(raw []byte) ([]scoredAt, error) {
	var reply cohereReply
	if err := decodeReply(c.name, raw, &reply); err != nil {
		return nil, err
	}
	out := make([]scoredAt, len(reply.Results))
	for i, r := range reply.Results {
		out[i] = scoredAt{At: r.Index, Value: r.Score}
	}
	return out, nil
}
