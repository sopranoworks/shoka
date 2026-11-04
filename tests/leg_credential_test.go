package tests

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/mcpserve"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// legServer is principalServer wired the way cmd/shoka wires it: the principal middleware that
// judges a request by the listener (leg) it came through.
func legServer(t *testing.T, legs map[string]mcpserve.LegResolver) *mcp.Server {
	t.Helper()
	srv := principalServer(t)
	srv.AddReceivingMiddleware(mcpserve.PrincipalMiddlewareByLeg(legs))
	return srv
}

// listener serves the MCP handler, stamped with its leg, and an /upload/ stand-in beside it,
// behind the leg's own authenticator — the shape of an MCP listener in cmd/shoka.
func listener(t *testing.T, srv *mcp.Server, leg string, a *auth.Authenticator) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/upload/", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.Handle("/", mcpserve.StampLeg(leg, mcpserve.NewHandler(srv, mcpserve.Options{})))
	ht := httptest.NewServer(a.Middleware(mux))
	t.Cleanup(ht.Close)
	return ht
}

func putStatus(t *testing.T, url, token string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, url+"/upload/ns/proj/a.md", strings.NewReader("x"))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := testspan.Client(t, "http").Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

// TestLegCredential_AnUnauthenticatedListenerTreatsAPresentedTokenTheSameOnBothRoutes pins that
// on the plain listener with authentication off, a dummy token is treated the same by the
// upload route (shoka-cli file add) and by MCP tool dispatch (shoka-cli projects): one must
// not pass it while the other refuses it as an "unrecognized credential". The listener is
// unauthenticated, so neither route judges the token: both accept it, and the call runs with
// no principal, as it does with no token.
func TestLegCredential_AnUnauthenticatedListenerTreatsAPresentedTokenTheSameOnBothRoutes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLegCredential_AnUnauthenticatedListenerTreatsAPresentedTokenTheSameOnBothRoutes")()
	plain := auth.New(auth.Config{Logger: slog.New(slog.DiscardHandler)}) // disabled
	srv := legServer(t, map[string]mcpserve.LegResolver{"plain": plain})
	ht := listener(t, srv, "plain", plain)

	if code := putStatus(t, ht.URL, "dummy"); code != http.StatusOK {
		t.Fatalf("upload route with a dummy token: %d, want 200", code)
	}
	c := &mcpCaller{t: t, url: ht.URL}
	c.initialize("dummy")
	res := c.call("dummy", "get_server_info", "nsA")
	if strings.Contains(res.raw, "unrecognized credential") || res.denied || res.status != http.StatusOK {
		t.Fatalf("MCP tool call with a dummy token on an unauthenticated listener was refused: status %d %s", res.status, res.raw)
	}
	if res.principal != "" {
		t.Errorf("principal = %q, want none (an unauthenticated listener binds no principal)", res.principal)
	}
}

// TestLegCredential_AnEnforcingListenerStillRefusesAWrongToken: nothing is loosened where the
// listener does authenticate. A wrong static bearer is refused by the HTTP layer on both
// routes, and a token the OAuth leg stops recognising between the HTTP layer and tool dispatch
// is refused at dispatch even though the server also has an unauthenticated listener: the
// request is judged by the leg it came through, and that leg alone, so the permissive leg
// cannot clear it.
func TestLegCredential_AnEnforcingListenerStillRefusesAWrongToken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLegCredential_AnEnforcingListenerStillRefusesAWrongToken")()

	static := auth.New(auth.Config{Enabled: true, Tokens: []string{"good"}, Logger: slog.New(slog.DiscardHandler)})
	srvStatic := legServer(t, map[string]mcpserve.LegResolver{"plain": static})
	hs := listener(t, srvStatic, "plain", static)
	if code := putStatus(t, hs.URL, "bad"); code != http.StatusUnauthorized {
		t.Errorf("upload with a wrong static bearer: %d, want 401", code)
	}
	cs := &mcpCaller{t: t, url: hs.URL}
	if code, _ := cs.post("bad", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"raw","version":"1"}}}`); code != http.StatusUnauthorized {
		t.Errorf("initialize with a wrong static bearer: %d, want 401", code)
	}
	cs.initialize("good")
	if r := cs.call("good", "get_server_info", "nsA"); r.status != http.StatusOK || strings.Contains(r.raw, "unrecognized credential") {
		t.Errorf("a right static bearer was refused: %d %s", r.status, r.raw)
	}

	// Two legs: an unauthenticated plain one and an OAuth one whose token validates at the HTTP
	// layer (first call) and no longer at dispatch (second call): the revoked-in-between case.
	var calls atomic.Int64
	var alternate atomic.Bool // false: the token always validates; true: valid, then revoked, per request
	validate := func(string) (auth.Principal, auth.RejectReason, bool) {
		if !alternate.Load() || calls.Add(1)%2 == 1 {
			return auth.Principal{Name: "alice", Scope: "nsA:admin"}, "", true
		}
		return auth.Principal{}, auth.ReasonInvalidToken, false
	}
	plain := auth.New(auth.Config{Logger: slog.New(slog.DiscardHandler)})
	oauthLegAuth := auth.New(auth.Config{ValidateToken: validate, Logger: slog.New(slog.DiscardHandler)})
	srv2 := legServer(t, map[string]mcpserve.LegResolver{"plain": plain, "oauth": oauthLegAuth})
	ho := listener(t, srv2, "oauth", oauthLegAuth)
	co := &mcpCaller{t: t, url: ho.URL}
	co.initialize("tok")
	calls.Store(0)
	alternate.Store(true) // the next request: HTTP layer = call 1 (valid), dispatch = call 2 (revoked)
	res := co.call("tok", "get_server_info", "nsA")
	if !strings.Contains(res.raw, "unrecognized credential") {
		t.Errorf("a token the OAuth leg stopped recognising before dispatch was not refused at dispatch "+
			"(the unauthenticated leg laundered it): %d %s", res.status, res.raw)
	}
}
