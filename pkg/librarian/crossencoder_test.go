package librarian

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The two properties that the rest of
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
type rerankServer struct {
	*httptest.Server
	status  int
	body    string
	scores  []float64
	calls   int
	gotBody map[string]any
}

func newRerankServer(t *testing.T) *rerankServer {
	t.Helper()
	s := &rerankServer{status: http.StatusOK}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.calls++
		s.gotBody = map[string]any{}
		_ = json.NewDecoder(r.Body).Decode(&s.gotBody)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(s.status)
		if s.body != "" {
			_, _ = w.Write([]byte(s.body))
			return
		}
		type res struct {
			Index int     `json:"index"`
			Score float64 `json:"relevance_score"`
		}
		out := struct {
			Results []res `json:"results"`
		}{}
		for i, v := range s.scores {
			out.Results = append(out.Results, res{Index: i, Score: v})
		}
		_ = json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(s.Close)
	return s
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
	// Deliberately not sorted, and deliberately not the input order.
	s.scores = []float64{-3, 9, 1}
	got, err := s.encoder().Rerank(context.Background(), "q", []string{"a", "b", "c"})
	require.NoError(t, err)
	assert.Equal(t, []float64{-3, 9, 1}, got, "score i belongs to passage i, whatever order the server replies in")
	assert.Equal(t, "q", s.gotBody["query"])
	_, hasModel := s.gotBody["model"]
	assert.False(t, hasModel, "an unset model is omitted, not sent empty")
}

func TestCrossEncoder_ModelIsSentOnlyWhenConfigured(t *testing.T) {
	s := newRerankServer(t)
	s.scores = []float64{1}
	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "bge-reranker-v2-m3")
	_, err := ce.Rerank(context.Background(), "q", []string{"a"})
	require.NoError(t, err)
	assert.Equal(t, "bge-reranker-v2-m3", s.gotBody["model"])
}

func TestCrossEncoder_PutsTheBestFirst(t *testing.T) {
	s := newRerankServer(t)
	s.scores = []float64{-8, -1, -9, 4, -7}
	rr := ceReranker(s.encoder())
	in := rrHits(5)
	out := rr.order(context.Background(), "q", in, nil)

	assert.Equal(t, []string{"doc-03.md", "doc-01.md"}, paths(out)[:2], "highest score first")
	assert.Len(t, out, 5, "nothing is dropped")
	calls, degraded := rr.stat()
	assert.Equal(t, 1, calls)
	assert.Equal(t, 0, degraded)
}

// TestCrossEncoder_EqualScoresKeepTheRetrievalOrder: a backend that cannot discriminate
// must reproduce the ranking it was given rather than an arbitrary permutation of it.
func TestCrossEncoder_EqualScoresKeepTheRetrievalOrder(t *testing.T) {
	s := newRerankServer(t)
	s.scores = []float64{2, 2, 2, 2}
	rr := ceReranker(s.encoder())
	in := rrHits(4)
	assert.Equal(t, paths(in), paths(rr.order(context.Background(), "q", in, nil)))
}

// TestCrossEncoder_EveryFailureDegradesRatherThanFails pins that a failing endpoint
// degrades the query rather than failing it. Each case is a distinct way a real endpoint
// goes wrong, and every one of them must cost the query its reranking and nothing else.
func TestCrossEncoder_EveryFailureDegradesRatherThanFails(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*rerankServer)
	}{
		{"non-200", func(s *rerankServer) { s.status = http.StatusInternalServerError; s.body = "boom" }},
		{"unparseable body", func(s *rerankServer) { s.body = "not json" }},
		{"backend error field", func(s *rerankServer) { s.body = `{"error":{"message":"model not loaded"}}` }},
		{"too few scores", func(s *rerankServer) { s.scores = []float64{1, 2} }},
		{"index out of range", func(s *rerankServer) {
			s.body = `{"results":[{"index":0,"relevance_score":1},{"index":1,"relevance_score":1},{"index":99,"relevance_score":9}]}`
		}},
		{"the same index twice", func(s *rerankServer) {
			s.body = `{"results":[{"index":0,"relevance_score":1},{"index":0,"relevance_score":2},{"index":2,"relevance_score":3}]}`
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := newRerankServer(t)
			s.scores = []float64{1, 2, 3}
			tc.setup(s)

			_, err := s.encoder().Rerank(context.Background(), "q", []string{"a", "b", "c"})
			require.Error(t, err, "the client reports the failure to its caller")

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
	s.scores = []float64{1, 5, 2}
	rr := ceReranker(s.encoder())
	first := paths(rr.order(context.Background(), "same", rrHits(3), nil))
	second := paths(rr.order(context.Background(), "same", rrHits(3), nil))
	assert.Equal(t, first, second)
	assert.Equal(t, 1, s.calls, "one HTTP call for two identical queries")
	calls, _ := rr.stat()
	assert.Equal(t, 1, calls)
}
