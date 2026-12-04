package llm

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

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
// Google Cloud host. The token source is looked up on the first ranking, kept on success
// (it refreshes itself), and looked up again after a failure, so a credential put in
// place after the process started is found without a restart.
//
// **That is the credential at GOOGLE'S OWN endpoint.** At an address the operator gave,
// the operator's key is read and the ADC lookup does not run at all — the one rule in
// rank_credential.go, which this provider meets like the other three.
//
// The project is `rerank_project` — configuration, not a secret, but it is sent in a
// header and a path and it appears in no error this provider returns. It is required
// whatever the address, because `X-Goog-User-Project` is part of this wire.
//
// One request carries the whole list; the cross-encoder provider's one-pair form and
// re-read are not inherited. The middle is the shared list path's (rank_list.go); what is
// here is the wire — and the one thing that makes this wire its own, which is that its
// reply names a record by an ID rather than by a position.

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
	cred    credential

	// ceiling bounds one request of the token source's own, the way it bounds a ranking
	// (LLMConfig.RequestTimeout); zero is none.
	ceiling time.Duration

	// mu guards the two fields below and is held across nothing that can wait.
	// lock-scope: store, memory
	mu       sync.Mutex
	src      oauth2.TokenSource
	fetching *tokenFetch
}

// tokenFetch is one asking of the credential for a token, shared by the rankings that arrive
// while it lasts. tok and err are set before done is closed.
type tokenFetch struct {
	done chan struct{}
	tok  string
	err  error
}

// newGoogleRanker builds the provider. `rerank_project` is required — the endpoint is
// under the project and the request is billed to it; `rerank_model` is optional to this
// constructor and omitted from the request when empty so the service's default applies;
// `rerank_url` overrides the documented endpoint (a proxy) and is otherwise the one built
// from the project.
func newGoogleRanker(cfg LLMConfig) (*listRanker, error) {
	project := strings.TrimSpace(cfg.Project)
	if project == "" {
		return nil, fmt.Errorf("ranking provider %q needs rerank_project: the Google Cloud project the Ranking API is called under", RankProviderGoogle)
	}
	g := &googleRanker{
		url:     endpointOr(cfg.BaseURL, fmt.Sprintf(googleRankURL, url.PathEscape(project))),
		model:   strings.TrimSpace(cfg.Model),
		project: project,
		ceiling: cfg.RequestTimeout,
	}
	g.cred = credentialFor(cfg, g.token)
	return &listRanker{
		provider: RankProviderGoogle,
		svc:      g,
		t:        newRankTransport(RankProviderGoogle),
	}, nil
}

// token is the bearer token for one request, at Google's own endpoint. Looking the credential
// up and asking it for a token go to the network and take no context, so they run apart from
// any one ranking: each waits for the answer only as long as its own context lasts.
func (g *googleRanker) token(ctx context.Context) (string, error) {
	g.mu.Lock()
	f := g.fetching
	if f == nil {
		f = &tokenFetch{done: make(chan struct{})}
		g.fetching = f
		// The credential is the process's, not a request's: a token source built on
		// the request's context would refresh through a context that has since ended.
		// pass: held by TestGoogle_ARankingThatHasEndedDoesNotWaitForAnothersToken
		go g.fetch(context.WithoutCancel(ctx), g.src, f)
	}
	g.mu.Unlock()
	select {
	case <-f.done:
		return f.tok, f.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// fetch asks src, or the credential looked up where there is none yet, for a token.
func (g *googleRanker) fetch(ctx context.Context, src oauth2.TokenSource, f *tokenFetch) {
	defer func() {
		g.mu.Lock()
		g.src, g.fetching = src, nil
		g.mu.Unlock()
		close(f.done)
	}()
	if src == nil {
		if g.ceiling > 0 {
			// CONFIGURED: `librarian.request_timeout`. A token endpoint that never
			// answers must not be the one every later ranking waits on.
			ctx = context.WithValue(ctx, oauth2.HTTPClient, &http.Client{Timeout: g.ceiling})
		}
		found, err := googleTokens(ctx)
		if err != nil {
			f.err = &MissingCredentialError{Provider: RankProviderGoogle,
				Detail: "no Application Default Credentials (" + googleCredentialEnv + ", the gcloud application-default file, or an attached service account): " + err.Error()}
			return
		}
		src = found
	}
	tok, err := src.Token()
	if err != nil {
		f.err = &MissingCredentialError{Provider: RankProviderGoogle, Detail: "Application Default Credentials did not yield a token: " + err.Error()}
		return
	}
	f.tok = tok.AccessToken
}

func (g *googleRanker) endpoint() string { return g.url }

// headers are the credential's, plus the project the request is billed to, which is part
// of this wire and not of the credential.
func (g *googleRanker) headers(ctx context.Context) (http.Header, error) {
	h, err := g.cred.headers(ctx)
	if err != nil {
		return nil, err
	}
	h.Set("X-Goog-User-Project", g.project)
	return h, nil
}

type googleRecord struct {
	ID      string `json:"id"`
	Content string `json:"content,omitempty"`
}

func (g *googleRanker) body(query string, passages []string) any {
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
	return body
}

type googleReply struct {
	Records []struct {
		ID    string  `json:"id"`
		Score float64 `json:"score"`
	} `json:"records"`
}

// read turns this service's record ids back into the positions they were sent as. The id
// is the only thing about this reply that is not shared: an id that is not a number is
// not one of the ids sent, and it is refused here because nothing else knows how this
// service names a record.
func (g *googleRanker) read(raw []byte) ([]scoredAt, error) {
	var reply googleReply
	if err := decodeReply(RankProviderGoogle, raw, &reply); err != nil {
		return nil, err
	}
	out := make([]scoredAt, len(reply.Records))
	for i, r := range reply.Records {
		at, err := strconv.Atoi(r.ID)
		if err != nil {
			return nil, &RankError{Provider: RankProviderGoogle, StatusCode: http.StatusOK,
				Problem: fmt.Sprintf("record id %q is not one of the ids sent", r.ID)}
		}
		out[i] = scoredAt{At: at, Value: r.Score}
	}
	return out, nil
}
