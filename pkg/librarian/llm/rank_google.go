package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

// The Google provider: Google Cloud's Ranking API, on Discovery Engine. A deployment whose
// chat provider is gemini has no ranking service under its Gemini API key — the Gemini
// Developer API (https://ai.google.dev/api) publishes none, and the genai SDK reaches
// none — so the ranking option Google offers is this Cloud service, under a Cloud
// project and an OAuth credential, and that is what this provider takes.
//
// From https://docs.cloud.google.com/generative-ai-app-builder/docs/ranking and the REST
// reference for `projects.locations.rankingConfigs.rank`:
// `POST https://discoveryengine.googleapis.com/v1/projects/{project}/locations/global/rankingConfigs/default_ranking_config:rank`,
// `Authorization: Bearer <OAuth access token>` (scope cloud-platform) and
// `X-Goog-User-Project: {project}`; body `query`, `records:[{id, title?, content?}]` (at
// most 1000), `model` (optional — absent is `semantic-ranker-default@latest`;
// semantic-ranker-default-004 and -fast-004 take 1024 tokens per record, the -003 and
// -002 models 512, and a longer record is truncated by the service), `topN` (optional),
// `ignoreRecordDetailsInResponse` (return ids and scores only); reply `records:[{id,
// score}]`, `score` "a float value between 0 and 1 that indicates relevance of the
// record". No API key is documented for it.
//
// # The credential
//
// Application Default Credentials, found the way Google's own libraries find them
// (https://docs.cloud.google.com/docs/authentication/application-default-credentials, in
// this order): the JSON file GOOGLE_APPLICATION_CREDENTIALS names; the file
// `gcloud auth application-default login` writes; the attached service account of a
// Google Cloud host. The project is `rerank_project` — configuration, not a secret, but
// it is sent in a header and a path and it appears in no error this provider returns.
// The token source is looked up on the first ranking, kept on success (it refreshes
// itself), and looked up again after a failure, so a credential put in place after the
// process started is found without a restart.
//
// One request carries the whole list; the cross-encoder provider's one-pair form and
// re-read are not inherited.

const (
	googleRankURL       = "https://discoveryengine.googleapis.com/v1/projects/%s/locations/global/rankingConfigs/default_ranking_config:rank"
	cloudPlatformScope  = "https://www.googleapis.com/auth/cloud-platform"
	googleCredentialEnv = "GOOGLE_APPLICATION_CREDENTIALS"
)

// googleTokens finds the Application Default Credentials. It is a variable so a test can
// stand in a token source and never touch the machine's credential files — the lookup
// reads a file in the user's home directory when the variable is unset, which no test may
// do.
var googleTokens = func(ctx context.Context) (oauth2.TokenSource, error) {
	return google.DefaultTokenSource(ctx, cloudPlatformScope)
}

type googleRanker struct {
	url     string
	model   string
	project string
	t       *rankTransport

	mu  sync.Mutex
	src oauth2.TokenSource
}

// newGoogleRanker builds the provider. `rerank_project` is required — the endpoint is
// under the project and the request is billed to it; `rerank_model` is optional and
// omitted from the request when empty so the service's default applies; `rerank_url`
// overrides the documented endpoint (a proxy) and is otherwise the one built from the
// project.
func newGoogleRanker(cfg LLMConfig) (*googleRanker, error) {
	project := strings.TrimSpace(cfg.Project)
	if project == "" {
		return nil, errors.New("ranking provider google needs rerank_project: the Google Cloud project the Ranking API is called under")
	}
	u := strings.TrimSpace(cfg.BaseURL)
	if u == "" {
		u = fmt.Sprintf(googleRankURL, url.PathEscape(project))
	}
	return &googleRanker{
		url:     u,
		model:   strings.TrimSpace(cfg.Model),
		project: project,
		t:       newRankTransport(RankProviderGoogle, cfg.RequestTimeout),
	}, nil
}

// token is the bearer token for one request.
func (g *googleRanker) token(ctx context.Context) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.src == nil {
		// The credential is the process's, not a request's: a token source built on
		// the request's context would refresh through a context that has since ended.
		src, err := googleTokens(context.WithoutCancel(ctx))
		if err != nil {
			return "", &MissingCredentialError{Provider: RankProviderGoogle,
				Detail: "no Application Default Credentials (" + googleCredentialEnv + ", the gcloud application-default file, or an attached service account): " + err.Error()}
		}
		g.src = src
	}
	tok, err := g.src.Token()
	if err != nil {
		return "", &MissingCredentialError{Provider: RankProviderGoogle, Detail: "Application Default Credentials did not yield a token: " + err.Error()}
	}
	return tok.AccessToken, nil
}

type googleRecord struct {
	ID      string `json:"id"`
	Content string `json:"content,omitempty"`
}

type googleReply struct {
	Records []struct {
		ID    string  `json:"id"`
		Score float64 `json:"score"`
	} `json:"records"`
}

func (g *googleRanker) rank(ctx context.Context, query string, passages []string) ([]float64, error) {
	tok, err := g.token(ctx)
	if err != nil {
		return nil, err
	}
	records := make([]googleRecord, len(passages))
	for i, p := range passages {
		records[i] = googleRecord{ID: strconv.Itoa(i), Content: p}
	}
	body := map[string]any{
		"query":                         query,
		"records":                       records,
		"topN":                          len(passages),
		"ignoreRecordDetailsInResponse": true,
	}
	if g.model != "" {
		body["model"] = g.model
	}
	h := bearer(tok)
	h.Set("X-Goog-User-Project", g.project)
	var reply googleReply
	if err := g.t.post(ctx, g.url, h, body, &reply); err != nil {
		return nil, err
	}
	out := make([]float64, len(passages))
	seen := make([]bool, len(passages))
	for _, r := range reply.Records {
		i, convErr := strconv.Atoi(r.ID)
		if convErr != nil || i < 0 || i >= len(passages) || seen[i] {
			return nil, &RankError{Provider: RankProviderGoogle, StatusCode: http.StatusOK, Problem: fmt.Sprintf("record id %q is not one of the %d sent, or is repeated", r.ID, len(passages))}
		}
		seen[i] = true
		out[i] = r.Score
	}
	if len(reply.Records) != len(passages) {
		return nil, &RankError{Provider: RankProviderGoogle, StatusCode: http.StatusOK, Problem: fmt.Sprintf("scored %d passages of %d", len(reply.Records), len(passages))}
	}
	return out, nil
}
