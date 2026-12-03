package tests

// Stale-principal defect (2026-07-31 directive). The go-sdk connects a stateful
// Streamable-HTTP session with the FIRST request's context (mcp/streamable.go:703),
// and later POSTs on that session reuse the session's connection — so the per-request
// HTTP context, and with it the principal that pkg/auth.Middleware injected, is lost.
// Every later tool call therefore observes the principal of whoever CREATED the
// session.
//
// These tests drive the real pkg/auth OAuth-enforcing middleware, the real
// tools.AuthzMiddleware choke point and the real pkg/authz decision function over a
// real Streamable-HTTP handler. The tools registered here are stand-ins whose only
// job is to report the principal the handler observed: the names are real
// (`get_server_info` is read-level, `write_file` is write-level in tools.toolLevels)
// so the authorization decision under test is the production one.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/mcpserve"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The two callers. Their scopes are disjoint, so a call authorized for one is
// denied for the other — which is what makes a stale principal observable as an
// authorization outcome rather than only as a misattributed name.
const (
	tokenAlice = "token-alice"
	tokenBob   = "token-bob"
)

func testValidateToken(token string) (auth.Principal, auth.RejectReason, bool) {
	switch token {
	case tokenAlice:
		return auth.Principal{Name: "alice", ClientID: "cli-alice", Scope: "nsA:admin"}, "", true
	case tokenBob:
		return auth.Principal{Name: "bob", ClientID: "cli-bob", Scope: "nsB:admin"}, "", true
	}
	return auth.Principal{}, auth.ReasonInvalidToken, false
}

// principalServer builds a server wired exactly like production: the core-first
// ordering middleware, the authz choke point, and — registered last so it runs
// first — the per-request principal middleware.
func principalServer(t *testing.T, legs ...mcpserve.CredentialResolver) *mcp.Server {
	t.Helper()
	srv := mcp.NewServer(&mcp.Implementation{Name: "shoka-test", Version: "0.0.0"}, nil)
	type reportIn struct {
		Namespace   string `json:"namespace"`
		ProjectName string `json:"project_name"`
	}
	type reportOut struct{ Principal, Scope string }
	report := func(ctx context.Context, req *mcp.CallToolRequest, in reportIn) (*mcp.CallToolResult, reportOut, error) {
		p, _ := auth.PrincipalFrom(ctx)
		return nil, reportOut{Principal: p.Name, Scope: p.Scope}, nil
	}
	// The real surface: the same text-only wrapper every shipped tool goes through. The stand-in
	// renders the identity it saw as two labelled lines.
	render := func(_ reportIn, o reportOut) string { return "principal " + o.Principal + "\nscope " + o.Scope }
	wrapped := tools.TextOnly(tools.ErrorScrubber(""), report, render)
	mcp.AddTool(srv, &mcp.Tool{Name: "get_server_info", Description: "read-level stand-in"}, wrapped)
	mcp.AddTool(srv, &mcp.Tool{Name: "write_file", Description: "write-level stand-in"}, wrapped)
	srv.AddReceivingMiddleware(tools.CoreFirstToolsMiddleware())
	srv.AddReceivingMiddleware(tools.AuthzMiddleware())
	if len(legs) > 0 {
		srv.AddReceivingMiddleware(mcpserve.PrincipalMiddleware(legs...))
	}
	return srv
}

// mcpCaller is a raw Streamable-HTTP client: raw because the point is to reuse ONE
// session across calls made with DIFFERENT bearer tokens, which a well-behaved SDK
// client would never do.
type mcpCaller struct {
	t         *testing.T
	url       string
	sessionID string
}

func (c *mcpCaller) post(token, body string) (int, string) {
	c.t.Helper()
	req, err := http.NewRequest("POST", c.url, strings.NewReader(body))
	if err != nil {
		c.t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", "2025-11-25")
	req.Header.Set("Authorization", "Bearer "+token)
	if c.sessionID != "" {
		req.Header.Set("Mcp-Session-Id", c.sessionID)
	}
	resp, err := testspan.Client(c.t, "http").Do(req)
	if err != nil {
		c.t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatalf("read body: %v", err)
	}
	if id := resp.Header.Get("Mcp-Session-Id"); id != "" && c.sessionID == "" {
		c.sessionID = id
	}
	return resp.StatusCode, string(b)
}

// initialize performs the legacy handshake as token's owner, establishing the session
// that later calls reuse.
func (c *mcpCaller) initialize(token string) {
	c.t.Helper()
	code, body := c.post(token, `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`)
	if code != http.StatusOK {
		c.t.Fatalf("initialize: status %d body %s", code, body)
	}
	c.post(token, `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if c.sessionID == "" {
		c.t.Fatal("initialize did not yield a session id")
	}
}

// callResult is the decoded outcome of one tools/call.
type callResult struct {
	status    int
	denied    bool
	deniedMsg string
	principal string
	scope     string
	raw       string
}

func (c *mcpCaller) call(token, tool, namespace string) callResult {
	c.t.Helper()
	body := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":%q,"arguments":{"namespace":%q,"project_name":"proj"}}}`, tool, namespace)
	status, raw := c.post(token, body)
	res := callResult{status: status, raw: raw}
	// The response is an SSE frame: pull the single data: line out of it.
	payload := raw
	for _, line := range strings.Split(raw, "\n") {
		if strings.HasPrefix(line, "data: ") {
			payload = strings.TrimPrefix(line, "data: ")
			break
		}
	}
	var envelope struct {
		Result struct {
			IsError           bool            `json:"isError"`
			StructuredContent json.RawMessage `json:"structuredContent"`
			Content           []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(payload), &envelope); err != nil {
		c.t.Fatalf("decode %q: %v", payload, err)
	}
	res.denied = envelope.Result.IsError
	if res.denied && len(envelope.Result.Content) > 0 {
		res.deniedMsg = envelope.Result.Content[0].Text
	}
	if len(envelope.Result.StructuredContent) != 0 {
		c.t.Fatalf("a tool result carried structuredContent: %s", envelope.Result.StructuredContent)
	}
	if !res.denied && len(envelope.Result.Content) > 0 {
		text := envelope.Result.Content[0].Text
		res.principal, _ = labelled(text, "principal")
		res.scope, _ = labelled(text, "scope")
	}
	return res
}

func newPrincipalCaller(t *testing.T) *mcpCaller {
	t.Helper()
	a := auth.New(auth.Config{Enabled: true, ValidateToken: testValidateToken, Logger: slog.New(slog.DiscardHandler)})
	srv := principalServer(t, a)
	handler := mcpserve.NewHandler(srv, mcpserve.Options{})
	ht := httptest.NewServer(a.Middleware(handler))
	t.Cleanup(ht.Close)
	return &mcpCaller{t: t, url: ht.URL}
}

// TestStalePrincipal_ObservedIdentity is the core reproduction: one session, two
// tokens, and the tool must observe the principal of the CALLING request.
func TestStalePrincipal_ObservedIdentity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStalePrincipal_ObservedIdentity")()
	c := newPrincipalCaller(t)
	c.initialize(tokenAlice)

	asAlice := c.call(tokenAlice, "get_server_info", "nsA")
	if asAlice.principal != "alice" {
		t.Fatalf("call as alice: principal = %q, want %q (raw: %s)", asAlice.principal, "alice", asAlice.raw)
	}

	// Bob calls on HIS namespace, so the call is authorized on its own merits and the
	// tool actually runs and reports the identity it saw. (Before the fix this same
	// call was refused, because the session was pinned to alice, who holds no nsB
	// grant — that is TestStalePrincipal_AuthorizationDenial.)
	asBob := c.call(tokenBob, "get_server_info", "nsB")
	if asBob.denied {
		t.Fatalf("call as bob on his own namespace was denied: %s", asBob.deniedMsg)
	}
	if asBob.principal != "bob" || asBob.scope != "nsB:admin" {
		t.Errorf("SAME session, call authenticated as bob: tool observed principal=%q scope=%q, want principal=%q scope=%q — "+
			"the principal is pinned to the session-CREATING request",
			asBob.principal, asBob.scope, "bob", "nsB:admin")
	}
}

// TestStalePrincipal_AuthorizationEscalation is the security consequence: bob has no
// grant on nsA, but the pinned principal is alice (nsA:admin), so a write bob must
// not be allowed to perform is authorized.
func TestStalePrincipal_AuthorizationEscalation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStalePrincipal_AuthorizationEscalation")()
	c := newPrincipalCaller(t)
	c.initialize(tokenAlice) // session created by alice (nsA:admin)

	res := c.call(tokenBob, "write_file", "nsA")
	if !res.denied {
		t.Errorf("ESCALATION: write_file on nsA authenticated as bob (scope nsB:admin) was ALLOWED "+
			"(tool observed principal=%q scope=%q) — it must be denied; bob holds no grant on nsA",
			res.principal, res.scope)
	}
}

// TestStalePrincipal_AuthorizationDenial is the mirror: bob IS entitled to nsB, but
// the pinned alice principal has no nsB grant, so a legitimate call is refused.
func TestStalePrincipal_AuthorizationDenial(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStalePrincipal_AuthorizationDenial")()
	c := newPrincipalCaller(t)
	c.initialize(tokenAlice)

	res := c.call(tokenBob, "write_file", "nsB")
	if res.denied {
		t.Errorf("WRONG DENIAL: write_file on nsB authenticated as bob (scope nsB:admin) was DENIED (%q) — "+
			"bob is entitled to nsB; the pinned principal was alice", res.deniedMsg)
	}
}

// TestStalePrincipal_SingleTokenUnaffected is the common path: one client, one token.
// It must keep working identically — this is the regression guard for the fix.
func TestStalePrincipal_SingleTokenUnaffected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStalePrincipal_SingleTokenUnaffected")()
	c := newPrincipalCaller(t)
	c.initialize(tokenAlice)

	for i := range 3 {
		res := c.call(tokenAlice, "write_file", "nsA")
		if res.denied {
			t.Fatalf("call %d: alice denied on her own namespace: %s", i, res.deniedMsg)
		}
		if res.principal != "alice" || res.scope != "nsA:admin" {
			t.Fatalf("call %d: principal=%q scope=%q, want alice/nsA:admin", i, res.principal, res.scope)
		}
	}
	// And a namespace she has no grant on is still refused.
	if res := c.call(tokenAlice, "write_file", "nsB"); !res.denied {
		t.Errorf("alice was allowed to write nsB, which her scope does not grant")
	}
}

// TestStalePrincipal_MiddlewareIsLoadBearing pins the RED. It builds the SAME server
// without mcpserve.PrincipalMiddleware and asserts the defect returns — so the fix
// cannot be removed, or reordered behind the authz gate, without a test failing.
func TestStalePrincipal_MiddlewareIsLoadBearing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStalePrincipal_MiddlewareIsLoadBearing")()
	a := auth.New(auth.Config{Enabled: true, ValidateToken: testValidateToken, Logger: slog.New(slog.DiscardHandler)})
	srv := principalServer(t) // no authenticators => the middleware is not installed at all
	handler := mcpserve.NewHandler(srv, mcpserve.Options{})
	ht := httptest.NewServer(a.Middleware(handler))
	t.Cleanup(ht.Close)
	c := &mcpCaller{t: t, url: ht.URL}
	c.initialize(tokenAlice)

	res := c.call(tokenBob, "write_file", "nsA")
	if res.denied {
		t.Fatalf("unwired server: expected the stale-principal grant to be observable, got denial %q", res.deniedMsg)
	}
	if res.principal != "alice" {
		t.Fatalf("unwired server: principal = %q, want %q — the defect this test pins no longer reproduces, "+
			"so either the SDK changed or the harness does", res.principal, "alice")
	}
}
