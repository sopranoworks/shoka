package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED. A draft is persisted by the server's own goroutine after the client's write
// returns, and nothing announces it, so the test reads the file until it holds what was
// sent (awaitDraft). The ten seconds is a HANG bound on a goroutine in this process reaching
// os.WriteFile (testspan.InProcessLatency, 81µs under the race detector): a loaded machine
// cannot reach it, only a server that stopped persisting can. The 100ms sleeps this file had
// asserted the file's content after a fixed settle, and a server goroutine that ran later
// than that failed with a missing or stale file.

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
	tempDir, err := os.MkdirTemp("", "shoka-drafting-test-*")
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

	// Persistence is the server's goroutine's, after this write returns.
	expectedPath := filepath.Join(tempDir, "ns1", "proj1", ".drafts", "test.md")
	awaitDraft(t, expectedPath, draftContent)
	conn.Close()

	// Verify file exists on disk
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

	awaitDraft(t, expectedPath, updatedContent)

	// Verify update on disk
	content, err = os.ReadFile(expectedPath)
	assert.NoError(t, err)
	assert.Equal(t, updatedContent, string(content))
}

// awaitDraft reads path until it holds want. A partial write (os.WriteFile truncates, then
// writes) reads as something else and is simply read again.
func awaitDraft(t *testing.T, path, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if b, err := os.ReadFile(path); err == nil && string(b) == want {
			return
		}
		if time.Now().After(deadline) {
			b, err := os.ReadFile(path)
			t.Fatalf("the draft at %s never held %q within 10s (now %q, %v)", path, want, b, err)
		}
		time.Sleep(2 * time.Millisecond)
	}
}
