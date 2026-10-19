package llm

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the ten-second `time.After` is a HANG bound on an in-process channel handoff,
// 123,000 times testspan.InProcessLatency (81µs, the worst measured here under -race).
//
// NOT A CEILING — the 200ms `time.After` following a negative check is how long the test is
// willing to say the thing did not happen. That number is the subject.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
)

// The hosted providers' pins (2026-09-07): each provider sends what its vendor's
// documentation says, carries the credential its vendor names, reads the reply back into
// passage order, and refuses in the role's typed shape. Every server here is a stand-in
// that answers the documented reply shape; no vendor is contacted.
//
// What these establish is the WIRING and the ARITHMETIC — that a request is built as the
// documentation says and a reply is read as it says. Whether a vendor's service ranks a
// real corpus well is not a question a stand-in can answer, and none of these claims it.

// hostedServer records one ranking request and answers with a reply the test composes
// from the documents it received.
type hostedServer struct {
	*httptest.Server
	mu      sync.Mutex
	calls   int
	status  int
	body    string // when set, the literal reply
	reply   func(body map[string]any) string
	got     map[string]any
	headers http.Header
}

func newHostedServer(t *testing.T, reply func(body map[string]any) string) *hostedServer {
	t.Helper()
	s := &hostedServer{status: http.StatusOK, reply: reply}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.calls++
		s.got = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&s.got)
		s.headers = r.Header.Clone()
		w.Header().Set("Content-Type", "application/json")
		if s.status != http.StatusOK {
			w.WriteHeader(s.status)
			_, _ = w.Write([]byte(s.body))
			return
		}
		if s.body != "" {
			_, _ = w.Write([]byte(s.body))
			return
		}
		_, _ = w.Write([]byte(s.reply(s.got)))
	}))
	t.Cleanup(s.Close)
	return s
}

// documents reads the list a request carried, whichever field the provider spells it in.
func documents(body map[string]any) []string {
	var out []string
	if docs, ok := body["documents"].([]any); ok {
		for _, d := range docs {
			s, _ := d.(string)
			out = append(out, s)
		}
	}
	if recs, ok := body["records"].([]any); ok {
		for _, r := range recs {
			m, _ := r.(map[string]any)
			s, _ := m["content"].(string)
			out = append(out, s)
		}
	}
	return out
}

// scoreOf is the stand-in's scoring: the passage's own last byte, so a test can name a
// score per passage and the reply can be sorted DESCENDING the way the vendors sort it,
// which is what makes reading it back into passage order a real step.
func scoreOf(passage string) float64 {
	return float64(passage[len(passage)-1])
}

// sortedDescending is the vendors' reply order: highest score first.
func sortedDescending(docs []string) []int {
	idx := make([]int, len(docs))
	for i := range idx {
		idx[i] = i
	}
	for i := 1; i < len(idx); i++ {
		for j := i; j > 0 && scoreOf(docs[idx[j]]) > scoreOf(docs[idx[j-1]]); j-- {
			idx[j], idx[j-1] = idx[j-1], idx[j]
		}
	}
	return idx
}

func voyageReplyFor(body map[string]any) string {
	docs := documents(body)
	var parts []string
	for _, i := range sortedDescending(docs) {
		parts = append(parts, fmt.Sprintf(`{"index":%d,"relevance_score":%g}`, i, scoreOf(docs[i])))
	}
	return `{"object":"list","data":[` + strings.Join(parts, ",") + `],"model":"m","usage":{"total_tokens":1}}`
}

func cohereReplyFor(body map[string]any) string {
	docs := documents(body)
	var parts []string
	for _, i := range sortedDescending(docs) {
		parts = append(parts, fmt.Sprintf(`{"index":%d,"relevance_score":%g}`, i, scoreOf(docs[i])))
	}
	return `{"id":"x","results":[` + strings.Join(parts, ",") + `],"meta":{}}`
}

// crossEncoderReplyForOnePair is the /v1/rerank family's reply to the one-pair request
// that provider sends. It is here rather than in rank_crossencoder_test.go because the
// credential rule is the ROLE's and its pin ranges over all four providers.
func crossEncoderReplyForOnePair(body map[string]any) string {
	docs := documents(body)
	return fmt.Sprintf(`{"results":[{"index":0,"relevance_score":%g}]}`, scoreOf(docs[0]))
}

func googleReplyFor(body map[string]any) string {
	docs := documents(body)
	var parts []string
	for _, i := range sortedDescending(docs) {
		parts = append(parts, fmt.Sprintf(`{"id":"%d","score":%g}`, i, scoreOf(docs[i])))
	}
	return `{"records":[` + strings.Join(parts, ",") + `]}`
}

// stubGoogleTokens stands in for Application Default Credentials so no test reads the
// machine's credential files.
func stubGoogleTokens(t *testing.T, token string, fail error) {
	t.Helper()
	prev := googleTokens
	googleTokens = func(context.Context) (oauth2.TokenSource, error) {
		if fail != nil {
			return nil, fail
		}
		return oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token}), nil
	}
	t.Cleanup(func() { googleTokens = prev })
}

// The passages every hosted pin ranks: their scores (scoreOf) are 'c', 'a', 'b' — not in
// passage order, so a reply sorted descending must be read back by index.
var hostedPassages = []string{"first c", "second a", "third b"}

func TestVoyage_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVoyage_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder")()
	s := newHostedServer(t, voyageReplyFor)
	const key = "operator-key-that-must-not-leak"
	const vendorKey = "voyage-key-that-must-not-leak"
	t.Setenv(RerankKeyEnv, key)
	t.Setenv(VoyageKeyEnv, vendorKey)
	r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "rerank-2.5"})

	got, err := r.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, []float64{scoreOf("first c"), scoreOf("second a"), scoreOf("third b")}, got,
		"score i belongs to passage i, whatever order the service listed them in")
	assert.Equal(t, 1, s.calls, "one ranking is ONE request: the list goes whole")
	assert.Equal(t, "Bearer "+key, s.headers.Get("Authorization"),
		"the address is the operator's, so the credential is the operator's")
	assert.NotContains(t, fmt.Sprint(s.headers), vendorKey,
		"a vendor's key left for an address the vendor does not own")
	assert.Equal(t, "q", s.got["query"])
	assert.Equal(t, "rerank-2.5", s.got["model"])
	assert.Equal(t, hostedPassages, documents(s.got))
}

func TestCohere_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCohere_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder")()
	s := newHostedServer(t, cohereReplyFor)
	const key = "operator-key-that-must-not-leak"
	const vendorKey = "cohere-key-that-must-not-leak"
	t.Setenv(RerankKeyEnv, key)
	t.Setenv(CohereKeyEnv, vendorKey)
	r := mustRanker(t, LLMConfig{Provider: RankProviderCohere, BaseURL: s.URL, Model: "rerank-v3.5"})

	got, err := r.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, []float64{scoreOf("first c"), scoreOf("second a"), scoreOf("third b")}, got)
	assert.Equal(t, 1, s.calls)
	assert.Equal(t, "Bearer "+key, s.headers.Get("Authorization"))
	assert.NotContains(t, fmt.Sprint(s.headers), vendorKey,
		"a vendor's key left for an address the vendor does not own")
	assert.Equal(t, "q", s.got["query"])
	assert.Equal(t, "rerank-v3.5", s.got["model"])
	assert.Equal(t, hostedPassages, documents(s.got))
}

func TestGoogle_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGoogle_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder")()
	s := newHostedServer(t, googleReplyFor)
	const token = "ya29.access-token-that-must-not-leak"
	const project = "my-cloud-project-that-must-not-leak"
	stubGoogleTokens(t, token, nil)
	t.Setenv(RerankKeyEnv, "")
	r := mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: project})

	got, err := r.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, []float64{scoreOf("first c"), scoreOf("second a"), scoreOf("third b")}, got)
	assert.Equal(t, 1, s.calls)
	assert.Empty(t, s.headers.Get("Authorization"),
		"the address is the operator's and no operator key is set, so no credential is sent — "+
			"and Application Default Credentials were never looked up for it")
	assert.NotContains(t, fmt.Sprint(s.headers), token, "an OAuth token left for an address Google does not serve")
	assert.Equal(t, project, s.headers.Get("X-Goog-User-Project"),
		"the project is this WIRE's and is sent whatever the address")
	assert.Equal(t, "q", s.got["query"])
	assert.Equal(t, float64(len(hostedPassages)), s.got["topN"])
	assert.Equal(t, true, s.got["ignoreRecordDetailsInResponse"])
	_, hasModel := s.got["model"]
	assert.False(t, hasModel, "an unset model is omitted so the service's default applies")
	recs, _ := s.got["records"].([]any)
	require.Len(t, recs, len(hostedPassages))
	for i, rec := range recs {
		m, _ := rec.(map[string]any)
		assert.Equal(t, fmt.Sprint(i), m["id"], "record %d carries its position as its id", i)
		assert.Equal(t, hostedPassages[i], m["content"])
	}

	// A model, when set, is sent.
	rm := mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: project, Model: "semantic-ranker-fast-004"})
	_, err = rm.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, "semantic-ranker-fast-004", s.got["model"])
}

// TestGoogle_TheDocumentedEndpointIsBuiltFromTheProject: with no rerank_url the address
// is the Ranking API's, under the project, at the default ranking config.
func TestGoogle_TheDocumentedEndpointIsBuiltFromTheProject(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGoogle_TheDocumentedEndpointIsBuiltFromTheProject")()
	g, err := newGoogleRanker(LLMConfig{Provider: RankProviderGoogle, Project: "proj-1"})
	require.NoError(t, err)
	assert.Equal(t, "https://discoveryengine.googleapis.com/v1/projects/proj-1/locations/global/rankingConfigs/default_ranking_config:rank", g.svc.endpoint())

	v, err := newVoyageRanker(LLMConfig{Provider: RankProviderVoyage, Model: "m"})
	require.NoError(t, err)
	assert.Equal(t, "https://api.voyageai.com/v1/rerank", v.svc.endpoint())

	c, err := newCohereRanker(LLMConfig{Provider: RankProviderCohere, Model: "m"})
	require.NoError(t, err)
	assert.Equal(t, "https://api.cohere.com/v2/rerank", c.svc.endpoint())
}

// refusingTransport fails the test if a request is issued through it. It is how a pin
// about a provider at its OWN documented endpoint proves that nothing was sent: the
// address of a vendor is not a stand-in in this process, so the only safe way to exercise
// that arm is to make a request impossible.
type refusingTransport struct{ t *testing.T }

func (r refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.t.Fatalf("a request was issued to %s: nothing may leave for a vendor's endpoint from a test", req.URL.Host)
	return nil, nil
}

// atItsOwnEndpoint builds a list provider addressed at nothing — its vendor's documented
// endpoint — with a transport that refuses to send.
func atItsOwnEndpoint(t *testing.T, build func(LLMConfig) (*listRanker, error), cfg LLMConfig) *listRanker {
	t.Helper()
	require.Empty(t, cfg.BaseURL, "this helper is for the vendor's own endpoint")
	l, err := build(cfg)
	require.NoError(t, err)
	l.t.client = &http.Client{Transport: testspan.Transport(t, "ranker", refusingTransport{t: t})}
	return l
}

// TestHosted_TheVendorsCredentialIsRequiredAtTheVendorsOwnEndpoint: with no `rerank_url`
// the provider is at the endpoint its vendor documents, the credential is that vendor's,
// and its absence is refused BEFORE any request — naming the VARIABLE and never a value,
// and read by the classifier as auth_failed.
//
// **What this used to assert, and why it no longer holds.** Until 2026-09-08 the same pin
// stood with `BaseURL` pointing at a stand-in server: the vendor's variable was required
// wherever the provider was addressed. That is wrong against an address the operator gave
// — it refuses a Voyage-shaped service that needs no key, and if the vendor's variable
// happens to be set for something else it sends a vendor's key to an address the vendor
// does not own. The requirement is the vendor endpoint's, so the pin is now taken there,
// and the second arm is TestHosted_AnOperatorsAddressCarriesTheOperatorsCredential.
func TestHosted_TheVendorsCredentialIsRequiredAtTheVendorsOwnEndpoint(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_TheVendorsCredentialIsRequiredAtTheVendorsOwnEndpoint")()
	t.Run("voyage", func(t *testing.T) {
		t.Setenv(VoyageKeyEnv, "")
		t.Setenv(RerankKeyEnv, "an-operator-key-that-is-not-voyages")
		l := atItsOwnEndpoint(t, newVoyageRanker, LLMConfig{Provider: RankProviderVoyage, Model: "m"})
		_, err := l.rank(context.Background(), "q", hostedPassages)
		var me *MissingCredentialError
		require.True(t, errors.As(err, &me), "%v", err)
		assert.Contains(t, err.Error(), VoyageKeyEnv)
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
	t.Run("cohere", func(t *testing.T) {
		t.Setenv(CohereKeyEnv, "")
		t.Setenv(RerankKeyEnv, "an-operator-key-that-is-not-coheres")
		l := atItsOwnEndpoint(t, newCohereRanker, LLMConfig{Provider: RankProviderCohere, Model: "m"})
		_, err := l.rank(context.Background(), "q", hostedPassages)
		var me *MissingCredentialError
		require.True(t, errors.As(err, &me), "%v", err)
		assert.Contains(t, err.Error(), CohereKeyEnv)
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
	t.Run("google", func(t *testing.T) {
		stubGoogleTokens(t, "", errors.New("google: could not find default credentials"))
		t.Setenv(RerankKeyEnv, "an-operator-key-that-is-not-an-oauth-token")
		const project = "project-that-must-not-leak"
		l := atItsOwnEndpoint(t, newGoogleRanker, LLMConfig{Provider: RankProviderGoogle, Project: project})
		_, err := l.rank(context.Background(), "q", hostedPassages)
		var me *MissingCredentialError
		require.True(t, errors.As(err, &me), "%v", err)
		assert.Contains(t, err.Error(), "GOOGLE_APPLICATION_CREDENTIALS")
		assert.NotContains(t, err.Error(), project, "the project reached an error message")
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
	t.Run("the vendor's key is read where the vendor's endpoint is, and nowhere else", func(t *testing.T) {
		// The same provider, at an address the operator gave, with the vendor's
		// variable set and the operator's unset: the ranking is attempted, so the
		// vendor's variable was not consulted at all.
		s := newHostedServer(t, voyageReplyFor)
		t.Setenv(VoyageKeyEnv, "voyage-key-that-must-not-leak")
		t.Setenv(RerankKeyEnv, "")
		r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "m"})
		_, err := r.Rerank(context.Background(), "q", hostedPassages)
		require.NoError(t, err)
		assert.Equal(t, 1, s.calls)
		assert.Empty(t, s.headers.Get("Authorization"))
	})
}

// TestHosted_AnOperatorsAddressCarriesTheOperatorsCredential: every provider, at an
// address the operator gave, reads RerankKeyEnv and nothing else — set, it is the bearer;
// unset, no Authorization header is sent and THE REQUEST IS MADE ANYWAY, because a
// service the operator runs may need no credential at all.
//
// That is how an operator says "this one needs no key" (set the address, leave the
// variable) and "this one needs a different key" (set both). It is the rule the
// cross-encoder provider has had since 2026-09-07, stated once for every provider instead
// of being that one's peculiarity, and nothing about it reads the address: no localhost
// check, no hostname match, no scheme test.
func TestHosted_AnOperatorsAddressCarriesTheOperatorsCredential(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_AnOperatorsAddressCarriesTheOperatorsCredential")()
	for _, tc := range []struct {
		name  string
		reply func(map[string]any) string
		cfg   func(url string) LLMConfig
	}{
		{"crossencoder", crossEncoderReplyForOnePair, func(u string) LLMConfig {
			return LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: u}
		}},
		{"voyage", voyageReplyFor, func(u string) LLMConfig {
			return LLMConfig{Provider: RankProviderVoyage, BaseURL: u, Model: "m"}
		}},
		{"cohere", cohereReplyFor, func(u string) LLMConfig {
			return LLMConfig{Provider: RankProviderCohere, BaseURL: u, Model: "m"}
		}},
		{"google", googleReplyFor, func(u string) LLMConfig {
			return LLMConfig{Provider: RankProviderGoogle, BaseURL: u, Project: "p"}
		}},
	} {
		t.Run(tc.name+" with no key", func(t *testing.T) {
			s := newHostedServer(t, tc.reply)
			t.Setenv(RerankKeyEnv, "")
			stubGoogleTokens(t, "adc-token-that-must-not-leak", nil)
			r := mustRanker(t, tc.cfg(s.URL))
			_, err := r.Rerank(context.Background(), "q", hostedPassages[:1])
			require.NoError(t, err, "a service the operator runs may need no credential")
			assert.Empty(t, s.headers.Get("Authorization"))
		})
		t.Run(tc.name+" with the operator's key", func(t *testing.T) {
			s := newHostedServer(t, tc.reply)
			const key = "operator-key"
			t.Setenv(RerankKeyEnv, key)
			stubGoogleTokens(t, "adc-token-that-must-not-leak", nil)
			r := mustRanker(t, tc.cfg(s.URL))
			_, err := r.Rerank(context.Background(), "q", hostedPassages[:1])
			require.NoError(t, err)
			assert.Equal(t, "Bearer "+key, s.headers.Get("Authorization"))
		})
	}
}

// TestHosted_ARefusalIsAStatusAndCarriesNoSecret: a 401 is a RankError with the status a
// classifier reads, issued ONCE, and neither the key, the token nor the project is in it.
func TestHosted_ARefusalIsAStatusAndCarriesNoSecret(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_ARefusalIsAStatusAndCarriesNoSecret")()
	const secret = "credential-that-must-not-leak"
	const project = "project-that-must-not-leak"
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, s *hostedServer) Ranker
	}{
		{"voyage", func(t *testing.T, s *hostedServer) Ranker {
			t.Setenv(RerankKeyEnv, secret)
			return mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "m"})
		}},
		{"cohere", func(t *testing.T, s *hostedServer) Ranker {
			t.Setenv(RerankKeyEnv, secret)
			return mustRanker(t, LLMConfig{Provider: RankProviderCohere, BaseURL: s.URL, Model: "m"})
		}},
		{"google", func(t *testing.T, s *hostedServer) Ranker {
			t.Setenv(RerankKeyEnv, secret)
			return mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: project})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHostedServer(t, voyageReplyFor)
			s.status, s.body = http.StatusUnauthorized, `{"detail":"invalid key"}`
			r := tc.build(t, s)
			_, err := r.Rerank(context.Background(), "q", hostedPassages)
			require.Error(t, err)
			var re *RankError
			require.True(t, errors.As(err, &re), "%v", err)
			assert.Equal(t, http.StatusUnauthorized, re.StatusCode)
			assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
			assert.NotContains(t, err.Error(), secret)
			assert.NotContains(t, err.Error(), project)
			// A 401 is the service's VERDICT on the request: the same request
			// would get the same answer, so it is issued once. This assertion is
			// unchanged; what changed under it is that "once" is now a decision
			// the dispatcher makes about a verdict rather than the absence of any
			// retry anywhere (service.go, byStatus).
			assert.Equal(t, 1, s.calls, "a refusal is the service's verdict and is not issued again")

			// RE-PINNED 2026-09-08. It used to assert that a 503 also cost exactly
			// ONE further call — `assert.Equal(t, 2, s.calls)` — on the premise
			// that "nothing here retries": the ranking role's request layer has no
			// retry, and until 2026-09-08 nothing above it had one either.
			//
			// That premise is no longer true and the assertion would now freeze the
			// defect it was written beside. A 503 is the endpoint NOT SERVING, and
			// the dispatcher sends the same request once more before it decides the
			// endpoint has stopped serving (pool.go, job.exec). So a 503 costs two
			// calls, and the pin says the sharper thing: a verdict is issued once
			// and a failure to serve is issued twice, through the shipped ranking
			// wiring, which is the distinction the whole reading turns on.
			before := s.calls
			s.status, s.body = http.StatusServiceUnavailable, "down"
			_, err = r.Rerank(context.Background(), "q", hostedPassages)
			require.True(t, errors.As(err, &re))
			assert.Equal(t, HealthUnreachable, classifyError(err).Kind)
			assert.Equal(t, before+2, s.calls, "a 503 is the endpoint not serving: the dispatcher sends it once more, and only once")
		})
	}
}

// TestHosted_AShortOrMisindexedReplyIsRefused: a reply with fewer scores than passages, or
// one that names a position twice, or one that names a position that was never sent, is not
// a ranking. The caller's contract is that an error means "keep the order you had", so a
// half-answer never becomes an order.
//
// **It runs over all three list services, and that is the point.** The refusal is written
// once, above the wire (rank_list.go, scatter), so a break in it is a break in three
// providers at once and this pin says so in three subtests rather than one. Before
// 2026-09-08 the same eight lines stood in each provider's own rank method, and a defect
// repaired in one copy stayed in the other two.
func TestHosted_AShortOrMisindexedReplyIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_AShortOrMisindexedReplyIsRefused")()
	// Each service's spelling of the same three broken replies. Only the field name and
	// the way a position is written differ; what is wrong with them does not.
	for _, svc := range []struct {
		name         string
		cfg          func(url string) LLMConfig
		reply        func(map[string]any) string
		short, twice string
		outOfRange   string
		unparseable  string
	}{
		{
			name:        "voyage",
			cfg:         func(u string) LLMConfig { return LLMConfig{Provider: RankProviderVoyage, BaseURL: u, Model: "m"} },
			reply:       voyageReplyFor,
			short:       `{"data":[{"index":0,"relevance_score":1}]}`,
			twice:       `{"data":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":2},{"index":1,"relevance_score":3}]}`,
			outOfRange:  `{"data":[{"index":7,"relevance_score":1},{"index":1,"relevance_score":3},{"index":2,"relevance_score":3}]}`,
			unparseable: `<html>`,
		},
		{
			name:        "cohere",
			cfg:         func(u string) LLMConfig { return LLMConfig{Provider: RankProviderCohere, BaseURL: u, Model: "m"} },
			reply:       cohereReplyFor,
			short:       `{"results":[{"index":0,"relevance_score":1}]}`,
			twice:       `{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":2},{"index":1,"relevance_score":3}]}`,
			outOfRange:  `{"results":[{"index":7,"relevance_score":1},{"index":1,"relevance_score":3},{"index":2,"relevance_score":3}]}`,
			unparseable: `<html>`,
		},
		{
			name:        "google",
			cfg:         func(u string) LLMConfig { return LLMConfig{Provider: RankProviderGoogle, BaseURL: u, Project: "p"} },
			reply:       googleReplyFor,
			short:       `{"records":[{"id":"0","score":1}]}`,
			twice:       `{"records":[{"id":"0","score":1},{"id":"0","score":2},{"id":"1","score":3}]}`,
			outOfRange:  `{"records":[{"id":"7","score":1},{"id":"1","score":3},{"id":"2","score":3}]}`,
			unparseable: `<html>`,
		},
	} {
		for _, tc := range []struct{ what, body string }{
			{"short", svc.short},
			{"a position twice", svc.twice},
			{"a position never sent", svc.outOfRange},
			{"not the reply at all", svc.unparseable},
		} {
			t.Run(svc.name+": "+tc.what, func(t *testing.T) {
				s := newHostedServer(t, svc.reply)
				s.body = tc.body
				t.Setenv(RerankKeyEnv, "")
				r := mustRanker(t, svc.cfg(s.URL))
				_, err := r.Rerank(context.Background(), "q", hostedPassages)
				require.Error(t, err)
				var re *RankError
				assert.True(t, errors.As(err, &re), "%v", err)
			})
		}
	}
	// The one refusal that is NOT shared: this service names a record by an id, so an id
	// that is not a position at all is refused where the id is read.
	t.Run("google: an id that is not one of the ids sent", func(t *testing.T) {
		s := newHostedServer(t, googleReplyFor)
		s.body = `{"records":[{"id":"0","score":1},{"id":"1","score":1},{"id":"nine","score":1}]}`
		t.Setenv(RerankKeyEnv, "")
		r := mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: "p"})
		_, err := r.Rerank(context.Background(), "q", hostedPassages)
		require.Error(t, err)
		var re *RankError
		require.True(t, errors.As(err, &re), "%v", err)
		assert.Contains(t, re.Problem, "record id")
	})
}

// TestHosted_TheBoundIsTheRoles: rerank_input_tokens cuts a passage before ANY provider
// sees it, not only the cross-encoder.
func TestHosted_TheBoundIsTheRoles(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_TheBoundIsTheRoles")()
	s := newHostedServer(t, cohereReplyFor)
	long := strings.Repeat("words ", 100)
	r := mustRanker(t, LLMConfig{Provider: RankProviderCohere, BaseURL: s.URL, Model: "m", InputTokens: 32})
	_, err := r.Rerank(context.Background(), "q", []string{long, "short"})
	require.NoError(t, err)
	docs := documents(s.got)
	require.Len(t, docs, 2)
	assert.LessOrEqual(t, len(docs[0]), 32)
	assert.True(t, strings.HasPrefix(long, docs[0]))
	assert.Equal(t, "short", docs[1])
}

// TestHosted_TheCeilingIsRequestTimeoutAndNamesItself: one ranking request is bounded by
// the operator's ceiling and the error says which bound fired.
func TestHosted_TheCeilingIsRequestTimeoutAndNamesItself(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_TheCeilingIsRequestTimeoutAndNamesItself")()
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })

	const ceiling = 100 * time.Millisecond
	r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: srv.URL, Model: "m", RequestTimeout: ceiling})
	started := time.Now()
	_, err := r.Rerank(context.Background(), "q", hostedPassages)
	took := time.Since(started)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "request_timeout ceiling")
	assert.Less(t, took, 10*ceiling)
}

// TestHosted_TwoRankingsAreAtTheServiceAtOnceByDefault: the pool default is the
// PROVIDER's — two for a hosted service, by the chat role's argument — and the
// cross-encoder's one is not carried to a service it was never measured against.
func TestHosted_TwoRankingsAreAtTheServiceAtOnceByDefault(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_TwoRankingsAreAtTheServiceAtOnceByDefault")()
	testspan.Repeatable(t, "TestHosted_TwoRankingsAreAtTheServiceAtOnceByDefault", func() {
		events := make(chan holdEvent)
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			doc := documents(body)[0]
			events <- holdEvent{doc: doc, enter: true}
			select {
			case <-release:
			case <-r.Context().Done():
				events <- holdEvent{doc: doc, enter: false}
				return
			}
			events <- holdEvent{doc: doc, enter: false}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(voyageReplyFor(body)))
		}))
		t.Cleanup(srv.Close)
		next := func() holdEvent {
			select {
			case ev := <-events:
				return ev
			case <-time.After(10 * time.Second):
				t.Fatalf("no event for 10s")
				return holdEvent{}
			}
		}

		r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: srv.URL, Model: "m"})
		require.Equal(t, 2, DefaultRankInFlight(RankProviderVoyage))
		require.Equal(t, 1, DefaultRankInFlight(RankProviderCrossEncoder))

		var wg sync.WaitGroup
		const rankings = 4
		for k := 0; k < rankings; k++ {
			wg.Add(1)
			go func(k int) {
				defer wg.Done()
				_, err := r.Rerank(context.Background(), "q", []string{fmt.Sprintf("r%d a", k)})
				assert.NoError(t, err)
			}(k)
		}

		// RE-PINNED 2026-09-10. What stood here asserted that two rankings were at the
		// service at once FROM THE FIRST, because the pool ran at the configured number from
		// its first request. It no longer does and must not: the number is a ceiling, the
		// level starts at one, and it rises when the endpoint has served a request the level
		// itself was holding work back from (pool.go). So the FIRST ranking is alone — which
		// is asserted here and was not asserted before — and two are at the service once the
		// service has shown it serves one.
		if ev := next(); !ev.enter {
			t.Fatalf("expected an entry, got %+v", ev)
		}
		select {
		case ev := <-events:
			t.Fatalf("a second ranking entered before the service had served anything: %+v", ev)
		case <-time.After(200 * time.Millisecond):
		}
		release <- struct{}{}
		if ev := next(); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}

		// The service served one, so the level rises to the hosted default of two.
		for i := 0; i < 2; i++ {
			if ev := next(); !ev.enter {
				t.Fatalf("expected an entry, got %+v", ev)
			}
		}
		select {
		case ev := <-events:
			t.Fatalf("a third ranking entered at the hosted default of two: %+v", ev)
		case <-time.After(200 * time.Millisecond):
		}
		for i := 0; i < 3; i++ {
			release <- struct{}{}
			if ev := next(); ev.enter {
				t.Fatalf("expected an exit, got %+v", ev)
			}
			if i == 0 {
				if ev := next(); !ev.enter {
					t.Fatalf("expected the fourth to enter on the freed slot, got %+v", ev)
				}
			}
		}
		wg.Wait()
	})
}

// TestHosted_AServerOfTheOperatorsIsAWireNameAndAnAddress (2026-09-08) is §4's first pin:
// a ranking server of the operator's is configured with ONE key — the wire's name — plus
// an address, optionally a model, and a credential that may be absent; and the request
// goes to that address in that wire's shape.
//
// There is no second key saying what the server speaks, because the name says it. With an
// address given, nothing of the vendor is in play: not its endpoint, not its credential
// variable, not any model of its catalogue.
func TestHosted_AServerOfTheOperatorsIsAWireNameAndAnAddress(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHosted_AServerOfTheOperatorsIsAWireNameAndAnAddress")()
	// The vendors' own variables are exported throughout, so that "the vendor is not in
	// play" is observed rather than arranged.
	t.Setenv(VoyageKeyEnv, "a-voyage-key")
	t.Setenv(CohereKeyEnv, "a-cohere-key")
	t.Setenv(RerankKeyEnv, "")

	for _, c := range []struct {
		wire  string
		model string
		// wants are fragments the request body must carry, and the reply the
		// operator's server sends back in that wire's shape.
		wants []string
		reply string
	}{
		{RankProviderCrossEncoder, "", []string{`"documents"`, `"query"`, `"top_n"`},
			`{"results":[{"index":0,"relevance_score":0.5}]}`},
		{RankProviderCohere, "whatever-my-server-calls-it", []string{`"documents"`, `"model"`, `"query"`},
			`{"results":[{"index":0,"relevance_score":0.5}]}`},
		{RankProviderVoyage, "whatever-my-server-calls-it", []string{`"documents"`, `"model"`, `"query"`},
			`{"data":[{"index":0,"relevance_score":0.5}]}`},
	} {
		t.Run(c.wire, func(t *testing.T) {
			var gotBody, gotAuth, gotPath string
			var hits int
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits++
				b, _ := io.ReadAll(r.Body)
				gotBody, gotAuth, gotPath = string(b), r.Header.Get("Authorization"), r.URL.Path
				_, _ = w.Write([]byte(c.reply))
			}))
			defer s.Close()

			r, err := NewRanker(LLMConfig{Provider: c.wire, BaseURL: s.URL + "/my/own/path", Model: c.model})
			require.NoError(t, err, "a wire name and an address is the whole configuration")
			t.Cleanup(func() { _ = r.(io.Closer).Close() })

			scores, err := r.Rerank(context.Background(), "q", []string{"p"})
			require.NoError(t, err)
			require.Equal(t, []float64{0.5}, scores)

			require.Positive(t, hits, "the request did not reach the operator's server")
			assert.Equal(t, "/my/own/path", gotPath,
				"the address is used as given: nothing appends a vendor's path")
			assert.Empty(t, gotAuth,
				"a vendor's key left for an address the vendor does not own, or a header was invented")
			for _, w := range c.wants {
				assert.Contains(t, gotBody, w, "the body is not this wire's shape")
			}
			if c.model == "" {
				assert.NotContains(t, gotBody, `"model"`,
					"an omitted model became a name in the request")
			} else {
				assert.Contains(t, gotBody, c.model, "the model sent is the operator's string")
			}
		})
	}
}

// TestNewRanker_RefusesWhatItCannotBuild: a name this module does not speak names the wires
// it does; a wire missing what its service requires says which key.
//
// **What this test used to assert, twice**: first that `NewRanker({Provider:"openai"})` was
// the unknown-provider case; then (2026-09-08) that a FREE name reached a wire through
// LLMConfig.Wire, that a name and a wire could differ, and that the refusal named
// `rerank_wire`. Both are gone with the free-word premise: a name IS a wire, `Wire` is
// removed from LLMConfig, and there is one name in the refusal because there is one name.
func TestNewRanker_RefusesWhatItCannotBuild(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewRanker_RefusesWhatItCannotBuild")()
	_, err := NewRanker(LLMConfig{Provider: "rank-box", BaseURL: "http://127.0.0.1:1/v1/rerank", Model: "m"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "rank-box", "the refusal names what the operator wrote")
	assert.NotContains(t, err.Error(), "rerank_wire", "a second key came back into the message")
	for _, p := range RankProviders() {
		assert.Contains(t, err.Error(), p, "the refusal names the wires this module speaks")
	}

	// A server of the operator's is a WIRE NAME and an address: the name says the shape,
	// the address says who answers, and nothing about the vendor is in play. The stand-in
	// refuses, in this process, so the refusal is the role's typed one.
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer s.Close()
	r, err := NewRanker(LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: s.URL})
	require.NoError(t, err, "a model is not required of this wire: a single-model server applies its own")
	t.Cleanup(func() { _ = r.(io.Closer).Close() })
	_, err = r.Rerank(context.Background(), "q", []string{"p"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), RankProviderCrossEncoder,
		"the error names the wire, which is what the operator wrote")

	for _, tc := range []struct {
		cfg LLMConfig
		key string
	}{
		{LLMConfig{Provider: RankProviderCrossEncoder}, "rerank_url"},
		{LLMConfig{Provider: RankProviderVoyage}, "rerank_model"},
		{LLMConfig{Provider: RankProviderCohere}, "rerank_model"},
		{LLMConfig{Provider: RankProviderGoogle, Model: "m"}, "rerank_project"},
	} {
		_, err := NewRanker(tc.cfg)
		require.Error(t, err, "%+v", tc.cfg)
		assert.Contains(t, err.Error(), tc.key)
	}

	// And the two wires whose services apply their own default take none: what
	// internal/config requires of a Shoka file it requires there, and this module's
	// minima are the library's.
	for _, cfg := range []LLMConfig{
		{Provider: RankProviderCrossEncoder, BaseURL: s.URL},
		{Provider: RankProviderGoogle, Project: "p"},
	} {
		got, err := NewRanker(cfg)
		require.NoError(t, err, "%+v", cfg)
		_ = got.(io.Closer).Close()
	}
}

// TestNewRanker_RefusesAChatWireBecauseItIsNotARankingService replaces
// TestNewRanker_RefusesSelfBecauseItIsNotARankingService.
//
// **What that test used to assert**: that `self` — a fifth value of
// `librarian.rerank_provider` — was refused here, and (2026-09-08) that each of the three
// chat vendor names was refused as an alias for it, including when a `rerank_wire` was
// named beside it.
//
// **Why that is no longer right**: `self` is removed as a value, and LLMConfig.Wire with
// it. What remains is the three CHAT WIRES, refused for the reason `self` was: the judge
// they name ranks with the deployment's own chat model and embedder, reads the candidates'
// own vectors, and is built where the candidates are (pkg/search) rather than in the
// ranking role.
//
// The refusal names WHY rather than reporting an unknown word, because a configuration
// that says `openai` is not a typo — it is a correct configuration reaching the wrong
// constructor, and the message is what tells the two apart.
func TestNewRanker_RefusesAChatWireBecauseItIsNotARankingService(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewRanker_RefusesAChatWireBecauseItIsNotARankingService")()
	testspan.Repeatable(t, "TestNewRanker_RefusesAChatWireBecauseItIsNotARankingService", func() {
		for _, prov := range RankChatWires() {
			t.Run(prov, func(t *testing.T) {
				// A complete configuration in every other respect, so that what is
				// refused is the NAME and not a missing key.
				_, err := NewRanker(LLMConfig{Provider: prov, BaseURL: "http://127.0.0.1:1/v1",
					Model: "a-writer", Project: "p"})
				require.Error(t, err)
				assert.Contains(t, err.Error(), prov)
				assert.Contains(t, err.Error(), "not a ranking service")
				assert.Contains(t, err.Error(), "pkg/search")

				assert.NotContains(t, RankProviders(), prov,
					"it is not one of the ranking wires, and nothing that lists them may offer it")
				assert.True(t, RanksWithOwnModels(prov))
			})
		}
		assert.False(t, RanksWithOwnModels(RankProviderGoogle),
			"the Cloud Ranking API is a ranking wire; only the CHAT spelling of that vendor is one of these")
		for _, w := range RankProviders() {
			assert.False(t, RanksWithOwnModels(w), "wire %q", w)
		}
		// `self` is not a name here at all any more: it is neither a chat wire nor a ranking
		// one, so it is refused as a shape this module does not speak. internal/config
		// refuses it earlier, and by name, which is where an operator meets it.
		_, err := NewRanker(LLMConfig{Provider: "self", BaseURL: "http://127.0.0.1:1/v1", Model: "m"})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "not a wire this module speaks")
		assert.False(t, RanksWithOwnModels("self"))
	})
}

// TestRankError_ClassifiesByStatus is the classifier's reading of the role's own errors.
func TestRankError_ClassifiesByStatus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRankError_ClassifiesByStatus")()
	assert.Equal(t, HealthUnreachable, classifyError(&RankError{Provider: "voyage", StatusCode: 503}).Kind)
	assert.Equal(t, HealthAuthFailed, classifyError(&RankError{Provider: "voyage", StatusCode: 403}).Kind)
	assert.Equal(t, HealthModelNotFound, classifyError(&RankError{Provider: "voyage", StatusCode: 400, Body: "unknown model"}).Kind)
	assert.Equal(t, HealthMisconfigured, classifyError(&RankError{Provider: "voyage", StatusCode: 200, Problem: "unparseable reply"}).Kind)
	assert.Equal(t, HealthAuthFailed, classifyError(fmt.Errorf("wrapped: %w", &MissingCredentialError{Provider: "cohere", Vars: []string{CohereKeyEnv}})).Kind)
	// The detail names the variable and no value.
	res := classifyError(&MissingCredentialError{Provider: "cohere", Vars: []string{CohereKeyEnv}})
	assert.Contains(t, res.Detail, CohereKeyEnv)
	assert.Contains(t, res.Detail, "empty or unset")
}
