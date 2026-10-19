package uiws

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — waitForClients polls for two seconds at two-millisecond resolution. Both numbers
// come from testspan.InProcessLatency, the worst goroutine start-to-run measured in this
// repository (81µs under -race): the deadline is 24,600 times it, which makes it a HANG
// bound rather than a budget, and the poll interval is 24 times it, which is small enough
// that the deadline is the number that matters and large enough not to spin.
//
// NOT A CEILING — expectNoFrame's read window is how long the test is willing to say a frame
// did NOT arrive. That number is the subject, not a bound on it.

import (
	"encoding/json"
	"net"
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

// notifyPayload is a representative NOTIFY payload: a `kind` discriminator plus a
// joined `target`. The concrete payload is per-service (Shoka pushes notify.Event,
// a Git service its own PR/order event) — this stands in for the wire shape the
// round-trip test asserts without importing any service's internal type.
type notifyPayload struct {
	Kind   string `json:"kind"`
	Target string `json:"target"`
	Path   string `json:"path,omitempty"`
}

// TestMsgNotifyWireString pins the promoted discriminator to the exact byte string
// @shoka/web-core keys on (wsClient.ts dispatches the frame on type === "NOTIFY").
// A change here silently breaks the shared frontend across every backend.
func TestMsgNotifyWireString(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMsgNotifyWireString")()
	if MsgNotify != "NOTIFY" {
		t.Fatalf("MsgNotify = %q, want \"NOTIFY\" (the wire string web-core dispatches on)", MsgNotify)
	}
}

// TestNotifyEnvelopeRoundTrip asserts a NOTIFY frame serializes to the
// {"type":"NOTIFY","payload":{…}} envelope web-core parses, and parses back to the
// same payload — the envelope's serialize/parse contract, discriminator included.
func TestNotifyEnvelopeRoundTrip(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNotifyEnvelopeRoundTrip")()
	payload := notifyPayload{Kind: "file.write", Target: "ns/proj", Path: "a/b.md"}
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	frame, err := json.Marshal(WSMessage{Type: MsgNotify, Payload: raw})
	if err != nil {
		t.Fatalf("marshal frame: %v", err)
	}
	// The discriminator must be on the wire exactly as web-core reads it.
	if !strings.Contains(string(frame), `"type":"NOTIFY"`) {
		t.Errorf("frame %s missing \"type\":\"NOTIFY\"", frame)
	}

	var got WSMessage
	if err := json.Unmarshal(frame, &got); err != nil {
		t.Fatalf("unmarshal frame: %v", err)
	}
	if got.Type != MsgNotify {
		t.Errorf("round-trip type = %q, want %q", got.Type, MsgNotify)
	}
	var gotPayload notifyPayload
	if err := json.Unmarshal(got.Payload, &gotPayload); err != nil {
		t.Fatalf("unmarshal payload: %v", err)
	}
	if gotPayload != payload {
		t.Errorf("round-trip payload = %+v, want %+v", gotPayload, payload)
	}
}

// TestHubAddRemoveLen covers the client-registry lifecycle: Add registers, Remove
// deregisters, Remove of an absent client is a safe no-op. Len needs no live
// connection, so bare Clients suffice here.
func TestHubAddRemoveLen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHubAddRemoveLen")()
	h := NewHub()
	if h.Len() != 0 {
		t.Fatalf("fresh hub Len = %d, want 0", h.Len())
	}
	c1, c2 := &Client{}, &Client{}
	h.Add(c1)
	h.Add(c2)
	if h.Len() != 2 {
		t.Fatalf("after two Adds Len = %d, want 2", h.Len())
	}
	h.Add(c1) // idempotent: same pointer, set semantics
	if h.Len() != 2 {
		t.Fatalf("re-Add of same client Len = %d, want 2", h.Len())
	}
	h.Remove(c1)
	if h.Len() != 1 {
		t.Fatalf("after Remove Len = %d, want 1", h.Len())
	}
	h.Remove(c1) // no-op: already gone
	if h.Len() != 1 {
		t.Fatalf("no-op Remove changed Len to %d, want 1", h.Len())
	}
}

// hubServer stands up an httptest.Server that upgrades each request to a WebSocket,
// captures the connection's scope from the ?scope= query into a session principal
// (the seam authapi.Middleware fills in production), registers the Client in hub,
// and blocks reading until the peer disconnects.
func hubServer(t *testing.T, hub *Hub) *httptest.Server {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := auth.Principal{Name: "u", Email: "u@example.com", Scope: r.URL.Query().Get("scope")}
		r = r.WithContext(auth.WithPrincipal(r.Context(), p))
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		c := NewClient(conn, "ws-test", r)
		hub.Add(c)
		defer hub.Remove(c)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// dialScoped opens a ws connection carrying the given authorization scope.
func dialScoped(t *testing.T, serverURL, scope string) *websocket.Conn {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(serverURL, "http") + "?scope=" + url.QueryEscape(scope)
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("dial (scope %q): %v", scope, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// waitForClients polls until the hub has registered want connections (Add happens
// on the server goroutine after Dial returns, so registration is not synchronous
// with the dial). Fails the test if it does not reach want in time.
func waitForClients(t *testing.T, hub *Hub, want int) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if hub.Len() == want {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("hub registered %d clients, want %d", hub.Len(), want)
}

// expectNoFrame asserts nothing is delivered to conn within the window — the read
// must end in a timeout, not a frame. Used to prove a scoped broadcast was NOT
// delivered to an unauthorized connection.
func expectNoFrame(t *testing.T, conn *websocket.Conn, within time.Duration) {
	t.Helper()
	_ = conn.SetReadDeadline(time.Now().Add(within))
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("expected no frame, but received one (scoped broadcast leaked)")
	} else if ne, ok := err.(net.Error); !ok || !ne.Timeout() {
		t.Fatalf("expected a read timeout (no frame), got %v", err)
	}
}

// TestHubBroadcastToAuthorizedScopesByCanRead is the core authorization test: a
// namespace-bound broadcast reaches only connections whose scope may read that
// namespace, and NOT a connection scoped to a different namespace. This is the
// leak GitCote's PR_STATE_CHANGED had before its CanRead retrofit — the promoted
// default must not reproduce it.
func TestHubBroadcastToAuthorizedScopesByCanRead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHubBroadcastToAuthorizedScopesByCanRead")()
	hub := NewHub()
	srv := hubServer(t, hub)

	super := dialScoped(t, srv.URL, "*")               // reads everything
	readA := dialScoped(t, srv.URL, "namespace:nsA:r") // reads nsA only
	readB := dialScoped(t, srv.URL, "namespace:nsB:r") // reads nsB only
	waitForClients(t, hub, 3)

	hub.BroadcastToAuthorized("nsA", MsgNotify, notifyPayload{Kind: "file.write", Target: "nsA/proj"})

	// super and the nsA-scoped connection must receive it.
	var got notifyPayload
	readUntil(t, super, MsgNotify, &got, 2*time.Second)
	if got.Target != "nsA/proj" {
		t.Errorf("super got target %q, want nsA/proj", got.Target)
	}
	readUntil(t, readA, MsgNotify, nil, 2*time.Second)

	// the nsB-scoped connection must NOT — it cannot read nsA.
	expectNoFrame(t, readB, 500*time.Millisecond)
}

// TestHubBroadcastReachesAll asserts the unscoped Broadcast delivers to every
// connection regardless of scope — the exceptional global-frame path.
func TestHubBroadcastReachesAll(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHubBroadcastReachesAll")()
	hub := NewHub()
	srv := hubServer(t, hub)

	super := dialScoped(t, srv.URL, "*")
	readB := dialScoped(t, srv.URL, "namespace:nsB:r") // cannot read nsA, but Broadcast ignores scope
	waitForClients(t, hub, 2)

	hub.Broadcast(MsgNotify, notifyPayload{Kind: "server.alert", Target: ""})

	readUntil(t, super, MsgNotify, nil, 2*time.Second)
	readUntil(t, readB, MsgNotify, nil, 2*time.Second)
}
