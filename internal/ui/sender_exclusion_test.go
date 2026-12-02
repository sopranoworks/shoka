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
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sopranoworks/shoka/internal/drafts"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/uiws"
)

// newSharedCenterManager builds a Manager whose storage and /ws/ui share one
// notification center — the wiring main() uses, and the only configuration in
// which a real write publishes to the connected clients.
func newSharedCenterManager(t *testing.T) (*Manager, storage.StorageService, *notify.Center) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "shoka-ui-sender-*")
	if err != nil {
		t.Fatalf("temp dir: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpDir) })
	center := notify.NewCenter(100)
	s, err := storage.NewFSGitStorageWithOptions(tmpDir, storage.Options{NotifyCenter: center})
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	dm, err := drafts.NewManager(tmpDir)
	if err != nil {
		t.Fatalf("drafts: %v", err)
	}
	return NewManager(s, dm, center), s, center
}

func sendWS(t *testing.T, conn *websocket.Conn, msgType MessageType, payload interface{}) {
	t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}
	data, err := json.Marshal(uiws.WSMessage{Type: msgType, Payload: raw})
	if err != nil {
		t.Fatalf("marshal message: %v", err)
	}
	if err := conn.WriteMessage(websocket.TextMessage, data); err != nil {
		t.Fatalf("write %s: %v", msgType, err)
	}
}

// awaitSubscribed returns once the server has registered each connection's notification
// subscription. ServeHTTP subscribes BEFORE it starts its read loop, so a connection that
// has answered a request has been subscribed: a publish after this cannot be missed. It is
// what the sleeps after dialWS stood in for ("let both subscriptions register") - a guess at
// how long the handler goroutine takes, wrong on a loaded machine and then a lost event.
// The request is a type the manager does not know; any non-NOTIFY frame is the answer.
func awaitSubscribed(t *testing.T, conns ...*websocket.Conn) {
	t.Helper()
	for _, conn := range conns {
		sendWS(t, conn, MessageType("SUBSCRIPTION_BARRIER"), struct{}{})
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			var msg uiws.WSMessage
			if err := conn.ReadJSON(&msg); err != nil {
				t.Fatalf("no answer to the subscription barrier: %v", err)
			}
			if msg.Type != MsgNotify {
				break
			}
		}
		conn.SetReadDeadline(time.Time{})
	}
}

// expectNoNotify reads frames until the deadline and fails if a NOTIFY of the
// given kind+path arrives. Non-NOTIFY frames (e.g. SAVE_ACK on the originating
// connection) are tolerated. A read timeout is the success path.
func expectNoNotify(t *testing.T, conn *websocket.Conn, kind, path string, within time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(within))
	for {
		var msg uiws.WSMessage
		if err := conn.ReadJSON(&msg); err != nil {
			return // timeout / closed: no offending NOTIFY arrived
		}
		if msg.Type != MsgNotify {
			continue
		}
		var ev notify.Event
		if err := json.Unmarshal(msg.Payload, &ev); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if ev.Kind == kind && ev.Path == path {
			t.Fatalf("originator unexpectedly received its own NOTIFY kind=%s path=%s", kind, path)
		}
	}
}

// expectNotify reads frames until it sees a NOTIFY of the given kind+path, or
// fails on timeout.
func expectNotify(t *testing.T, conn *websocket.Conn, kind, path string, within time.Duration) {
	t.Helper()
	conn.SetReadDeadline(time.Now().Add(within))
	for {
		var msg uiws.WSMessage
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("did not receive NOTIFY kind=%s path=%s: %v", kind, path, err)
		}
		if msg.Type != MsgNotify {
			continue
		}
		var ev notify.Event
		if err := json.Unmarshal(msg.Payload, &ev); err != nil {
			t.Fatalf("decode event: %v", err)
		}
		if ev.Kind == kind && ev.Path == path {
			return
		}
	}
}

// TestSenderExclusion_SaveFileNotEchoedToOriginator is the directive's core
// completion criterion: a SAVE_FILE from one /ws/ui connection does not dispatch
// the resulting file.write NOTIFY back to that connection, but does reach others.
func TestSenderExclusion_SaveFileNotEchoedToOriginator(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSenderExclusion_SaveFileNotEchoedToOriginator")()
	m, s, _ := newSharedCenterManager(t)
	if err := s.CreateProject("ns", "proj"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	srv := httptest.NewServer(m)
	defer srv.Close()

	connA := dialWS(t, srv.URL)
	defer connA.Close()
	connB := dialWS(t, srv.URL)
	defer connB.Close()
	awaitSubscribed(t, connA, connB)

	sendWS(t, connA, SaveFile, SaveFilePayload{
		Namespace:   "ns",
		ProjectName: "proj",
		Path:        "self.md",
		Content:     "written by A",
	})

	// B (a different connection) must receive the file.write NOTIFY.
	expectNotify(t, connB, "file.write", "self.md", 2*time.Second)
	// A (the originator) must NOT — only its SAVE_ACK, which expectNoNotify skips.
	expectNoNotify(t, connA, "file.write", "self.md", 500*time.Millisecond)
}

// TestSenderExclusion_CreateProjectNotEchoedToOriginator covers the scope the
// operator expanded the directive to include: a CREATE_PROJECT from one
// connection does not echo project.create back to it, but reaches others.
func TestSenderExclusion_CreateProjectNotEchoedToOriginator(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSenderExclusion_CreateProjectNotEchoedToOriginator")()
	m, _, _ := newSharedCenterManager(t)
	srv := httptest.NewServer(m)
	defer srv.Close()

	connA := dialWS(t, srv.URL)
	defer connA.Close()
	connB := dialWS(t, srv.URL)
	defer connB.Close()
	awaitSubscribed(t, connA, connB)

	sendWS(t, connA, MsgCreateProject, CreateProjectPayload{
		Namespace:   "ns2",
		ProjectName: "fresh",
	})

	// project.create carries an empty path; assert on kind with empty path.
	expectNotify(t, connB, "project.create", "", 2*time.Second)
	expectNoNotify(t, connA, "project.create", "", 500*time.Millisecond)
}

// TestSenderExclusion_MCPWriteReachesAllConnections confirms a write whose sender
// is an MCP session id (never a ws-<seq>) reaches every /ws/ui connection: no
// /ws/ui connection is the originator of an MCP write.
func TestSenderExclusion_MCPWriteReachesAllConnections(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSenderExclusion_MCPWriteReachesAllConnections")()
	m, s, _ := newSharedCenterManager(t)
	if err := s.CreateProject("ns", "proj"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	srv := httptest.NewServer(m)
	defer srv.Close()

	connA := dialWS(t, srv.URL)
	defer connA.Close()
	connB := dialWS(t, srv.URL)
	defer connB.Close()
	awaitSubscribed(t, connA, connB)

	// Simulate the MCP write_file path: a sender that cannot match any ws id.
	ctx := notify.WithSender(context.Background(), "mcp:session-xyz")
	if _, err := s.Write(ctx, "", "ns", "proj", "frommcp.md", "hi", nil); err != nil {
		t.Fatalf("write: %v", err)
	}

	expectNotify(t, connA, "file.write", "frommcp.md", 2*time.Second)
	expectNotify(t, connB, "file.write", "frommcp.md", 2*time.Second)
}

// TestSenderExclusion_LegacyNoSenderReachesAll confirms the backward-compatible
// path: a write with no sender on its context (the legacy non-ctx wrappers /
// background reconciliation) dispatches to every connection.
func TestSenderExclusion_LegacyNoSenderReachesAll(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSenderExclusion_LegacyNoSenderReachesAll")()
	m, s, _ := newSharedCenterManager(t)
	if err := s.CreateProject("ns", "proj"); err != nil {
		t.Fatalf("create project: %v", err)
	}
	srv := httptest.NewServer(m)
	defer srv.Close()

	connA := dialWS(t, srv.URL)
	defer connA.Close()
	connB := dialWS(t, srv.URL)
	defer connB.Close()
	awaitSubscribed(t, connA, connB)

	// context.Background() carries no sender → dispatch to all.
	if _, err := s.Write(context.Background(), "", "ns", "proj", "legacy.md", "x", nil); err != nil {
		t.Fatalf("write: %v", err)
	}

	expectNotify(t, connA, "file.write", "legacy.md", 2*time.Second)
	expectNotify(t, connB, "file.write", "legacy.md", 2*time.Second)
}
