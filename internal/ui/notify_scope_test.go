package ui

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. Every sleep here is a SETTLE: the notification path is deliberately asynchronous
// (the Center dispatches, a per-session drain goroutine delivers), so there is no signal a
// test can wait on for "the broadcast has been delivered", and what is being observed is
// often an ABSENCE — that a scoped broadcast did NOT reach a client. The floor is
// testspan.InProcessLatency, the worst goroutine start-to-run ever measured in this
// repository: 81µs under the race detector. Fifty milliseconds is 617 times it, a hundred
// is 1,234 times it, and the ten-millisecond one is 123 times it. None of them is a bound on
// anything — a settle always costs its whole length — so their total cost is fixed and
// visible, and it is the price of a path that announces nothing.

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// scopedUIServer wraps the manager so each upgrade request carries a session
// principal whose scope is taken from the ?scope= query — the per-connection
// analogue of withScope, letting one server host connections at different scopes
// (the seam authapi.Middleware fills in production).
func scopedUIServer(t *testing.T, m *Manager) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.Principal{Name: "u", Email: "u@example.com", Scope: r.URL.Query().Get("scope")}
		m.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// dialScopedUI opens a /ws/ui connection carrying the given authorization scope.
func dialScopedUI(t *testing.T, serverURL, scope string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") + "?scope=" + url.QueryEscape(scope)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial (scope %q): %v", scope, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// TestNotifyWS_ScopedByCanRead is the core fix: a namespace-scoped NOTIFY reaches
// only connections whose session scope may read that namespace. A file.write in
// nsA reaches the super-user and the nsA-scoped connection, but NOT the nsB-scoped
// connection — which must not learn that a file exists in nsA (the target/path
// leak this fix closes, the same class as GitCote's PR_STATE_CHANGED).
func TestNotifyWS_ScopedByCanRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNotifyWS_ScopedByCanRead")()
	m, center := newNotifyManager(t)
	srv := scopedUIServer(t, m)

	super := dialScopedUI(t, srv.URL, "*")               // reads everything
	readA := dialScopedUI(t, srv.URL, "namespace:nsA:r") // reads nsA only
	readB := dialScopedUI(t, srv.URL, "namespace:nsB:r") // reads nsB only

	// Let all three subscriptions register before publishing.
	time.Sleep(50 * time.Millisecond)
	center.Notify("file.write", "nsA/proj", "secret.md")

	expectNotify(t, super, "file.write", "secret.md", 2*time.Second)
	expectNotify(t, readA, "file.write", "secret.md", 2*time.Second)
	expectNoNotify(t, readB, "file.write", "secret.md", 500*time.Millisecond)
}

// TestNotifyWS_GlobalOAuthEventNotScoped guards the deliberate exception: the
// global oauth.change signal (target "oauth") carries no namespace-private data and
// its consumers are global-admin-gated, so it is delivered unfiltered — a
// namespace-scoped connection still receives it. Without the exception, deriving a
// pseudo-namespace "oauth" would wrongly suppress it for a namespace-admin who can
// reach the OAuth surface.
func TestNotifyWS_GlobalOAuthEventNotScoped(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNotifyWS_GlobalOAuthEventNotScoped")()
	m, center := newNotifyManager(t)
	srv := scopedUIServer(t, m)

	readB := dialScopedUI(t, srv.URL, "namespace:nsB:r") // cannot read "oauth" as a namespace

	time.Sleep(50 * time.Millisecond)
	center.Notify("oauth.change", "oauth", "")

	expectNotify(t, readB, "oauth.change", "", 2*time.Second)
}
