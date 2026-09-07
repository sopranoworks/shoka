package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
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
// cross-encoder provider's one-pair form and re-read are not inherited.

const (
	voyageRerankURL = "https://api.voyageai.com/v1/rerank"
	// VoyageKeyEnv is the environment variable the Voyage provider reads its key from —
	// the name Voyage's own documentation uses.
	VoyageKeyEnv = "VOYAGE_API_KEY"
)

type voyageRanker struct {
	url   string
	model string
	key   string
	t     *rankTransport
}

// newVoyageRanker builds the provider. `rerank_model` is required (the service requires
// it); `rerank_url` overrides the documented endpoint and is otherwise unset.
func newVoyageRanker(cfg LLMConfig) (*voyageRanker, error) {
	model := strings.TrimSpace(cfg.Model)
	if model == "" {
		return nil, errors.New("ranking provider voyage needs rerank_model: the service requires one (rerank-2.5, rerank-2.5-lite, …)")
	}
	u := strings.TrimSpace(cfg.BaseURL)
	if u == "" {
		u = voyageRerankURL
	}
	return &voyageRanker{
		url:   u,
		model: model,
		key:   os.Getenv(VoyageKeyEnv),
		t:     newRankTransport(RankProviderVoyage, cfg.RequestTimeout),
	}, nil
}

type voyageReply struct {
	Data []struct {
		Index int     `json:"index"`
		Score float64 `json:"relevance_score"`
	} `json:"data"`
}

func (v *voyageRanker) rank(ctx context.Context, query string, passages []string) ([]float64, error) {
	if v.key == "" {
		return nil, &MissingCredentialError{Provider: RankProviderVoyage, Vars: []string{VoyageKeyEnv}}
	}
	body := map[string]any{"query": query, "documents": passages, "model": v.model}
	var reply voyageReply
	if err := v.t.post(ctx, v.url, bearer(v.key), body, &reply); err != nil {
		return nil, err
	}
	out := make([]float64, len(passages))
	seen := make([]bool, len(passages))
	for _, d := range reply.Data {
		if d.Index < 0 || d.Index >= len(passages) || seen[d.Index] {
			return nil, &RankError{Provider: RankProviderVoyage, StatusCode: http.StatusOK, Problem: fmt.Sprintf("index %d out of range or repeated for %d passages", d.Index, len(passages))}
		}
		seen[d.Index] = true
		out[d.Index] = d.Score
	}
	if len(reply.Data) != len(passages) {
		return nil, &RankError{Provider: RankProviderVoyage, StatusCode: http.StatusOK, Problem: fmt.Sprintf("scored %d passages of %d", len(reply.Data), len(passages))}
	}
	return out, nil
}
