package llm

import (
	"context"
	"net/http"
)

// The Voyage AI provider: the hosted reranker Anthropic's own documentation delegates
// reranking to ("Anthropic does not offer its own embedding model"; embeddings and
// rerankers are Voyage's — https://platform.claude.com/docs/en/build-with-claude/embeddings).
// A deployment whose chat provider is anthropic has no ranking service under its
// Anthropic key; this is the service that documentation points it at, and it needs no
// host of the operator's.
//
// From https://docs.voyageai.com/reference/reranker-api: `POST https://api.voyageai.com/v1/rerank`,
// `Authorization: Bearer $VOYAGE_API_KEY`; body `query` (required), `documents` (required,
// at most 1000), `model` (required — rerank-2.5, rerank-2.5-lite, rerank-2, rerank-2-lite,
// rerank-1, rerank-lite-1), `top_k` (default all), `return_documents` (default false),
// `truncation` (default true: a document over the model's limit is cut by the service);
// reply `data:[{index, relevance_score}]` sorted by descending score, where `index` is the
// position in the input list. The request sent is the three required fields; the defaults
// of the rest are what this role wants.
//
// One request carries the whole list: the service scores each document on its own, so the
// cross-encoder provider's one-pair form and re-read are not inherited. Everything that
// follows from that — the request, the scatter back into passage order, the refusals — is
// the shared list path's (rank_list.go); what is HERE is the four things this wire is.

const (
	voyageRerankURL = "https://api.voyageai.com/v1/rerank"
	// VoyageKeyEnv is the environment variable the Voyage provider reads its key from at
	// VOYAGE'S OWN endpoint — the name Voyage's own documentation uses. At an address
	// the operator gave, RerankKeyEnv is read instead and this one is never touched:
	// see rank_credential.go for the rule and why it is not the provider's to decide.
	VoyageKeyEnv = "VOYAGE_API_KEY"
)

type voyageRanker struct {
	name  string
	url   string
	model string
	cred  credential
}

// newVoyageRanker builds the provider. `rerank_model` is required (the service requires
// it); `rerank_url` overrides the documented endpoint and is otherwise unset.
func newVoyageRanker(cfg LLMConfig) (*listRanker, error) {
	// The OPERATOR's name for the service, not this wire's, is what every error and
	// status carries: a deployment that stood up its own server speaking this shape
	// called it something, and that is the word it reads back.
	name := rankName(cfg)
	model, err := requireModel(name, cfg.Model, "rerank-2.5, rerank-2.5-lite, …")
	if err != nil {
		return nil, err
	}
	return &listRanker{
		provider: name,
		svc: &voyageRanker{
			name:  name,
			url:   endpointOr(cfg.BaseURL, voyageRerankURL),
			model: model,
			cred:  credentialFor(cfg, fromEnv(name, VoyageKeyEnv)),
		},
		t: newRankTransport(name, cfg.RequestTimeout),
	}, nil
}

func (v *voyageRanker) endpoint() string { return v.url }

func (v *voyageRanker) headers(ctx context.Context) (http.Header, error) { return v.cred.headers(ctx) }

func (v *voyageRanker) body(query string, passages []string) any {
	return map[string]any{"query": query, "documents": passages, "model": v.model}
}

type voyageReply struct {
	Data []struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	} `json:"data"`
}

func (v *voyageRanker) read(raw []byte) ([]scoredAt, error) {
	var reply voyageReply
	if err := decodeReply(v.name, raw, &reply); err != nil {
		return nil, err
	}
	out := make([]scoredAt, len(reply.Data))
	for i, d := range reply.Data {
		out[i] = scoredAt{At: d.Index, Value: d.Score}
	}
	return out, nil
}
