package tests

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
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sopranoworks/shoka/internal/drafts"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

func TestDraftingIntegration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDraftingIntegration")()
	tempDir, err := os.MkdirTemp("", "shoka-phase4-test-*")
	assert.NoError(t, err)
	defer os.RemoveAll(tempDir)

	manager, err := drafts.NewManager(tempDir)
	assert.NoError(t, err)

	server := httptest.NewServer(manager)
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/drafts/ns1/proj1?filepath=test.md"

	// 1. First connection: send some draft content
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	assert.NoError(t, err)

	draftContent := "Hello, this is a draft."
	err = conn.WriteMessage(websocket.TextMessage, []byte(draftContent))
	assert.NoError(t, err)

	// Wait a bit for persistence
	time.Sleep(100 * time.Millisecond)
	conn.Close()

	// Verify file exists on disk
	expectedPath := filepath.Join(tempDir, "ns1", "proj1", ".drafts", "test.md")
	content, err := os.ReadFile(expectedPath)
	assert.NoError(t, err)
	assert.Equal(t, draftContent, string(content))

	// 2. Reconnection: should receive the initial content
	conn2, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	assert.NoError(t, err)
	defer conn2.Close()

	_, received, err := conn2.ReadMessage()
	assert.NoError(t, err)
	assert.Equal(t, draftContent, string(received))

	// Update draft
	updatedContent := "Updated draft content."
	err = conn2.WriteMessage(websocket.TextMessage, []byte(updatedContent))
	assert.NoError(t, err)

	time.Sleep(100 * time.Millisecond)

	// Verify update on disk
	content, err = os.ReadFile(expectedPath)
	assert.NoError(t, err)
	assert.Equal(t, updatedContent, string(content))
}
