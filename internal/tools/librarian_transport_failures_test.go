package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The five ways a backend fails that a REAL server has been supplying by
// accident.
//
// The live gates call a real ollama, and a real ollama sometimes answers slowly,
// sometimes not at all, and sometimes drops a connection mid-response. None of
// those is ASKED FOR by any test, and no run records whether one occurred — so
// the coverage is real but accidental, and it is attached to the one thing the
// suite cannot schedule. If the live path is ever separated from the default run,
// that accidental coverage leaves with it and nothing notices.
//
// These tests ask for it. The stand-in is an OpenAI-compatible HTTP server whose
// failure mode is chosen per case, and the client above it is the PRODUCTION one
// — llm.NewClient, the real openai-go SDK, the real transport. That level is
// deliberate: every one of these five failures is a TRANSPORT failure, and a
// stand-in at the llm.Client interface would fabricate the error value instead of
// producing it, which would test this file's idea of what a dropped connection
// looks like rather than what one is. The SDK's own retry policy and its
// context handling are part of the subject here, and only a real socket exercises
// them.
//
// What each case pins is the CALLER-FACING classification: the `kind` and
// `retryable` fields of AskTheLibrarianOutput, which is what a calling agent
// branches on. See internal/tools/librarian.go (`AskTheLibrarianOutput`,
// `retryableKind`) and pkg/librarian/llm/health.go (`ClassifyError`).

// standIn is an OpenAI-compatible backend that fails in a chosen way. It is not a
// mock of the SDK: it is a socket the SDK really talks to.
type standIn struct {
	srv   *httptest.Server
	delay time.Duration

	mu      sync.Mutex
	calls   int
	timeout []string // the X-Stainless-Timeout header of each request, "" when absent
}

// newStandIn starts a backend in the given mode.
//
//	"answer" — a well-formed final answer, after delay
//	"hang"   — never answers; blocks until the client gives up
//	"cut"    — 200 OK, half a JSON body, then the connection dies mid-response
func newStandIn(t *testing.T, mode string, delay time.Duration) *standIn {
	t.Helper()
	s := &standIn{delay: delay}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		s.calls++
		s.timeout = append(s.timeout, r.Header.Get("X-Stainless-Timeout"))
		s.mu.Unlock()

		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		// Drain the request before doing anything else. This is what a real backend
		// does, and it is also what arms the server's own disconnect detection:
		// net/http only starts the background read that cancels r.Context() once the
		// request body has been consumed. A stand-in that ignores the body never
		// learns that its client gave up, which makes "the client hung up" untestable
		// in exactly the tests that are about the client hanging up.
		_, _ = io.Copy(io.Discard, r.Body)

		switch mode {
		case "hang":
			// The request is accepted and then nothing comes back. The only thing
			// that ends this is the client's own context.
			<-r.Context().Done()
			return
		case "cut":
			// A response begins, and the connection dies partway through the body.
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":"chatcmpl-cut","object":"chat.completion",` +
				`"model":"stand-in","choices":[{"index":0,"message":{"role":"assis`))
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
			// ErrAbortHandler closes the connection without a trailer, which is what
			// a killed backend looks like from the client side.
			panic(http.ErrAbortHandler)
		default:
			if s.delay > 0 {
				select {
				case <-time.After(s.delay):
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-ok", "object": "chat.completion", "model": "stand-in",
				"choices": []any{map[string]any{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{"role": "assistant", "content": "the answer is 42"},
				}},
			})
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *standIn) baseURL() string { return s.srv.URL + "/v1" }

func (s *standIn) seen() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, append([]string(nil), s.timeout...)
}

// askAgainst wires the PRODUCTION handler over a real project and asks one
// question through it, returning exactly what an MCP caller would receive.
func askAgainst(t *testing.T, ctx context.Context, baseURL string) (AskTheLibrarianOutput, bool) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "stand-in-placeholder")

	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("default", "transport"))
	_, err = s.WriteFileVersioned("default", "transport", "doc.md", "# Doc\n\nthe answer is 42\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(10*time.Second), "WAL drain")

	client, err := llm.NewClient(llm.LLMConfig{Provider: "openai", BaseURL: baseURL, Model: "stand-in"})
	require.NoError(t, err)

	h := AskTheLibrarianHandler(s, librarian.New(client, 4), nil)
	res, out, err := h(ctx, nil, AskTheLibrarianInput{
		Namespace: "default", ProjectName: "transport", Question: "What is the answer?",
	})
	require.NoError(t, err, "the handler returns its failures in the result, never as a Go error")
	// A SUCCESS returns a nil *mcp.CallToolResult and lets the SDK synthesise one
	// from the structured output; only a failure builds a result explicitly, with
	// IsError set. So "nil result" is itself the success signal.
	//
	// What the caller actually got is LOGGED, not just asserted on. The point of
	// these tests is to record what the code does with each failure, and an
	// assertion states only what someone expected; the log states what happened, so
	// a run of `-run TestTransport_ -v` is the record.
	t.Logf("caller sees: kind=%q retryable=%v detail=%q answer=%q",
		out.Kind, out.Retryable, out.Detail, out.Answer)
	return out, res != nil && res.IsError
}

// --- 1. The backend answers slowly, on either side of the caller's deadline ----

// TestTransport_SlowAnswerInsideTheDeadline: a backend that is merely slow is not
// a failure. Nothing shortens the caller's deadline on its behalf.
func TestTransport_SlowAnswerInsideTheDeadline(t *testing.T) {
	b := newStandIn(t, "answer", 150*time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out, isErr := askAgainst(t, ctx, b.baseURL())
	assert.False(t, isErr, "a slow but complete answer is a success: kind=%q detail=%q", out.Kind, out.Detail)
	assert.Empty(t, out.Kind, "a success carries no failure classification")
	assert.False(t, out.Retryable)
	assert.Contains(t, out.Answer, "42")
}

// TestTransport_SlowAnswerPastTheDeadline: the same backend, the same delay, a
// deadline shorter than it. The deadline is the CALLER's — see
// TestTransport_NothingBoundsAGenerationExceptItsCaller for what that means.
func TestTransport_SlowAnswerPastTheDeadline(t *testing.T) {
	b := newStandIn(t, "answer", 2*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	out, isErr := askAgainst(t, ctx, b.baseURL())
	elapsed := time.Since(start)

	assert.True(t, isErr, "a deadline that expired mid-generation is a failure")
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind,
		"a context deadline reaches ClassifyError with no HTTP status, so it lands on the "+
			"transport fallthrough (pkg/librarian/llm/health.go, `classifyError`)")
	assert.True(t, out.Retryable, "unreachable is the retryable kind")
	assert.Contains(t, out.Detail, "context deadline exceeded",
		"the detail must say the deadline expired, not merely that something failed")
	assert.Less(t, elapsed, 1500*time.Millisecond, "the call must end at the deadline, not at the backend's leisure")
}

// --- 2. The backend does not answer at all -----------------------------------

// TestTransport_NoAnswerUntilTheDeadline: the request is accepted and nothing
// ever comes back. Indistinguishable, to the caller, from the slow case above —
// and that is the point: the classification is the same, so an agent's branch is
// the same.
func TestTransport_NoAnswerUntilTheDeadline(t *testing.T) {
	b := newStandIn(t, "hang", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	out, isErr := askAgainst(t, ctx, b.baseURL())
	assert.True(t, isErr)
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind)
	assert.True(t, out.Retryable)
	assert.Contains(t, out.Detail, "context deadline exceeded")

	calls, _ := b.seen()
	assert.Equal(t, 1, calls,
		"a hang must not be retried into a storm: the SDK returns ctx.Err() as soon as the "+
			"context is done (requestconfig.go, the `res, err = handler(req)` guard) rather "+
			"than treating the absent response as a retryable connection error")
}

// --- 3. The stream is cut mid-response ---------------------------------------

// TestTransport_StreamCutMidResponse: 200 OK, half a body, then the socket dies.
// The backend said it was answering and then stopped, which is what a killed or
// OOM-ed model server looks like.
func TestTransport_StreamCutMidResponse(t *testing.T) {
	b := newStandIn(t, "cut", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out, isErr := askAgainst(t, ctx, b.baseURL())
	assert.True(t, isErr, "a truncated response is not an answer")
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind,
		"a body that ends early produces a decode/transport error carrying no HTTP status, "+
			"even though the STATUS LINE was 200")
	assert.True(t, out.Retryable)
	assert.NotEmpty(t, out.Detail, "a non-ready kind always carries a detail")
	assert.NotContains(t, out.Answer, "42", "half a body must never be salvaged into an answer")
}

// --- 4. The connection is refused outright -----------------------------------

// TestTransport_ConnectionRefused: nothing is listening. This is what a stopped
// ollama looks like, and it is the one case the suite has an existing offline
// test for — but that test hands ClassifyError a hand-written string
// ("dial tcp …: connect: connection refused", see
// `TestClassifyError_DerivesFromWrappedError_NoSDK`). This one produces the error
// from a real closed port, so it also pins what the SDK does on the way: it
// RETRIES.
func TestTransport_ConnectionRefused(t *testing.T) {
	// Bind and release, so the port is real and certainly closed.
	l, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	dead := fmt.Sprintf("http://%s/v1", l.Addr().String())
	require.NoError(t, l.Close())

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	start := time.Now()
	out, isErr := askAgainst(t, ctx, dead)
	elapsed := time.Since(start)

	assert.True(t, isErr)
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind, "a refused dial is the transient kind")
	assert.True(t, out.Retryable, "an agent should retry a backend that is merely down")
	assert.NotEmpty(t, out.Detail)

	// The SDK's default is MaxRetries: 2 — three attempts, with ~0.5s and ~1s of
	// backoff between them (requestconfig.go, `retryDelay`). Shoka sets no retry
	// policy of its own, so this is the policy in force. It is pinned here because
	// it is the difference between ask_the_librarian failing fast against a dead
	// backend and taking well over a second to say so, and because a future
	// option.WithMaxRetries would silently change it.
	assert.Greater(t, elapsed, 900*time.Millisecond,
		"three attempts with backoff take about 1.1-1.5s; a sub-second failure would mean "+
			"the retry policy changed")
}

// --- 5. The backend answers, past the caller's cancellation ------------------

// TestTransport_AnswerArrivesPastTheCallersCancellation is the finding of this
// group.
//
// A caller that CANCELLED — an agent that gave up, an MCP client that
// disconnected, a UI whose user navigated away — is told `retryable: true`,
// exactly as if the backend were down. Nothing distinguishes context.Canceled
// from context.DeadlineExceeded or from a refused dial: all three arrive at
// ClassifyError with no HTTP status and take the same fallthrough to
// HealthUnreachable (pkg/librarian/llm/health.go, `classifyError`), and
// `retryableKind` then reports the transient kind as retryable.
//
// For a deadline that is arguably right — the work may well succeed with more
// time. For a cancellation it is a statement about the backend that the evidence
// does not support: the backend was never shown to be unhealthy, and the party
// being advised to retry is the one that just decided to stop. It also reaches
// the health card: backendErrResult calls ReportCallHealth with this result, so a
// cancelled call marks a perfectly healthy backend `unreachable`.
//
// This test PINS the behaviour rather than correcting it — the directive that
// asked for it does not change behaviour. It fails if the classification changes,
// which is what makes the finding visible to whoever changes it.
func TestTransport_AnswerArrivesPastTheCallersCancellation(t *testing.T) {
	b := newStandIn(t, "answer", 2*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(150 * time.Millisecond)
		cancel()
	}()
	defer cancel()

	out, isErr := askAgainst(t, ctx, b.baseURL())

	assert.True(t, isErr)
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind,
		"FINDING: a caller's own cancellation is reported as an unhealthy BACKEND")
	assert.True(t, out.Retryable,
		"FINDING: the caller that just gave up is advised to retry, on evidence that says "+
			"nothing about the backend")
	assert.Contains(t, out.Detail, "context canceled",
		"the detail is the one place the true cause survives; the kind has already lost it")
}

// --- What bounds a generation -------------------------------------------------

// TestTransport_NothingBoundsAGenerationExceptItsCaller records where the
// deadline on a generation comes from, because the answer is "from the caller,
// and from nowhere else".
//
// Shoka sets no deadline on the tool-call loop: AskTheLibrarianHandler passes its
// caller's ctx through untouched (internal/tools/librarian.go,
// `AskTheLibrarianHandler`), pkg/librarian's loop adds none, and llm.NewClient
// builds the SDK client with no option.WithRequestTimeout — so the SDK's
// RequestTimeout stays zero and it strips the X-Stainless-Timeout header it would
// otherwise send.
//
// That is a deliberate NON-fix: the directive naming it asks for the finding, not
// a timeout. Note what makes it a finding rather than an observation — the
// auxiliary model calls on the same path DO bound themselves: the cross-encoder
// reranker uses 5 minutes (pkg/librarian/crossencoder.go, `crossEncoderTimeout`)
// and window derivation 3 seconds (pkg/librarian/llm/window.go,
// `windowHTTPTimeout`). The one request with no bound of its own is the
// generation, which is also the longest.
func TestTransport_NothingBoundsAGenerationExceptItsCaller(t *testing.T) {
	b := newStandIn(t, "answer", 400*time.Millisecond)

	// A caller with NO deadline is not cut off by anything on Shoka's side.
	out, isErr := askAgainst(t, context.Background(), b.baseURL())
	require.False(t, isErr, "kind=%q detail=%q", out.Kind, out.Detail)
	assert.Contains(t, out.Answer, "42")

	_, timeouts := b.seen()
	require.NotEmpty(t, timeouts)
	for i, v := range timeouts {
		assert.Equal(t, "", v,
			"request %d carried X-Stainless-Timeout=%q; the SDK sends that header only when a "+
				"per-request timeout is configured, so its absence is the SDK stating that "+
				"nothing bounds this call but the context", i, v)
	}
}
