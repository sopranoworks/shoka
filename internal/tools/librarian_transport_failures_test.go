package tools

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// This file is ABOUT waiting, so most of its numbers are the subject and not bounds on it.
//
// NOT CEILINGS — the stand-in's own `delay` (the field, and the `d` parameter of
// deadlineAfterArrival), the 150ms sleeps, and the sub-second `context.WithTimeout` that a
// test hands the transport. Each is a stated slowness or a stated caller deadline, and what
// the test establishes is what the transport does when they meet. Changing any of them
// changes what is being asserted.
//
// DERIVED — the ten- and thirty-second `context.WithTimeout` in the tests whose subject is
// NOT the deadline. Those bound a loopback HTTP round trip, or a connect that is refused
// immediately; the slowest HTTP round trip ever measured against a live Shoka server on this
// machine is 35.363ms (2026-09-11, 51 trips), so ten seconds is 283 times it and thirty is
// 848 times it. They are HANG bounds and have never fired in a recorded run.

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
	"github.com/sopranoworks/shoka/pkg/testspan"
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

	// arrived is closed once the FIRST request has been read in full by the handler —
	// the moment a backend has the request and the moment "it never answers" starts.
	// A test whose subject is the client's deadline against a hang derives its
	// deadline from this (deadlineAfterArrival), so the deadline cannot fire before the
	// request has been sent at all.
	arrived     chan struct{}
	arrivedOnce sync.Once
}

// newStandIn starts a backend in the given mode.
//
//	"answer" — a well-formed final answer, after delay
//	"hang"   — never answers; blocks until the client gives up
//	"cut"    — 200 OK, half a JSON body, then the connection dies mid-response
//	"two"    — a tool call first, then a final answer: TWO round-trips, each
//	           delayed, so a per-REQUEST ceiling and a per-ASK one behave
//	           differently and a test can tell which is in force
func newStandIn(t *testing.T, mode string, delay time.Duration) *standIn {
	t.Helper()
	return newStandInWith(t, mode, delay, 0)
}

// slowAccept is a listener that hands each accepted connection over only after a
// delay — a server that is slow to take a connection at all, which is what the path
// from "the client sent" to "the handler runs" looks like under load.
type slowAccept struct {
	net.Listener
	delay time.Duration
}

func (l *slowAccept) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil && l.delay > 0 {
		time.Sleep(l.delay)
	}
	return c, err
}

// newStandInWith is newStandIn with a delay before each connection is accepted.
func newStandInWith(t *testing.T, mode string, delay, acceptDelay time.Duration) *standIn {
	t.Helper()
	s := &standIn{delay: delay, arrived: make(chan struct{})}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		s.arrivedOnce.Do(func() { close(s.arrived) })

		switch mode {
		case "two":
			// Round-trip 1 asks for a tool; round-trip 2 answers. Each waits `delay`,
			// so the ASK takes at least 2*delay while no single REQUEST takes more
			// than delay.
			if s.delay > 0 {
				select {
				case <-time.After(s.delay):
				case <-r.Context().Done():
					return
				}
			}
			w.Header().Set("Content-Type", "application/json")
			s.mu.Lock()
			first := s.calls == 1
			s.mu.Unlock()
			if first {
				_, _ = w.Write([]byte(`{"id":"chatcmpl-tool","object":"chat.completion","model":"stand-in",` +
					`"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant",` +
					`"content":null,"tool_calls":[{"id":"c1","type":"function","function":` +
					`{"name":"list","arguments":"{\"dir\":\".\"}"}}]}}]}`))
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-ok2", "object": "chat.completion", "model": "stand-in",
				"choices": []any{map[string]any{
					"index": 0, "finish_reason": "stop",
					"message": map[string]any{"role": "assistant", "content": "the answer is 42"},
				}},
			})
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
	if acceptDelay > 0 {
		s.srv.Listener = &slowAccept{Listener: s.srv.Listener, delay: acceptDelay}
	}
	s.srv.Start()
	t.Cleanup(s.srv.Close)
	return s
}

func (s *standIn) baseURL() string { return s.srv.URL + "/v1" }

func (s *standIn) seen() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls, append([]string(nil), s.timeout...)
}

// askOpts are the two things a case may vary about the wiring under test: the
// ceiling the DEPLOYMENT puts on one round-trip (internal/config,
// `librarian.request_timeout`, carried on llm.LLMConfig.RequestTimeout) and the
// health card the handler reports to.
//
// Both default to the zero value, which is the offline default: no ceiling of the
// client's own, and no card. A case that cares sets one.
type askOpts struct {
	requestTimeout time.Duration
	health         CallHealthReporter
	maxSteps       int
}

// askAgainst wires the PRODUCTION handler over a real project and asks one
// question through it, returning exactly what an MCP caller would receive.
// arrivalDeadline is a context whose deadline is a fixed interval after the stand-in has
// RECEIVED the request, rather than after the context was made. It reports
// context.DeadlineExceeded when that interval ends, as a WithTimeout context would, so
// what the caller sees is exactly what a hang against the librarian's ceiling produces.
//
// Why the deadline cannot be a wall-clock one: on 2026-08-31, at `-race -count=30` on a
// machine at a load of 25, a 200 ms deadline made at the context's creation expired before
// the SDK had sent the request at all — nine times in thirty — and the stand-in's count
// was then zero for a reason that has nothing to do with the property the pin is about
// (a hang is not retried into a storm). A deadline that starts when the request has
// arrived cannot fire before it was sent.
type arrivalDeadline struct {
	context.Context
	done  chan struct{}
	fired chan struct{}
	stop  chan struct{}
	once  sync.Once
}

func (c *arrivalDeadline) Done() <-chan struct{}       { return c.done }
func (c *arrivalDeadline) Deadline() (time.Time, bool) { return time.Time{}, false }
func (c *arrivalDeadline) Err() error {
	select {
	case <-c.done:
		select {
		case <-c.fired:
			return context.DeadlineExceeded
		default:
			return context.Canceled
		}
	default:
		return c.Context.Err()
	}
}

// deadlineAfterArrival returns a context that ends d after the stand-in has received its
// first request. The cancel function ends it early (as Canceled) and is safe to defer.
func deadlineAfterArrival(b *standIn, d time.Duration) (context.Context, context.CancelFunc) {
	c := &arrivalDeadline{Context: context.Background(), done: make(chan struct{}), fired: make(chan struct{}), stop: make(chan struct{})}
	go func() {
		select {
		case <-b.arrived:
		case <-c.stop:
			return
		}
		select {
		case <-time.After(d):
			c.once.Do(func() { close(c.fired); close(c.done) })
		case <-c.stop:
		}
	}()
	return c, func() {
		close(c.stop)
		c.once.Do(func() { close(c.done) })
	}
}

func askAgainst(t *testing.T, ctx context.Context, baseURL string, opts ...askOpts) (AskTheLibrarianOutput, bool) {
	t.Helper()
	t.Setenv("OPENAI_API_KEY", "stand-in-placeholder")
	var o askOpts
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.maxSteps == 0 {
		o.maxSteps = 4
	}

	s, err := storage.NewFSGitStorageWithOptions(t.TempDir(), storage.Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("default", "transport"))
	_, err = s.WriteFileVersioned("default", "transport", "doc.md", "# Doc\n\nthe answer is 42\n", "")
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain")

	client, err := llm.NewClient(llm.LLMConfig{
		Provider: "openai", BaseURL: baseURL, Model: "stand-in",
		RequestTimeout: o.requestTimeout,
	})
	require.NoError(t, err)

	h := AskTheLibrarianHandler(s, librarian.New(client, o.maxSteps), o.health)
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
	defer testspan.Open(t, testspan.Assert, "TestTransport_SlowAnswerInsideTheDeadline")()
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
	defer testspan.Open(t, testspan.Assert, "TestTransport_SlowAnswerPastTheDeadline")()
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
	defer testspan.Open(t, testspan.Assert, "TestTransport_NoAnswerUntilTheDeadline")()
	b := newStandIn(t, "hang", 0)
	// The deadline is 200 ms after the stand-in HAS the request (see arrivalDeadline),
	// so the one thing this pin counts — that the request went out once and was not
	// retried — is not raced against the deadline.
	ctx, cancel := deadlineAfterArrival(b, 200*time.Millisecond)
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

// TestTransport_TheDeadlineStartsWhenTheRequestArrives is the harness for what went red
// above, made deterministic: the stand-in is slow to ACCEPT the connection — 300 ms, longer
// than the 200 ms deadline — which is the path from "the client sent" to "the handler runs"
// stretched the way load stretched it. With the deadline starting on arrival the request
// is counted once and the caller sees the deadline; with a wall-clock deadline made at the
// context's creation it would fire before the handler ran, and the count would be zero —
// which is what the break of this test shows.
func TestTransport_TheDeadlineStartsWhenTheRequestArrives(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_TheDeadlineStartsWhenTheRequestArrives")()
	b := newStandInWith(t, "hang", 0, 300*time.Millisecond)
	ctx, cancel := deadlineAfterArrival(b, 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	out, isErr := askAgainst(t, ctx, b.baseURL())
	elapsed := time.Since(start)
	assert.True(t, isErr)
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind)
	assert.Contains(t, out.Detail, "context deadline exceeded")
	calls, _ := b.seen()
	assert.Equal(t, 1, calls, "the request was sent once and hung until a deadline that started when it arrived")
	assert.GreaterOrEqual(t, elapsed, 500*time.Millisecond, "the accept delay and the post-arrival deadline are both inside the ask")
	t.Logf("accept delayed 300ms, deadline 200ms after arrival: %d call(s), ask took %s, caller sees %q", calls, elapsed.Round(time.Millisecond), out.Detail)
}

// --- 3. The stream is cut mid-response ---------------------------------------

// TestTransport_StreamCutMidResponse: 200 OK, half a body, then the socket dies.
// The backend said it was answering and then stopped, which is what a killed or
// OOM-ed model server looks like.
func TestTransport_StreamCutMidResponse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_StreamCutMidResponse")()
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
	defer testspan.Open(t, testspan.Assert, "TestTransport_ConnectionRefused")()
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

	// RE-PINNED 2026-09-08, and this pin is why the change was not silent.
	//
	// It used to assert `elapsed > 900ms`, on the reading that the SDK's own
	// MaxRetries: 2 was the policy in force — three attempts with ~0.5s and ~1s of
	// backoff (requestconfig.go, `retryDelay`) — and it said in as many words that "a
	// future option.WithMaxRetries would silently change it". That option is now set
	// to 0 on both SDK-backed roles, so the assertion is exactly inverted, and the
	// reason it was set is the reason the floor was never right: three attempts inside
	// one request_timeout meant "the CEILING on one model round-trip" bounded up to
	// three of them and nothing above the SDK could tell which (`open.md` item CP).
	//
	// The policy in force is the DISPATCHER's: one further attempt of the same
	// request, on the same slot, with no wait unless the endpoint states one — and a
	// refused connection states nothing. So two immediate dials, and the caller is
	// told inside a few milliseconds instead of a second and a half.
	//
	// The floor becomes a ceiling. What is NOT asserted here is the number of
	// attempts: nothing is listening, so there is nothing to count them. That count is
	// pinned where a server exists to make it —
	// pkg/librarian/llm.TestTheShippedRolesRetryOnceAndTheSDKsDoNot, which counts the
	// requests that arrive and fails at one (nothing retries) and at six (the SDK
	// still does).
	assert.Less(t, elapsed, 900*time.Millisecond,
		"two immediate dials against a closed port are milliseconds; a wait of a second or more "+
			"means an SDK's backoff is back, or the dispatcher invented a wait the endpoint never stated")
}

// --- 5. The backend answers, past the caller's cancellation ------------------

// TestTransport_AnswerArrivesPastTheCallersCancellation is the case the other
// four are not.
//
// A caller that CANCELLED — an agent that gave up, an MCP client that
// disconnected, a UI whose user navigated away — produced, until 2026-08-21, the
// same answer as a dead backend: `kind:"unreachable", retryable:true`, and a call
// to ReportCallHealth that wrote that verdict onto the status card. Nothing
// distinguished context.Canceled from a refused dial, because both arrive at
// ClassifyError with no HTTP status and both took the transport fallthrough.
//
// Two things were wrong with that and they are different things. The
// CLASSIFICATION was a statement about the backend that no evidence supported —
// the call was stopped by its own caller before anything was learned. The REPORT
// was that unsupported statement being recorded as the deployment's health, so one
// abandoned request marked a healthy backend unreachable for every later reader of
// the card.
//
// Both are fixed, and this pins both. See pkg/librarian/llm/health.go
// (`HealthCancelled`, `IsBackendVerdict`) and internal/tools/librarian.go
// (`backendErrResult`).
func TestTransport_AnswerArrivesPastTheCallersCancellation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_AnswerArrivesPastTheCallersCancellation")()
	b := newStandIn(t, "answer", 2*time.Second)
	testspan.Repeatable(t, "TestTransport_AnswerArrivesPastTheCallersCancellation", func() {
		card := &countingReporter{}
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			time.Sleep(150 * time.Millisecond)
			cancel()
		}()
		defer cancel()

		out, isErr := askAgainst(t, ctx, b.baseURL(), askOpts{health: card})

		assert.True(t, isErr, "the caller still gets a failure — it just gets an honest one")
		assert.Equal(t, string(llm.HealthCancelled), out.Kind,
			"a caller's own cancellation is classified as what it is, not as an unhealthy backend")
		assert.False(t, out.Retryable,
			"the party being advised is the one that just decided to stop; there is nothing to "+
				"advise it to retry, and no evidence that a retry would differ")
		assert.Contains(t, out.Detail, "context canceled",
			"the detail names the true cause, and now so does the kind")

		// The health card is the second half, and it is the half a caller cannot see.
		assert.Empty(t, card.results,
			"a cancellation must not reach the status card: it is not a verdict about the "+
				"backend, and the backend was never shown to be unwell")
	})
}

// TestTransport_ADeadlineIsNotACancellation decides the pair the fix had to
// separate, and pins BOTH sides of it in one place.
//
// They look identical at the seam — two context errors, neither carrying an HTTP
// status — and they are not the same case:
//
//   - A DEADLINE that expired is a measurement. Something was asked for, a bound
//     was given, and the endpoint did not serve inside it. That is consistent with
//     a backend too slow to serve this request, the work may well succeed with more
//     time, and the status card is entitled to record it. It stays `unreachable`,
//     stays retryable, and still reaches the card.
//   - A CANCELLATION measures nothing. It is the caller's decision, taken for the
//     caller's own reasons, and the backend may have been about to answer perfectly.
//
// The two are asserted side by side against the SAME stand-in and the same delay,
// so the only difference between the runs is which context error ends them.
func TestTransport_ADeadlineIsNotACancellation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_ADeadlineIsNotACancellation")()
	testspan.Repeatable(t, "TestTransport_ADeadlineIsNotACancellation", func() {
		t.Run("deadline: a measurement, and it reaches the card", func(t *testing.T) {
			b := newStandIn(t, "answer", 2*time.Second)
			card := &countingReporter{}
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()

			out, isErr := askAgainst(t, ctx, b.baseURL(), askOpts{health: card})
			assert.True(t, isErr)
			assert.Equal(t, string(llm.HealthUnreachable), out.Kind)
			assert.True(t, out.Retryable)
			require.Len(t, card.results, 1, "a deadline IS evidence about the backend")
			assert.Equal(t, llm.HealthUnreachable, card.results[0].Kind)
		})

		t.Run("cancellation: no measurement, and it does not", func(t *testing.T) {
			b := newStandIn(t, "answer", 2*time.Second)
			card := &countingReporter{}
			ctx, cancel := context.WithCancel(context.Background())
			go func() { time.Sleep(150 * time.Millisecond); cancel() }()
			defer cancel()

			out, isErr := askAgainst(t, ctx, b.baseURL(), askOpts{health: card})
			assert.True(t, isErr)
			assert.Equal(t, string(llm.HealthCancelled), out.Kind)
			assert.False(t, out.Retryable)
			assert.Empty(t, card.results)
		})
	})
}

// TestCancelledIsNotABackendVerdict pins the rule at the seam that enforces it,
// without a socket: every kind the health taxonomy has IS a verdict about the
// backend except the one that was added because it is not.
//
// It is here rather than in pkg/librarian/llm because the rule's one PRODUCTION
// reader is backendErrResult, three files up the call path from this line.
func TestCancelledIsNotABackendVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCancelledIsNotABackendVerdict")()
	for _, k := range []llm.HealthKind{
		llm.HealthReady, llm.HealthModelNotFound, llm.HealthAuthFailed,
		llm.HealthUnreachable, llm.HealthMisconfigured,
	} {
		assert.True(t, llm.HealthResult{Kind: k}.IsBackendVerdict(),
			"%s is something a call learned about the endpoint", k)
	}
	assert.False(t, llm.HealthResult{Kind: llm.HealthCancelled}.IsBackendVerdict(),
		"a cancellation is the caller's decision and says nothing about the endpoint")
	assert.False(t, retryableKind(llm.HealthCancelled),
		"and there is nothing to advise a caller that stopped to retry")
}

// --- What bounds a generation -------------------------------------------------

// TestTransport_TheDeploymentsCeilingBoundsAGeneration replaces
// TestTransport_NothingBoundsAGenerationExceptItsCaller, which pinned the absence
// this group's own finding named.
//
// Until 2026-08-21 the generation was the ONE model call on the librarian's path
// with no bound of its own — the cross-encoder allowed itself 5 minutes
// (a five-minute constant in the cross-encoder client of the day; `request_timeout` bounds the ranking role since 2026-09-07) and window derivation 3
// seconds (pkg/librarian/llm/window.go, `windowHTTPTimeout`), while the longest and
// least predictable request took whatever its caller allowed, and an MCP caller
// that set no deadline allowed forever.
//
// It now takes a ceiling from the config file (internal/config,
// `librarian.request_timeout`, carried to the seam as
// pkg/librarian/llm.LLMConfig.RequestTimeout and applied in each provider's
// CreateMessage via `requestBound`). This is the same caller as before — no
// deadline at all — and it is now cut off.
func TestTransport_TheDeploymentsCeilingBoundsAGeneration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_TheDeploymentsCeilingBoundsAGeneration")()
	b := newStandIn(t, "answer", 5*time.Second)

	start := time.Now()
	// context.Background(): the caller bounds nothing. Before the ceiling existed
	// this ran to the stand-in's leisure and asserted that it did.
	out, isErr := askAgainst(t, context.Background(), b.baseURL(),
		askOpts{requestTimeout: 300 * time.Millisecond})
	elapsed := time.Since(start)

	assert.True(t, isErr, "the ceiling elapsed, so the call failed")
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind,
		"the ceiling expiring is a MEASUREMENT — the backend did not serve the request in "+
			"the time the deployment allows — so it classifies as the transient kind, not as "+
			"the caller's cancellation")
	assert.True(t, out.Retryable)
	assert.Contains(t, out.Detail, "context deadline exceeded")
	assert.Less(t, elapsed, 3*time.Second,
		"the call ends at the ceiling, not at the backend's leisure")

	// X-Stainless-Timeout stays ABSENT, and that is not a contradiction — it is
	// where the bound lives.
	//
	// That header reports the openai-go SDK's OWN per-request timeout
	// (option.WithRequestTimeout), which Shoka deliberately does not set. The ceiling
	// is applied one level up, in llm's CreateMessage, as a context deadline. That
	// choice is what makes it provider-neutral: the anthropic SDK spells its option
	// differently and the genai SDK has none at all, so a bound expressed through any
	// one SDK's option would have been a rule for one of the three providers. A
	// context deadline is the one mechanism all three already honour.
	//
	// So the old test's evidence — the absent header — was never evidence that
	// nothing bounded the call; it was evidence about a knob nobody turns. The
	// elapsed time above is the evidence, and it is the evidence a caller would feel.
	_, timeouts := b.seen()
	require.NotEmpty(t, timeouts)
	assert.Equal(t, "", timeouts[0],
		"the ceiling is a context deadline at the llm seam, not the SDK's own "+
			"RequestTimeout option; if this header ever appears, the bound has moved into "+
			"one provider's SDK and the other two no longer have it")
}

// TestTransport_TheCallersShorterDeadlineStillWins: the ceiling is a CEILING and
// never a floor. It is applied with context.WithTimeout from the caller's own
// context, so the earlier of the two deadlines is the one that fires.
//
// This matters because the alternative — a bound that replaces the caller's — would
// have made every ask_the_librarian call wait the deployment's whole ceiling no
// matter what deadline the agent set, which is a worse behaviour than the unbounded
// one it was meant to fix.
func TestTransport_TheCallersShorterDeadlineStillWins(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_TheCallersShorterDeadlineStillWins")()
	b := newStandIn(t, "answer", 5*time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	start := time.Now()
	out, isErr := askAgainst(t, ctx, b.baseURL(), askOpts{requestTimeout: 30 * time.Second})
	elapsed := time.Since(start)

	assert.True(t, isErr)
	assert.Equal(t, string(llm.HealthUnreachable), out.Kind)
	assert.Less(t, elapsed, 2*time.Second,
		"the caller asked for 200ms against a 30s ceiling and must get 200ms; a call that "+
			"ran for seconds would mean the ceiling had replaced the caller's deadline "+
			"instead of capping it")
}

// TestTransport_TheCeilingIsPerRequestNotPerAsk: a question that takes two
// round-trips gets the ceiling twice.
//
// The unit matters. What the bound exists to catch is ONE request that stopped
// coming back; a broad question that legitimately spends several minutes of model
// time across eight tool-calling round-trips is not a hung backend, and a per-Ask
// budget would end it. The stand-in answers a tool call and then the question,
// each after a delay, so the whole Ask exceeds the ceiling while no single request
// does — and it must succeed.
func TestTransport_TheCeilingIsPerRequestNotPerAsk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_TheCeilingIsPerRequestNotPerAsk")()
	b := newStandIn(t, "two", 250*time.Millisecond)

	start := time.Now()
	out, isErr := askAgainst(t, context.Background(), b.baseURL(),
		askOpts{requestTimeout: 400 * time.Millisecond})
	elapsed := time.Since(start)

	require.False(t, isErr, "kind=%q detail=%q", out.Kind, out.Detail)
	assert.Contains(t, out.Answer, "42")

	calls, _ := b.seen()
	assert.GreaterOrEqual(t, calls, 2, "the fixture is only meaningful with two round-trips")
	assert.Greater(t, elapsed, 400*time.Millisecond,
		"the Ask as a whole outlasted the ceiling — which is the point: the ceiling is not "+
			"a budget for the question")
}

// TestTransport_TheSeamsZeroIsForOfflineCallersOnly records what
// llm.LLMConfig.RequestTimeout=0 does, and where the deployment's value comes from
// instead.
//
// Zero is "no ceiling of the client's own", and it is what every offline test and
// every non-server caller of llm.NewClient gets. It is NOT what a deployment runs:
// internal/config's applyDefaults resolves an absent, zero or negative
// `librarian.request_timeout` to defaultLibrarianRequestTimeout before cmd/shoka
// ever builds this config, so the unbounded path is unreachable from a config file.
// TestTheGenerationsCeilingHasADefaultNobodyHasToChoose in internal/config pins
// that half; this pins this one, so neither half can be changed while believing
// the other still holds.
//
// The two arms run the SAME stand-in with the SAME delay and differ only in the
// ceiling, so what is being demonstrated is the ceiling and nothing else.
func TestTransport_TheSeamsZeroIsForOfflineCallersOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTransport_TheSeamsZeroIsForOfflineCallersOnly")()
	const backendTakes = 600 * time.Millisecond

	t.Run("zero: nothing of the client's own bounds it", func(t *testing.T) {
		b := newStandIn(t, "answer", backendTakes)
		out, isErr := askAgainst(t, context.Background(), b.baseURL(), askOpts{requestTimeout: 0})
		require.False(t, isErr, "kind=%q detail=%q", out.Kind, out.Detail)
		assert.Contains(t, out.Answer, "42",
			"a backend slower than any ceiling this test sets still answers, because this "+
				"client has no ceiling")
	})

	t.Run("a ceiling shorter than the backend: the same call fails", func(t *testing.T) {
		b := newStandIn(t, "answer", backendTakes)
		out, isErr := askAgainst(t, context.Background(), b.baseURL(),
			askOpts{requestTimeout: 200 * time.Millisecond})
		require.True(t, isErr, "the only difference from the arm above is the ceiling")
		assert.Equal(t, string(llm.HealthUnreachable), out.Kind)
		assert.Contains(t, out.Detail, "context deadline exceeded")
	})
}
