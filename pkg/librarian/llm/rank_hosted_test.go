package llm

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
	s := newHostedServer(t, voyageReplyFor)
	const key = "voyage-key-that-must-not-leak"
	t.Setenv(VoyageKeyEnv, key)
	r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "rerank-2.5"})

	got, err := r.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, []float64{scoreOf("first c"), scoreOf("second a"), scoreOf("third b")}, got,
		"score i belongs to passage i, whatever order the service listed them in")
	assert.Equal(t, 1, s.calls, "one ranking is ONE request: the list goes whole")
	assert.Equal(t, "Bearer "+key, s.headers.Get("Authorization"))
	assert.Equal(t, "q", s.got["query"])
	assert.Equal(t, "rerank-2.5", s.got["model"])
	assert.Equal(t, hostedPassages, documents(s.got))
}

func TestCohere_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder(t *testing.T) {
	s := newHostedServer(t, cohereReplyFor)
	const key = "cohere-key-that-must-not-leak"
	t.Setenv(CohereKeyEnv, key)
	r := mustRanker(t, LLMConfig{Provider: RankProviderCohere, BaseURL: s.URL, Model: "rerank-v3.5"})

	got, err := r.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, []float64{scoreOf("first c"), scoreOf("second a"), scoreOf("third b")}, got)
	assert.Equal(t, 1, s.calls)
	assert.Equal(t, "Bearer "+key, s.headers.Get("Authorization"))
	assert.Equal(t, "q", s.got["query"])
	assert.Equal(t, "rerank-v3.5", s.got["model"])
	assert.Equal(t, hostedPassages, documents(s.got))
}

func TestGoogle_SendsWhatTheDocumentationSaysAndReadsScoresBackInPassageOrder(t *testing.T) {
	s := newHostedServer(t, googleReplyFor)
	const token = "ya29.access-token-that-must-not-leak"
	const project = "my-cloud-project-that-must-not-leak"
	stubGoogleTokens(t, token, nil)
	r := mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: project})

	got, err := r.Rerank(context.Background(), "q", hostedPassages)
	require.NoError(t, err)
	assert.Equal(t, []float64{scoreOf("first c"), scoreOf("second a"), scoreOf("third b")}, got)
	assert.Equal(t, 1, s.calls)
	assert.Equal(t, "Bearer "+token, s.headers.Get("Authorization"))
	assert.Equal(t, project, s.headers.Get("X-Goog-User-Project"))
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
	g, err := newGoogleRanker(LLMConfig{Provider: RankProviderGoogle, Project: "proj-1"})
	require.NoError(t, err)
	assert.Equal(t, "https://discoveryengine.googleapis.com/v1/projects/proj-1/locations/global/rankingConfigs/default_ranking_config:rank", g.url)

	v, err := newVoyageRanker(LLMConfig{Provider: RankProviderVoyage, Model: "m"})
	require.NoError(t, err)
	assert.Equal(t, "https://api.voyageai.com/v1/rerank", v.url)

	c, err := newCohereRanker(LLMConfig{Provider: RankProviderCohere, Model: "m"})
	require.NoError(t, err)
	assert.Equal(t, "https://api.cohere.com/v2/rerank", c.url)
}

// TestHosted_AMissingCredentialIsNamedAndNothingIsSent: with the variable empty the
// ranking is refused before any request, naming the VARIABLE and never a value, and the
// classifier reads it as auth_failed.
func TestHosted_AMissingCredentialIsNamedAndNothingIsSent(t *testing.T) {
	t.Run("voyage", func(t *testing.T) {
		s := newHostedServer(t, voyageReplyFor)
		t.Setenv(VoyageKeyEnv, "")
		r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "m"})
		_, err := r.Rerank(context.Background(), "q", hostedPassages)
		var me *MissingCredentialError
		require.True(t, errors.As(err, &me), "%v", err)
		assert.Contains(t, err.Error(), VoyageKeyEnv)
		assert.Equal(t, 0, s.calls, "a request left without a credential")
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
	t.Run("cohere", func(t *testing.T) {
		s := newHostedServer(t, cohereReplyFor)
		t.Setenv(CohereKeyEnv, "")
		r := mustRanker(t, LLMConfig{Provider: RankProviderCohere, BaseURL: s.URL, Model: "m"})
		_, err := r.Rerank(context.Background(), "q", hostedPassages)
		var me *MissingCredentialError
		require.True(t, errors.As(err, &me), "%v", err)
		assert.Contains(t, err.Error(), CohereKeyEnv)
		assert.Equal(t, 0, s.calls)
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
	t.Run("google", func(t *testing.T) {
		s := newHostedServer(t, googleReplyFor)
		stubGoogleTokens(t, "", errors.New("google: could not find default credentials"))
		const project = "project-that-must-not-leak"
		r := mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: project})
		_, err := r.Rerank(context.Background(), "q", hostedPassages)
		var me *MissingCredentialError
		require.True(t, errors.As(err, &me), "%v", err)
		assert.Contains(t, err.Error(), "GOOGLE_APPLICATION_CREDENTIALS")
		assert.NotContains(t, err.Error(), project, "the project reached an error message")
		assert.Equal(t, 0, s.calls)
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
}

// TestHosted_ARefusalIsAStatusAndCarriesNoSecret: a 401 is a RankError with the status a
// classifier reads, issued ONCE, and neither the key, the token nor the project is in it.
func TestHosted_ARefusalIsAStatusAndCarriesNoSecret(t *testing.T) {
	const secret = "credential-that-must-not-leak"
	const project = "project-that-must-not-leak"
	for _, tc := range []struct {
		name  string
		build func(t *testing.T, s *hostedServer) Ranker
	}{
		{"voyage", func(t *testing.T, s *hostedServer) Ranker {
			t.Setenv(VoyageKeyEnv, secret)
			return mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "m"})
		}},
		{"cohere", func(t *testing.T, s *hostedServer) Ranker {
			t.Setenv(CohereKeyEnv, secret)
			return mustRanker(t, LLMConfig{Provider: RankProviderCohere, BaseURL: s.URL, Model: "m"})
		}},
		{"google", func(t *testing.T, s *hostedServer) Ranker {
			stubGoogleTokens(t, secret, nil)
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
			assert.Equal(t, 1, s.calls, "the refused request was issued more than once: nothing here retries")

			s.status, s.body = http.StatusServiceUnavailable, "down"
			_, err = r.Rerank(context.Background(), "q", hostedPassages)
			require.True(t, errors.As(err, &re))
			assert.Equal(t, HealthUnreachable, classifyError(err).Kind)
			assert.Equal(t, 2, s.calls)
		})
	}
}

// TestHosted_AShortOrMisindexedReplyIsRefused: a reply with fewer scores than passages, or
// one that names a position twice, is not a ranking. The caller's contract is that an error
// means "keep the order you had", so a half-answer never becomes an order.
func TestHosted_AShortOrMisindexedReplyIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name, body string
	}{
		{"voyage short", `{"data":[{"index":0,"relevance_score":1}]}`},
		{"voyage repeated", `{"data":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":2},{"index":1,"relevance_score":3}]}`},
		{"voyage out of range", `{"data":[{"index":7,"relevance_score":1},{"index":1,"relevance_score":3},{"index":2,"relevance_score":3}]}`},
		{"voyage not json", `<html>`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newHostedServer(t, voyageReplyFor)
			s.body = tc.body
			t.Setenv(VoyageKeyEnv, "k")
			r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: s.URL, Model: "m"})
			_, err := r.Rerank(context.Background(), "q", hostedPassages)
			require.Error(t, err)
			var re *RankError
			assert.True(t, errors.As(err, &re), "%v", err)
		})
	}
	t.Run("google unknown id", func(t *testing.T) {
		s := newHostedServer(t, googleReplyFor)
		s.body = `{"records":[{"id":"0","score":1},{"id":"1","score":1},{"id":"nine","score":1}]}`
		stubGoogleTokens(t, "tok", nil)
		r := mustRanker(t, LLMConfig{Provider: RankProviderGoogle, BaseURL: s.URL, Project: "p"})
		_, err := r.Rerank(context.Background(), "q", hostedPassages)
		require.Error(t, err)
		var re *RankError
		assert.True(t, errors.As(err, &re), "%v", err)
	})
}

// TestHosted_TheBoundIsTheRoles: rerank_input_tokens cuts a passage before ANY provider
// sees it, not only the cross-encoder.
func TestHosted_TheBoundIsTheRoles(t *testing.T) {
	s := newHostedServer(t, cohereReplyFor)
	t.Setenv(CohereKeyEnv, "k")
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
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	t.Setenv(VoyageKeyEnv, "k")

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

	t.Setenv(VoyageKeyEnv, "k")
	r := mustRanker(t, LLMConfig{Provider: RankProviderVoyage, BaseURL: srv.URL, Model: "m"})
	require.Equal(t, 2, DefaultRankInFlight(RankProviderVoyage))
	require.Equal(t, 1, DefaultRankInFlight(RankProviderCrossEncoder))

	var wg sync.WaitGroup
	for k := 0; k < 3; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			_, err := r.Rerank(context.Background(), "q", []string{fmt.Sprintf("r%d a", k)})
			assert.NoError(t, err)
		}(k)
	}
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
				t.Fatalf("expected the third to enter, got %+v", ev)
			}
		}
	}
	wg.Wait()
}

// TestNewRanker_RefusesWhatItCannotBuild: an unknown provider names the four; a provider
// missing what its service requires says which key.
func TestNewRanker_RefusesWhatItCannotBuild(t *testing.T) {
	_, err := NewRanker(LLMConfig{Provider: "openai"})
	require.Error(t, err)
	for _, p := range RankProviders() {
		assert.Contains(t, err.Error(), p)
	}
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
}

// TestNewRanker_RefusesSelfBecauseItIsNotARankingService. `self` is a value of
// `librarian.rerank_provider` and it is not one of RankProviders: the judge it names
// ranks with the deployment's own chat model and embedder, reads the candidates' own
// vectors, and is therefore built where the candidates are (pkg/search) rather than in
// the ranking role.
//
// The refusal names WHY rather than reporting an unknown word, because a configuration
// that says `self` is not a typo — it is a correct configuration reaching the wrong
// constructor, and the message is what tells the two apart.
func TestNewRanker_RefusesSelfBecauseItIsNotARankingService(t *testing.T) {
	_, err := NewRanker(LLMConfig{Provider: RankProviderSelf})
	require.Error(t, err)
	assert.Contains(t, err.Error(), RankProviderSelf)
	assert.Contains(t, err.Error(), "not a ranking service")
	assert.Contains(t, err.Error(), "pkg/search")

	assert.NotContains(t, RankProviders(), RankProviderSelf,
		"it is not one of the ranking services, and nothing that lists them may offer it")
}

// TestRankError_ClassifiesByStatus is the classifier's reading of the role's own errors.
func TestRankError_ClassifiesByStatus(t *testing.T) {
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
