package librarian

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two properties §1.2 of the 2026-08-07 directive asks for, and which the rest of
// this file exists to pin:
//
//   - ABSENT MEANS ABSENT. With nothing configured the librarian must behave exactly as
//     it did before a rerank endpoint was a thing it could have.
//   - CONFIGURED-BUT-BROKEN MEANS DEGRADED, NOT FAILED. A rerank endpoint that stops
//     answering must cost the query its reranking and nothing else, and the trace must
//     say so — otherwise a silently-dead endpoint is indistinguishable from one that was
//     never configured, which is the difference between "working as designed" and
//     "quietly worse since Tuesday".

// rerankServer is a /v1/rerank endpoint whose reply is whatever the test says.
//
// The client sends ONE pair per request, so the server answers each request with the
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
}

func newRerankServer(t *testing.T) *rerankServer {
	t.Helper()
	s := &rerankServer{status: http.StatusOK, scores: map[string]float64{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.gotBody = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&s.gotBody)
		s.bodies = append(s.bodies, s.gotBody)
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

// score registers the scores the server serves, in the order of the passages a test will
// send — rrHits(n) produces passages whose text is the snippet "body N".
func (s *rerankServer) score(vals ...float64) {
	for i, v := range vals {
		s.scores[fmt.Sprintf("body %d", i)] = v
	}
}

func (s *rerankServer) encoder() CrossEncoder {
	return NewHTTPCrossEncoder(s.URL+"/v1/rerank", "")
}

func ceReranker(ce CrossEncoder) *reranker {
	return newCrossEncoderReranker(ce, "is the handler selectable per order?", slog.New(slog.DiscardHandler))
}

func TestCrossEncoder_AbsentIsNil(t *testing.T) {
	assert.Nil(t, NewHTTPCrossEncoder("", ""), "an empty address is not a client")
	assert.Nil(t, NewHTTPCrossEncoder("   ", "model"), "whitespace is not an address either")
	assert.NotNil(t, NewHTTPCrossEncoder("http://example.invalid/v1/rerank", ""))
}

// TestCrossEncoder_AbsentLeavesTheLibrarianUnchanged: the default librarian must not
// acquire a reranker merely because the capability now exists.
func TestCrossEncoder_AbsentLeavesTheLibrarianUnchanged(t *testing.T) {
	l := New(&rerankClient{reply: "1"}, 4)
	assert.False(t, l.RerankEnabled(), "reranking stays off with nothing configured")
	assert.Nil(t, l.currentCrossEncoder())

	l.SetCrossEncoder(NewHTTPCrossEncoder("", ""))
	assert.False(t, l.RerankEnabled(), "an empty address must not switch reranking on")
	assert.Nil(t, l.currentCrossEncoder())
}

// TestCrossEncoder_ConfiguringOneTurnsRerankingOn: configuring the endpoint IS the act of
// asking for reranking. A second flag that had to agree with the first would be a way to
// get a configured endpoint that never runs.
func TestCrossEncoder_ConfiguringOneTurnsRerankingOn(t *testing.T) {
	l := New(&rerankClient{}, 4)
	l.SetCrossEncoder(NewHTTPCrossEncoder("http://example.invalid/v1/rerank", ""))
	assert.True(t, l.RerankEnabled())

	l.SetCrossEncoder(nil)
	assert.False(t, l.RerankEnabled(), "removing it restores the previous state exactly")
}

func TestCrossEncoder_ScoresAreReturnedInPassageOrder(t *testing.T) {
	s := newRerankServer(t)
	// Deliberately not sorted, and deliberately not alphabetical.
	s.scores = map[string]float64{"a": -3, "b": 9, "c": 1}
	got, err := s.encoder().Rerank(context.Background(), "q", []string{"a", "b", "c"})
	require.NoError(t, err)
	assert.Equal(t, []float64{-3, 9, 1}, got, "score i belongs to passage i")
	assert.Equal(t, "q", s.gotBody["query"])
	_, hasModel := s.gotBody["model"]
	assert.False(t, hasModel, "an unset model is omitted, not sent empty")
}

// TestCrossEncoder_OnePairPerRequest is the 2026-08-10 directive's fix, pinned at the
// request level: N passages are N requests, each carrying exactly one document. The
// batch dimension is what made the endpoint's scores position-dependent (d09e40b), so a
// request that carries two documents is the regression this test exists to catch.
func TestCrossEncoder_OnePairPerRequest(t *testing.T) {
	s := newRerankServer(t)
	_, err := s.encoder().Rerank(context.Background(), "q", []string{"a", "b", "c"})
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
// else is being scored, in what order, or how much of it. The score for a pair is then a
// function of the pair by construction — the server never learns a position to vary by.
func TestCrossEncoder_RequestForAPassageIsIndependentOfItsCompany(t *testing.T) {
	requestFor := func(passages []string, at int) map[string]any {
		s := newRerankServer(t)
		_, err := s.encoder().Rerank(context.Background(), "q", passages)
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
	s := newRerankServer(t)
	s.scores = map[string]float64{"a": 1}
	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "bge-reranker-v2-m3")
	_, err := ce.Rerank(context.Background(), "q", []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, "bge-reranker-v2-m3", s.gotBody["model"])
}

func TestCrossEncoder_PutsTheBestFirst(t *testing.T) {
	s := newRerankServer(t)
	s.score(-8, -1, -9, 4, -7)
	rr := ceReranker(s.encoder())
	in := rrHits(5)
	out := rr.order(context.Background(), "q", in, nil)

	assert.Equal(t, []string{"doc-03.md", "doc-01.md"}, paths(out)[:2], "highest score first")
	assert.Len(t, out, 5, "nothing is dropped")
	calls, degraded := rr.stat()
	assert.Equal(t, 1, calls)
	assert.Equal(t, 0, degraded)
	assert.Equal(t, 6, s.calls, "one rerank attempt is one request per candidate plus the verification")
}

// TestCrossEncoder_EqualScoresKeepTheRetrievalOrder: a backend that cannot discriminate
// must reproduce the ranking it was given rather than an arbitrary permutation of it.
func TestCrossEncoder_EqualScoresKeepTheRetrievalOrder(t *testing.T) {
	s := newRerankServer(t)
	rr := ceReranker(s.encoder()) // every passage scores the server's default 0
	in := rrHits(4)
	assert.Equal(t, paths(in), paths(rr.order(context.Background(), "q", in, nil)))
}

// TestCrossEncoder_EveryFailureDegradesRatherThanFails is the §1.2 property. Each case is
// a distinct way a real endpoint goes wrong, and every one of them must cost the query its
// reranking and nothing else.
func TestCrossEncoder_EveryFailureDegradesRatherThanFails(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*rerankServer)
	}{
		{"non-200", func(s *rerankServer) { s.status = http.StatusInternalServerError; s.body = "boom" }},
		{"unparseable body", func(s *rerankServer) { s.body = "not json" }},
		{"backend error field", func(s *rerankServer) { s.body = `{"error":{"message":"model not loaded"}}` }},
		{"no score for the pair", func(s *rerankServer) { s.body = `{"results":[]}` }},
		{"two scores for one pair", func(s *rerankServer) {
			s.body = `{"results":[{"index":0,"relevance_score":1},{"index":1,"relevance_score":2}]}`
		}},
		{"index out of range", func(s *rerankServer) {
			s.body = `{"results":[{"index":3,"relevance_score":9}]}`
		}},
		// The per-pair loop's own failure shape: two pairs answer and the third does
		// not. The candidate must keep the caller's existing order — the two real
		// scores must not become a partial ranking.
		{"failure on the LAST pair only", func(s *rerankServer) {
			s.failFrom = 3
			s.status = http.StatusInternalServerError
			s.body = "boom"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newRerankServer(t)
			tc.setup(s)

			_, err := s.encoder().Rerank(context.Background(), "q", []string{"a", "b", "c"})
			require.Error(t, err, "the client reports the failure to its caller")

			s.calls, s.bodies = 0, nil
			rr := ceReranker(s.encoder())
			in := rrHits(3)
			out := rr.order(context.Background(), "q", in, nil)
			assert.Equal(t, paths(in), paths(out), "the query keeps the ranking it already had")
			assert.Len(t, out, 3, "a broken reranker must never empty a result set")

			calls, degraded := rr.stat()
			assert.Equal(t, 1, calls)
			assert.Equal(t, 1, degraded, "and the degrade is counted, so the trace can show it")
		})
	}
}

// TestCrossEncoder_UnreachableEndpointDegrades covers the case no test server can serve:
// nothing listening at all.
func TestCrossEncoder_UnreachableEndpointDegrades(t *testing.T) {
	s := newRerankServer(t)
	url := s.URL + "/v1/rerank"
	s.Close() // now nothing is listening

	ce := NewHTTPCrossEncoder(url, "")
	_, err := ce.Rerank(context.Background(), "q", []string{"a", "b"})
	require.Error(t, err)

	rr := ceReranker(ce)
	in := rrHits(3)
	assert.Equal(t, paths(in), paths(rr.order(context.Background(), "q", in, nil)))
	_, degraded := rr.stat()
	assert.Equal(t, 1, degraded)
}

func TestCrossEncoder_NilClientAndEmptyPassages(t *testing.T) {
	var c *HTTPCrossEncoder
	_, err := c.Rerank(context.Background(), "q", []string{"a"})
	assert.True(t, errors.Is(err, ErrNoCrossEncoder))
	assert.Equal(t, "", c.Endpoint())

	s := newRerankServer(t)
	got, err := s.encoder().Rerank(context.Background(), "q", nil)
	require.NoError(t, err)
	assert.Nil(t, got)
	assert.Equal(t, 0, s.calls, "no passages is not a call")
}

// TestCrossEncoder_CachedQueryIsNotPaidForTwice: the loop re-issues the same query several
// times in one run, and the cross-encoder path must inherit that saving rather than
// quietly reintroduce the cost the chat-model path already avoids.
func TestCrossEncoder_CachedQueryIsNotPaidForTwice(t *testing.T) {
	s := newRerankServer(t)
	s.score(1, 5, 2)
	rr := ceReranker(s.encoder())
	first := paths(rr.order(context.Background(), "same", rrHits(3), nil))
	second := paths(rr.order(context.Background(), "same", rrHits(3), nil))
	assert.Equal(t, first, second)
	assert.Equal(t, 4, s.calls,
		"one request per candidate plus the verification for the first query, none for its repeat")
	calls, _ := rr.stat()
	assert.Equal(t, 1, calls)
}

// drifting is a /v1/rerank endpoint that answers the SAME pair with a different score the
// second time it is asked — which is what a judge does when someone else's traffic joins
// the batch its evaluation is packed into (2026-08-11: measured up to 0.08 in logit space
// on a four-slot server with a competing client).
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
		// First reading of a pair: 1.0. Every later reading of the SAME pair: 1.08.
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

// TestCrossEncoder_VerifiesItsOwnReading pins the 2026-08-11 fix at the client level: the
// ranking is handed back only if the judge reproduces one of its own scores. It is the
// only property a client CAN hold — the batching a score depends on belongs to the server
// — so it is stated as an error the caller can branch on rather than as a silent number.
func TestCrossEncoder_VerifiesItsOwnReading(t *testing.T) {
	s := newDriftingRerankServer(t)
	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "")
	_, err := ce.Rerank(context.Background(), "q", []string{"a", "b", "c"})
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrJudgeNotReproducible),
		"a judge that scores one pair two ways is named, not averaged: %v", err)
	assert.Equal(t, 4, s.calls, "three pairs and the verification")
}

// TestCrossEncoder_UnreproducibleJudgeKeepsTheRetrievalOrder is the same fix at the
// reranker level, and it is §2.3 of the directive: a reading the judge would not repeat
// is not turned into an ordering. The caller keeps what it had and the degrade is
// counted, exactly as for an endpoint that stopped answering.
func TestCrossEncoder_UnreproducibleJudgeKeepsTheRetrievalOrder(t *testing.T) {
	s := newDriftingRerankServer(t)
	rr := ceReranker(NewHTTPCrossEncoder(s.URL+"/v1/rerank", ""))
	in := rrHits(3)
	out := rr.order(context.Background(), "q", in, nil)
	assert.Equal(t, paths(in), paths(out), "the query keeps the ranking it already had")
	assert.Len(t, out, 3, "and never loses a candidate")
	calls, degraded := rr.stat()
	assert.Equal(t, 1, calls)
	assert.Equal(t, 1, degraded, "the trace shows the judge was asked and not used")
}

// TestCrossEncoder_ReproducibleJudgeIsUsed is the other side: when the judge repeats its
// reading, nothing about the ordering changes — the verification costs one request and
// no behaviour.
func TestCrossEncoder_ReproducibleJudgeIsUsed(t *testing.T) {
	s := newRerankServer(t)
	s.score(1, 5, 2)
	rr := ceReranker(s.encoder())
	in := rrHits(3)
	out := rr.order(context.Background(), "q", in, nil)
	assert.Equal(t, []string{"doc-01.md", "doc-02.md", "doc-00.md"}, paths(out),
		"the best-scored candidate is first")
	_, degraded := rr.stat()
	assert.Equal(t, 0, degraded)
}
