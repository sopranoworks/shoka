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
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The cross-encoder provider's pins, carried from pkg/librarian/crossencoder_test.go and
// aboundperrole_test.go on 2026-09-07 when the client became one provider of the ranking
// role. Every property here is the PROVIDER's — the wire, the one-pair form, the re-read
// — except the bound and the ceiling, which are the role's and are pinned through it.
//
// Two properties the 2026-08-07 directive asked for still hold and still hold here:
//
//   - CONFIGURED-BUT-BROKEN MEANS DEGRADED, NOT FAILED. An endpoint that stops answering
//     must cost the query its reranking and nothing else, and the error must say so.
//   - ABSENT MEANS ABSENT is the configuration owner's now (internal/libconfig): with no
//     provider and no address no ranker is built at all.

// rerankServer is a /v1/rerank endpoint whose reply is whatever the test says.
//
// The provider sends ONE pair per request, so the server answers each request with the
// score of the ONE document it carries, looked up by the document's text in `scores` —
// by text rather than by call order, so a test's expectations cannot silently depend on
// the sequence the client happens to issue requests in. `failFrom`, when positive,
// makes every request from that call number onward misbehave per status/body, which is
// what lets a test break the loop MID-WAY rather than only at the first request.
type rerankServer struct {
	*httptest.Server
	status   int
	body     string
	scores   map[string]float64
	failFrom int // 1-based call number the failure starts at; 0 means every call
	calls    int
	gotBody  map[string]any
	bodies   []map[string]any
	headers  []http.Header
}

func newRerankServer(t *testing.T) *rerankServer {
	t.Helper()
	s := &rerankServer{status: http.StatusOK, scores: map[string]float64{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.gotBody = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&s.gotBody)
		s.bodies = append(s.bodies, s.gotBody)
		s.headers = append(s.headers, r.Header.Clone())
		w.Header().Set("Content-Type", "application/json")
		failing := s.failFrom == 0 || s.calls >= s.failFrom
		if failing && s.status != http.StatusOK {
			w.WriteHeader(s.status)
			_, _ = w.Write([]byte(s.body))
			return
		}
		w.WriteHeader(http.StatusOK)
		if failing && s.body != "" {
			_, _ = w.Write([]byte(s.body))
			return
		}
		score := 0.0
		if docs, ok := s.gotBody["documents"].([]any); ok && len(docs) == 1 {
			if text, ok := docs[0].(string); ok {
				score = s.scores[text]
			}
		}
		_, _ = w.Write([]byte(fmt.Sprintf(`{"results":[{"index":0,"relevance_score":%g}]}`, score)))
	}))
	t.Cleanup(s.Close)
	return s
}

// mustRanker builds a ranker through the one constructor and retires it at cleanup.
func mustRanker(t *testing.T, cfg LLMConfig) Ranker {
	t.Helper()
	r, err := NewRanker(cfg)
	require.NoError(t, err)
	t.Cleanup(func() { _ = r.(io.Closer).Close() })
	return r
}

// crossEncoderAt builds the cross-encoder provider for a server, with no key in the
// environment: what every deployment that has set rerank_url runs.
func crossEncoderAt(t *testing.T, url, model string) Ranker {
	t.Helper()
	t.Setenv(RerankKeyEnv, "")
	return mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: url, Model: model})
}

func (s *rerankServer) ranker(t *testing.T) Ranker {
	t.Helper()
	return crossEncoderAt(t, s.URL+"/v1/rerank", "")
}

// sent returns the one document each request carried, in call order.
func (s *rerankServer) sent() []string {
	out := make([]string, 0, len(s.bodies))
	for _, b := range s.bodies {
		if docs, ok := b["documents"].([]any); ok && len(docs) == 1 {
			if text, ok := docs[0].(string); ok {
				out = append(out, text)
			}
		}
	}
	return out
}

func TestCrossEncoder_NeedsAnAddress(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_NeedsAnAddress")()
	testspan.Repeatable(t, "TestCrossEncoder_NeedsAnAddress", func() {
		for _, u := range []string{"", "   "} {
			_, err := NewRanker(LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: u, Model: "m"})
			require.Error(t, err, "rerank_url %q", u)
			assert.Contains(t, err.Error(), "rerank_url")
		}
	})
}

func TestCrossEncoder_ScoresAreReturnedInPassageOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_ScoresAreReturnedInPassageOrder")()
	s := newRerankServer(t)
	// Deliberately not sorted, and deliberately not alphabetical.
	s.scores = map[string]float64{"a": -3, "b": 9, "c": 1}
	got, err := s.ranker(t).Rerank(context.Background(), "q", []string{"a", "b", "c"})
	require.NoError(t, err)
	assert.Equal(t, []float64{-3, 9, 1}, got, "score i belongs to passage i")
	assert.Equal(t, "q", s.gotBody["query"])
	_, hasModel := s.gotBody["model"]
	assert.False(t, hasModel, "an unset model is omitted, not sent empty")
}

// TestCrossEncoder_OnePairPerRequest is the 2026-08-10 directive's fix, pinned at the
// request level: N passages are N requests, each carrying exactly one document. The
// batch dimension is what made the endpoint's scores position-dependent (eb5b29a), so a
// request that carries two documents is the regression this test exists to catch.
func TestCrossEncoder_OnePairPerRequest(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_OnePairPerRequest")()
	s := newRerankServer(t)
	_, err := s.ranker(t).Rerank(context.Background(), "q", []string{"a", "b", "c"})
	require.NoError(t, err)
	require.Equal(t, 4, s.calls, "three passages are three requests, plus one that verifies the first")
	for i, body := range s.bodies {
		docs, ok := body["documents"].([]any)
		require.True(t, ok, "request %d carries a document list", i+1)
		assert.Len(t, docs, 1, "request %d carries exactly ONE document", i+1)
		assert.Equal(t, float64(1), body["top_n"], "request %d asks for the one score it sent", i+1)
	}
}

// TestCrossEncoder_RequestForAPassageIsIndependentOfItsCompany is position independence
// AS THE CLIENT CAN GUARANTEE IT: the bytes sent for a passage do not depend on what
// else is being scored, in what order, or how much of it.
func TestCrossEncoder_RequestForAPassageIsIndependentOfItsCompany(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_RequestForAPassageIsIndependentOfItsCompany")()
	requestFor := func(passages []string, at int) map[string]any {
		s := newRerankServer(t)
		_, err := s.ranker(t).Rerank(context.Background(), "q", passages)
		require.NoError(t, err)
		require.Len(t, s.bodies, len(passages)+1, "one request per passage plus the verification")
		return s.bodies[at]
	}
	alone := requestFor([]string{"p"}, 0)
	first := requestFor([]string{"p", "other", "third"}, 0)
	last := requestFor([]string{"other", "third", "p"}, 2)
	assert.Equal(t, alone, first, "the same pair sends the same request at index 0 of three")
	assert.Equal(t, alone, last, "and at the last index — there is no position to depend on")
}

func TestCrossEncoder_ModelIsSentOnlyWhenConfigured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_ModelIsSentOnlyWhenConfigured")()
	s := newRerankServer(t)
	s.scores = map[string]float64{"a": 1}
	ce := crossEncoderAt(t, s.URL+"/v1/rerank", "bge-reranker-v2-m3")
	_, err := ce.Rerank(context.Background(), "q", []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, "bge-reranker-v2-m3", s.gotBody["model"])
}

// TestCrossEncoder_TheKeyIsSentOnlyWhenSet: the credential is OPTIONAL for this provider
// — most self-hosted servers run without one — so an empty variable sends no
// Authorization header at all, and a set one sends it as a bearer. And the key never
// comes back in an error, whatever the server answers.
func TestCrossEncoder_TheKeyIsSentOnlyWhenSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_TheKeyIsSentOnlyWhenSet")()
	t.Run("unset: no header", func(t *testing.T) {
		s := newRerankServer(t)
		_, err := s.ranker(t).Rerank(context.Background(), "q", []string{"a"})
		require.NoError(t, err)
		for i, h := range s.headers {
			_, has := h["Authorization"]
			assert.False(t, has, "request %d carried an Authorization header with no key configured", i+1)
		}
	})
	t.Run("set: a bearer, and never in an error", func(t *testing.T) {
		s := newRerankServer(t)
		const key = "local-server-key-that-must-not-leak"
		t.Setenv(RerankKeyEnv, key)
		ce := mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: s.URL + "/v1/rerank"})
		_, err := ce.Rerank(context.Background(), "q", []string{"a"})
		require.NoError(t, err)
		require.NotEmpty(t, s.headers)
		assert.Equal(t, "Bearer "+key, s.headers[0].Get("Authorization"))

		s.status, s.body = http.StatusUnauthorized, `{"error":"bad key"}`
		_, err = ce.Rerank(context.Background(), "q", []string{"a"})
		require.Error(t, err)
		assert.NotContains(t, err.Error(), key, "the key reached an error message")
		var re *RankError
		require.True(t, errors.As(err, &re), "a refused status is a RankError: %v", err)
		assert.Equal(t, http.StatusUnauthorized, re.StatusCode)
		assert.Equal(t, HealthAuthFailed, classifyError(err).Kind)
	})
}

// TestCrossEncoder_EveryFailureDegradesRatherThanFails is the §1.2 property. Each case is
// a distinct way a real endpoint goes wrong, and every one of them must cost the query its
// reranking and nothing else.
//
// # calls, RE-PINNED 2026-09-08
//
// It used to assert 1 for every case but the last, under the message "the failing request
// was issued more than once: nothing here retries" — true of this role's request layer,
// which still retries nothing, and true of everything above it until the dispatcher gained
// its one retry (pool.go, job.exec).
//
// What the counts say now is sharper than "nothing retries", and it is the distinction the
// dispatcher's whole reading turns on: a reply that ARRIVED and was not a ranking is the
// endpoint serving, and is issued ONCE however wrong it is; a 5xx is the endpoint not
// serving, and is issued twice before the pool decides it has stopped. Five of these seven
// cases are the first kind — a 200 whose body is not a ranking — and they are the reason
// the reading recognises "not served" positively instead of treating every unrecognised
// error as one (service.go, didNotServe).
func TestCrossEncoder_EveryFailureDegradesRatherThanFails(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_EveryFailureDegradesRatherThanFails")()
	cases := []struct {
		name  string
		setup func(*rerankServer)
		calls int
	}{
		// A 5xx: the endpoint did not serve it, so the dispatcher sends it once more.
		{"non-200", func(s *rerankServer) { s.status = http.StatusInternalServerError; s.body = "boom" }, 2},
		{"unparseable body", func(s *rerankServer) { s.body = "not json" }, 1},
		{"backend error field", func(s *rerankServer) { s.body = `{"error":{"message":"model not loaded"}}` }, 1},
		{"no score for the pair", func(s *rerankServer) { s.body = `{"results":[]}` }, 1},
		{"two scores for one pair", func(s *rerankServer) {
			s.body = `{"results":[{"index":0,"relevance_score":1},{"index":1,"relevance_score":2}]}`
		}, 1},
		{"index out of range", func(s *rerankServer) {
			s.body = `{"results":[{"index":3,"relevance_score":9}]}`
		}, 1},
		// The per-pair loop's own failure shape: two pairs answer and the third does
		// not. The candidate must keep the caller's existing order — the two real
		// scores must not become a partial ranking.
		// Three pairs, the third refused with a 5xx; the dispatcher then sends the
		// whole ranking again and its FIRST pair is refused too (failFrom is a call
		// count, not a pair index), so the endpoint sees four requests.
		{"failure on the LAST pair only", func(s *rerankServer) {
			s.failFrom = 3
			s.status = http.StatusInternalServerError
			s.body = "boom"
		}, 4},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newRerankServer(t)
			tc.setup(s)

			_, err := s.ranker(t).Rerank(context.Background(), "q", []string{"a", "b", "c"})
			require.Error(t, err, "the client reports the failure to its caller")
			var re *RankError
			assert.True(t, errors.As(err, &re), "every answer that is not a ranking is a RankError: %v", err)
			assert.Equal(t, tc.calls, s.calls,
				"a reply that arrived is issued once whatever is wrong with it; a 5xx is issued twice and no more")
			// What the ranking DOES with that refusal is the ranking's, and it is
			// pinned where the stage is: pkg/search, C.rerank — on any
			// refusal at all the caller's order is kept and the degrade is counted.
		})
	}
}

// TestCrossEncoder_AStatusIsAValue: the status a server answers is readable as a number,
// which is what lets the classifier tell a 503 from a 401. Until 2026-09-07 it was text.
func TestCrossEncoder_AStatusIsAValue(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_AStatusIsAValue")()
	for _, tc := range []struct {
		status int
		kind   HealthKind
	}{
		{http.StatusServiceUnavailable, HealthUnreachable},
		{http.StatusUnauthorized, HealthAuthFailed},
		{http.StatusNotFound, HealthModelNotFound},
		// A 400 is a verdict on the REQUEST — the endpoint answered and refused it —
		// and until 2026-09-07 it was "unreachable" like every non-SDK error (open.md CO).
		{http.StatusBadRequest, HealthMisconfigured},
	} {
		s := newRerankServer(t)
		s.status, s.body = tc.status, "refused"
		_, err := s.ranker(t).Rerank(context.Background(), "q", []string{"a"})
		require.Error(t, err)
		var re *RankError
		require.True(t, errors.As(err, &re))
		assert.Equal(t, tc.status, re.StatusCode)
		assert.Equal(t, tc.kind, classifyError(err).Kind, "status %d", tc.status)
	}
}

// TestCrossEncoder_UnreachableEndpointDegrades covers the case no test server can serve:
// nothing listening at all. The error names the host and not the whole address.
func TestCrossEncoder_UnreachableEndpointDegrades(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_UnreachableEndpointDegrades")()
	s := newRerankServer(t)
	url := s.URL + "/v1/rerank"
	s.Close() // now nothing is listening

	ce := crossEncoderAt(t, url, "")
	_, err := ce.Rerank(context.Background(), "q", []string{"a", "b"})
	require.Error(t, err)
	assert.Equal(t, HealthUnreachable, classifyError(err).Kind)
	assert.NotContains(t, err.Error(), "/v1/rerank", "the error repeated the address")
}

func TestCrossEncoder_EmptyPassagesIsNotACall(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_EmptyPassagesIsNotACall")()
	s := newRerankServer(t)
	got, err := s.ranker(t).Rerank(context.Background(), "q", nil)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Equal(t, 0, s.calls, "no passages is not a call")
}

// TestCrossEncoder_TheCeilingIsRequestTimeoutAndNamesItself: the bound on one pair is the
// operator's `request_timeout`, applied per request, named when it fires. Until
// 2026-09-07 it was a five-minute constant no configuration reached.
func TestCrossEncoder_TheCeilingIsRequestTimeoutAndNamesItself(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_TheCeilingIsRequestTimeoutAndNamesItself")()
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	t.Setenv(RerankKeyEnv, "")

	const ceiling = 100 * time.Millisecond
	ce := mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: srv.URL + "/v1/rerank", RequestTimeout: ceiling})
	started := time.Now()
	_, err := ce.Rerank(context.Background(), "q", []string{"a"})
	took := time.Since(started)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Contains(t, err.Error(), "request_timeout ceiling", "the ceiling did not name itself: %v", err)
	assert.Less(t, took, 10*ceiling, "the ceiling did not bound the request")
}

// drifting is a /v1/rerank endpoint that answers the SAME pair with a different score the
// second time it is asked — which is what a judge does when someone else's traffic joins
// the batch its evaluation is packed into (2026-08-11).
type driftingRerankServer struct {
	*httptest.Server
	calls int
	seen  map[string]int
}

func newDriftingRerankServer(t *testing.T) *driftingRerankServer {
	t.Helper()
	s := &driftingRerankServer{seen: map[string]int{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		doc := ""
		if docs, ok := body["documents"].([]any); ok && len(docs) == 1 {
			doc, _ = docs[0].(string)
		}
		s.seen[doc]++
		score := 1.0
		if s.seen[doc] > 1 {
			score = 1.08
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(fmt.Sprintf(`{"results":[{"index":0,"relevance_score":%g}]}`, score)))
	}))
	t.Cleanup(s.Close)
	return s
}

// TestCrossEncoder_VerifiesItsOwnReading pins the 2026-08-11 fix at the provider: the
// ranking is handed back only if the server reproduces one of its own scores.
func TestCrossEncoder_VerifiesItsOwnReading(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_VerifiesItsOwnReading")()
	s := newDriftingRerankServer(t)
	ce := crossEncoderAt(t, s.URL+"/v1/rerank", "")
	_, err := ce.Rerank(context.Background(), "q", []string{"a", "b", "c"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrJudgeNotReproducible),
		"a judge that scores one pair two ways is named, not averaged: %v", err)
	assert.Equal(t, 4, s.calls, "three pairs and the verification")
}

// The passage bound (librarian.rerank_input_tokens), the ROLE's: pinned through this
// provider because its one-pair form makes what was sent readable per passage.

// TestABoundPerRole_AnUnsetRerankBoundSendsThePassageWhole is the half that says nothing
// changed for anybody. Every deployment today has no such key, and a long passage must
// arrive at the endpoint entire.
func TestABoundPerRole_AnUnsetRerankBoundSendsThePassageWhole(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_AnUnsetRerankBoundSendsThePassageWhole")()
	s := newRerankServer(t)
	long := strings.Repeat("ordinary words to fill a passage out. ", 200)
	s.scores[long] = 0.5

	scores, err := s.ranker(t).Rerank(context.Background(), "q", []string{long})
	require.NoError(t, err)
	require.Len(t, scores, 1)

	sent := s.sent()
	require.NotEmpty(t, sent)
	for i, got := range sent {
		assert.Equal(t, long, got, "request %d did not carry the whole passage", i+1)
	}
}

// TestABoundPerRole_ARerankPassageIsCutToTheBound is where "N tokens sends at most N
// bytes" is asserted in the bytes rather than in prose: no request exceeds the bound; what
// was sent is a PREFIX of the passage; and the cut leaves whole runes.
func TestABoundPerRole_ARerankPassageIsCutToTheBound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_ARerankPassageIsCutToTheBound")()
	s := newRerankServer(t)
	long := strings.Repeat("日本語の文がここに続きます。", 200)
	const bound = 100
	require.Greater(t, len(long), bound)
	require.False(t, utf8.RuneStart(long[bound]),
		"this fixture must put the bound inside a rune, or it proves nothing about rune boundaries")

	t.Setenv(RerankKeyEnv, "")
	ce := mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: s.URL + "/v1/rerank", InputTokens: bound})
	_, err := ce.Rerank(context.Background(), "q", []string{long})
	require.NoError(t, err)

	sent := s.sent()
	require.NotEmpty(t, sent)
	for i, got := range sent {
		assert.LessOrEqual(t, len(got), bound,
			"request %d carried %d bytes against a bound of %d", i+1, len(got), bound)
		assert.True(t, strings.HasPrefix(long, got),
			"request %d did not carry a prefix of the passage", i+1)
	}

	// The rune property is asserted on what the CUT produced, not on what arrived:
	// encoding/json replaces an invalid byte with U+FFFD, so the wire cannot show a
	// mid-rune cut (found by breaking it, 2026-09-05).
	cut := boundPassage(long, bound)
	assert.True(t, utf8.ValidString(cut), "the cut left a partial rune")
	assert.LessOrEqual(t, len(cut), bound)
	assert.Greater(t, len(cut), bound-4, "the cut gave up more than one rune of room")
	assert.True(t, strings.HasPrefix(long, cut))
}

// TestABoundPerRole_APassageWithinTheBoundIsUntouched: the bound cuts what exceeds it and
// nothing else.
func TestABoundPerRole_APassageWithinTheBoundIsUntouched(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_APassageWithinTheBoundIsUntouched")()
	s := newRerankServer(t)
	short := "a passage well inside any bound"
	s.scores[short] = 0.25

	t.Setenv(RerankKeyEnv, "")
	ce := mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: s.URL + "/v1/rerank", InputTokens: 4096})
	scores, err := ce.Rerank(context.Background(), "q", []string{short})
	require.NoError(t, err)
	require.Len(t, scores, 1)
	assert.Equal(t, 0.25, scores[0],
		"the score came back 0, which is what the server answers for text it does not recognise")
	for i, got := range s.sent() {
		assert.Equal(t, short, got, "request %d altered a passage that already fitted", i+1)
	}
}

// TestABoundPerRole_TheVerificationReReadsWhatWasSent guards the one place bounding could
// break something real: the re-read compares on exact bits, so re-reading the WHOLE
// passage after having sent a bounded one would report ErrJudgeNotReproducible on a
// server that is behaving perfectly.
func TestABoundPerRole_TheVerificationReReadsWhatWasSent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_TheVerificationReReadsWhatWasSent")()
	s := newRerankServer(t)
	long := strings.Repeat("alpha beta gamma delta ", 100)
	const bound = 64
	s.scores[long[:bound]] = 0.75
	s.scores[long] = 0.11 // a DIFFERENT score for the whole passage

	t.Setenv(RerankKeyEnv, "")
	ce := mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: s.URL + "/v1/rerank", InputTokens: bound})
	scores, err := ce.Rerank(context.Background(), "q", []string{long})
	require.NoError(t, err, "the verification re-read a pair that was never sent")
	require.Len(t, scores, 1)
	assert.Equal(t, 0.75, scores[0])
}
