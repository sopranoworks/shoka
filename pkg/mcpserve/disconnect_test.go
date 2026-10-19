package mcpserve

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// Every `time.After(3 * time.Second)` here is a HANG bound on one in-process HTTP round trip
// to an httptest server in the same process, and it is DERIVED twice over. Below it is what
// the round trip costs: the slowest HTTP round trip ever measured against a live Shoka
// server on this machine is 35.363ms (2026-09-11, 51 trips; see internal/config's
// defaultShutdownGrace, which is derived from the same figure), and a loopback httptest
// server is faster than that. Three seconds is 85 times it. Above it is what the bound is
// FOR: these tests establish that a caller going away does NOT close a handler's context, so
// the wait has to be long enough that "nothing happened" means nothing happened — and every
// one of them is a NEGATIVE observation, so the bound is also the length of the claim. It
// has never fired in a recorded run.

// What closes a tool handler's context, measured through the real transport.
//
// The question these answer is not "what happens when a caller cancels" — that is
// settled — but whether a real caller cancels at all. An agent that declares a
// timeout on its own side and stops waiting may send nothing: no cancellation
// notification, and possibly not even a connection close.
//
// Every case here runs against a real net/http server on a real TCP port, driven
// through the Streamable-HTTP handler this package builds — the same construction
// cmd/shoka calls. Only the tool catalogue differs from production: one probe tool
// that blocks and records, in place of Shoka's own. The transport, the session, the
// jsonrpc2 connection and the handler-context plumbing are the production ones.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// observeWindow is how long the probe waits for its context to close before
// concluding that nothing closed it. It bounds every test in this file.
const observeWindow = 3 * time.Second

// probe records what happened to one tool handler's context.
type probe struct {
	mu      sync.Mutex
	actedAt time.Time     // when the client did the thing under test
	closed  bool          // did ctx.Done() fire within observeWindow?
	after   time.Duration // ctx.Done() latency, measured from the client's action

	started chan struct{} // closed once, when the handler is entered
	acted   chan struct{} // closed by the test at the moment the client acts
	done    chan struct{} // closed when the handler returns
}

func newProbe() *probe {
	return &probe{
		started: make(chan struct{}),
		acted:   make(chan struct{}),
		done:    make(chan struct{}),
	}
}

// act marks the instant the client did the thing under test, and is the zero of
// every latency this file reports.
func (p *probe) act() {
	p.mu.Lock()
	p.actedAt = time.Now()
	p.mu.Unlock()
	close(p.acted)
}

func (p *probe) result() (closed bool, after time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closed, p.after
}

type probeArgs struct {
	Tag string `json:"tag,omitempty"`
}

// probeServer starts a real HTTP server carrying one blocking tool. sessionTimeout
// is the SDK's idle-session reaper, which cmd/shoka sets from
// server.mcp.session_timeout; zero is the SDK default of never reaping.
func probeServer(t *testing.T, p *probe, sessionTimeout time.Duration) *httptest.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "probe", Version: "0.0.1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "block",
		Description: "blocks until its context closes or the observation window elapses",
	}, func(ctx context.Context, req *mcp.CallToolRequest, in probeArgs) (*mcp.CallToolResult, any, error) {
		close(p.started)

		// Wait for the test to perform the client-side action, so the latency we
		// report is measured from it and not from handler entry.
		select {
		case <-p.acted:
		case <-ctx.Done():
		case <-time.After(observeWindow):
		}

		deadline := time.After(observeWindow)
		select {
		case <-ctx.Done():
			p.mu.Lock()
			p.closed = true
			p.after = time.Since(p.actedAt)
			p.mu.Unlock()
		case <-deadline:
			p.mu.Lock()
			p.closed = false
			p.after = 0
			p.mu.Unlock()
		}

		close(p.done)
		return &mcp.CallToolResult{
			Content: []mcp.Content{&mcp.TextContent{Text: "finished"}},
		}, nil, nil
	})
	ts := httptest.NewServer(NewHandler(srv, Options{SessionTimeout: sessionTimeout}))
	t.Cleanup(ts.Close)
	return ts
}

// rawCall writes one tools/call POST onto conn by hand, reusing an existing
// session id. It exists because the SDK client is a WELL-BEHAVED client: when its
// caller's context is cancelled it sends notifications/cancelled. To measure what a
// client that says nothing does, the request has to be issued by something that
// cannot be polite.
func rawCall(t *testing.T, ts *httptest.Server, sessionID, protocolVersion string) net.Conn {
	t.Helper()
	host := strings.TrimPrefix(ts.URL, "http://")
	conn, err := net.Dial("tcp", host)
	if err != nil {
		t.Fatalf("dial %s: %v", host, err)
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "block",
			"arguments": map[string]any{"tag": "raw"},
		},
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req := fmt.Sprintf("POST /mcp HTTP/1.1\r\n"+
		"Host: %s\r\n"+
		"Content-Type: application/json\r\n"+
		"Accept: application/json, text/event-stream\r\n"+
		"Mcp-Session-Id: %s\r\n"+
		"MCP-Protocol-Version: %s\r\n"+
		"Content-Length: %d\r\n"+
		"\r\n%s", host, sessionID, protocolVersion, len(body), body)
	if _, err := conn.Write([]byte(req)); err != nil {
		t.Fatalf("write request: %v", err)
	}
	return conn
}

// session opens one real client session (a real initialize handshake over TCP).
func session(t *testing.T, ts *httptest.Server) *mcp.ClientSession {
	t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "probe-client", Version: "0.0.1"}, nil)
	sess, err := c.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: ts.URL + "/mcp"}, nil)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

// TestDisconnect_ClosingTheConnectionDoesNotCloseTheHandlersContext measures the
// first case: the client hangs up mid-call, at TCP level, having sent no MCP
// cancellation.
func TestDisconnect_ClosingTheConnectionDoesNotCloseTheHandlersContext(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDisconnect_ClosingTheConnectionDoesNotCloseTheHandlersContext")()
	p := newProbe()
	ts := probeServer(t, p, 0)
	sess := session(t, ts)

	conn := rawCall(t, ts, sess.ID(), sess.InitializeResult().ProtocolVersion)
	select {
	case <-p.started:
	case <-time.After(observeWindow):
		t.Fatalf("the probe tool was never entered: the raw tools/call did not reach a handler")
	}

	p.act()
	if err := conn.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	<-p.done

	closed, after := p.result()
	t.Logf("client closed the TCP connection at t=0; handler ctx closed=%v after=%v (observed %v)",
		closed, after, observeWindow)
	if closed {
		t.Errorf("the handler's context closed %v after the client hung up. That is a CHANGE: "+
			"this measurement recorded that it does not, and pkg/librarian's request bound was "+
			"sized for a generation that outlives its caller (mcpserve.NewHandler is stateful, "+
			"and only the stateless path sets shouldPropagateCancellation)", after)
	}
}

// TestDisconnect_AnOpenButAbandonedConnectionCloosesNothing measures the second
// case: the client stops reading and stops caring, but leaves the socket open —
// what an agent that simply moved on looks like from the server's side.
func TestDisconnect_AnOpenButAbandonedConnectionClosesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDisconnect_AnOpenButAbandonedConnectionClosesNothing")()
	p := newProbe()
	ts := probeServer(t, p, 0)
	sess := session(t, ts)

	conn := rawCall(t, ts, sess.ID(), sess.InitializeResult().ProtocolVersion)
	defer conn.Close()
	select {
	case <-p.started:
	case <-time.After(observeWindow):
		t.Fatalf("the probe tool was never entered: the raw tools/call did not reach a handler")
	}

	p.act() // the client stops reading, here and forever
	<-p.done

	closed, after := p.result()
	t.Logf("client abandoned the connection (left open, never read) at t=0; handler ctx closed=%v "+
		"after=%v (observed %v)", closed, after, observeWindow)
	if closed {
		t.Errorf("the handler's context closed %v after the client stopped reading. Nothing on "+
			"the server side observes an idle peer at this timescale; if this now fails, find "+
			"what does", after)
	}
}

// TestDisconnect_TheCancellationNotificationDoesCloseIt measures the third case:
// the client sends MCP's own cancellation. The SDK client does this automatically
// when the context passed to CallTool is cancelled, which is what makes case one
// worth measuring separately — a polite client cancels, and the question is what
// happens when a client is not polite.
func TestDisconnect_TheCancellationNotificationDoesCloseIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDisconnect_TheCancellationNotificationDoesCloseIt")()
	p := newProbe()
	ts := probeServer(t, p, 0)
	sess := session(t, ts)

	ctx, cancel := context.WithCancel(context.Background())
	callErr := make(chan error, 1)
	go func() {
		_, err := sess.CallTool(ctx, &mcp.CallToolParams{
			Name:      "block",
			Arguments: map[string]any{"tag": "polite"},
		})
		callErr <- err
	}()

	select {
	case <-p.started:
	case <-time.After(observeWindow):
		t.Fatalf("the probe tool was never entered")
	}

	p.act()
	cancel()
	<-p.done

	closed, after := p.result()
	t.Logf("client cancelled its CallTool context at t=0; handler ctx closed=%v after=%v", closed, after)
	if !closed {
		t.Errorf("the handler's context did NOT close within %v of an MCP cancellation "+
			"notification. That notification is the only signal measured to reach a handler at "+
			"all (go-sdk mcp/transport.go, canceller.Preempt -> jsonrpc2.Connection.Cancel); if "+
			"it stops working, nothing tells a generation its caller is gone", observeWindow)
	}
	if err := <-callErr; err == nil {
		t.Errorf("CallTool returned no error after its context was cancelled")
	}
}

// TestDisconnect_TheSessionSurvivesTheConnection records the consequence that
// makes the first measurement matter: hanging up does not end the session either,
// so the work the abandoned call started is still owned by a live session.
func TestDisconnect_TheSessionSurvivesTheConnection(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDisconnect_TheSessionSurvivesTheConnection")()
	p := newProbe()
	ts := probeServer(t, p, 0)
	sess := session(t, ts)

	conn := rawCall(t, ts, sess.ID(), sess.InitializeResult().ProtocolVersion)
	<-p.started
	p.act()
	_ = conn.Close()

	// The same session, on a new connection, still works.
	lt, err := sess.ListTools(context.Background(), &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("ListTools on the same session after a hang-up: %v", err)
	}
	if len(lt.Tools) != 1 {
		t.Fatalf("tools/list returned %d tools, want 1", len(lt.Tools))
	}
	<-p.done
}

// TestDisconnect_TheIdleReapWaitsForTheCallItCannotCut measures the one server-side
// mechanism that could plausibly have ended an abandoned call, and finds that it
// does not: the SDK's idle-session reaper, which cmd/shoka sets from
// server.mcp.session_timeout.
//
// The reap fires session.Close(), and Close means "stop accepting new requests and
// interrupt the reader once the ACTIVE ones finish" (go-sdk
// internal/jsonrpc2/conn.go, Connection.Close -> wait(false)). It does not cancel an
// in-flight handler; it waits for it. So an abandoned generation is not bounded by
// session_timeout either — the reap queues up behind it.
func TestDisconnect_TheIdleReapWaitsForTheCallItCannotCut(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDisconnect_TheIdleReapWaitsForTheCallItCannotCut")()
	const reap = 300 * time.Millisecond
	p := newProbe()
	ts := probeServer(t, p, reap)
	sess := session(t, ts)

	conn := rawCall(t, ts, sess.ID(), sess.InitializeResult().ProtocolVersion)
	select {
	case <-p.started:
	case <-time.After(observeWindow):
		t.Fatalf("the probe tool was never entered")
	}

	p.act()
	_ = conn.Close()
	<-p.done

	closed, after := p.result()
	t.Logf("idle reap set to %v, %dx shorter than the handler's own run; client hung up at t=0; "+
		"handler ctx closed=%v after=%v", reap, int64(observeWindow/reap), closed, after)
	if closed {
		t.Errorf("the idle reap cancelled the in-flight handler after %v. That is a CHANGE: this "+
			"measurement recorded that session.Close() WAITS for an active request rather than "+
			"cutting it, which is why server.mcp.session_timeout does not bound an abandoned "+
			"generation", after)
	}
}

// TestHandler_TwoCallsOnOneSessionOverlap answers "does a second call wait?" at the
// MCP layer, which is the layer an agent actually meets. The barrier makes it a
// question about concurrency rather than about elapsed time: neither call can return
// until both have been entered, so the test can only finish if they overlap.
func TestHandler_TwoCallsOnOneSessionOverlap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHandler_TwoCallsOnOneSessionOverlap")()
	const n = 2
	entered := make(chan struct{}, n)
	release := make(chan struct{})

	srv := mcp.NewServer(&mcp.Implementation{Name: "probe", Version: "0.0.1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "barrier"},
		func(ctx context.Context, req *mcp.CallToolRequest, in probeArgs) (*mcp.CallToolResult, any, error) {
			entered <- struct{}{}
			select {
			case <-release:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil, nil
		})
	ts := httptest.NewServer(NewHandler(srv, Options{}))
	t.Cleanup(ts.Close)

	sess := session(t, ts)
	errs := make(chan error, n)
	for i := range n {
		go func() {
			_, err := sess.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "barrier",
				Arguments: map[string]any{"tag": fmt.Sprintf("call-%d", i)},
			})
			errs <- err
		}()
	}

	for i := range n {
		select {
		case <-entered:
		case <-time.After(observeWindow):
			t.Fatalf("only %d of %d calls on one session were entered concurrently. The MCP "+
				"layer now serialises calls per session, which means one abandoned "+
				"generation blocks every later call from the same agent", i, n)
		}
	}
	close(release)
	for range n {
		if err := <-errs; err != nil {
			t.Fatalf("CallTool: %v", err)
		}
	}
}

// TestHandler_NothingReachesTheClientUntilTheToolAnswers measures WHICH of a
// client's timeouts a long tool call actually meets.
//
// A Claude Code MCP tool call to an HTTP server has three: a wall-clock limit
// (~28h by default), a per-request timer covering the first response byte (60s), and
// an idle window with no response and no progress notification (5 minutes). Only one
// of them can bind, and which one depends on whether the server writes anything
// before it has an answer. That decides the number in internal/config's
// defaultLibrarianRequestTimeout, so it is measured rather than assumed.
func TestHandler_NothingReachesTheClientUntilTheToolAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHandler_NothingReachesTheClientUntilTheToolAnswers")()
	p := newProbe()
	ts := probeServer(t, p, 0)
	sess := session(t, ts)

	conn := rawCall(t, ts, sess.ID(), sess.InitializeResult().ProtocolVersion)
	defer conn.Close()
	select {
	case <-p.started:
	case <-time.After(observeWindow):
		t.Fatalf("the probe tool was never entered")
	}

	// The handler is in the tool and will stay there for observeWindow. Read with a
	// deadline well short of that: whatever arrives here arrived BEFORE the answer.
	if err := conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	buf := make([]byte, 4096)
	n, err := conn.Read(buf)
	t.Logf("bytes reaching the client while the tool was still running: %d (read err: %v)", n, err)
	if n > 0 {
		t.Logf("early bytes: %q", buf[:n])
		t.Errorf("%d bytes reached the client before the tool answered. That is not a bug — "+
			"but it moves which of the client's three timeouts binds a long call, from the "+
			"60s first-byte timer to the 5-minute idle window, and internal/config's "+
			"defaultLibrarianRequestTimeout was derived from the first-byte one. Re-argue it "+
			"in TestTheCeilingIsSizedByTheCallersPatience before changing this test", n)
	}
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the read ended with %v rather than the deadline. Something closed or "+
			"answered the connection while the tool was still running", err)
	}

	p.act()
	<-p.done
}
