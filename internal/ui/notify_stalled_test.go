package ui

// A /ws/ui subscriber that reads nothing, with events large enough that its socket fills and
// the server's send to it waits: the publisher, a write to the store and another subscriber go
// on, and the connection is let go once the client leaves.

import (
	"context"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// sendWaiting reports whether some goroutine of this package's is waiting for a socket to take
// more.
func sendWaiting() bool {
	buf := make([]byte, 1<<22)
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "waitWrite") && strings.Contains(g, "internal/ui.") {
			return true
		}
	}
	return false
}

func TestNotifyWS_ASubscriberWithAFullSocketHoldsUpNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNotifyWS_ASubscriberWithAFullSocketHoldsUpNothingElse")()
	m, center := newNotifyManager(t)
	srv := httptest.NewServer(m)
	defer srv.Close()
	silent := dialWS(t, srv.URL)
	defer silent.Close()
	awaitSubscribed(t, silent)

	// DERIVED: ends a run in which a state that must come never does.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// DERIVED: the interval paces the looking; nothing is decided by it.
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	large := strings.Repeat("x", 1<<20)
	for i := 0; !sendWaiting(); i++ {
		require.Less(t, i, 256, "the socket never filled")
		center.Notify("file.write", "ns/proj", large)
		<-look.C
	}

	done := make(chan error, 1)
	go func() {
		for i := 0; i < 200; i++ {
			center.Notify("file.write", "ns/proj", "more")
		}
		if err := m.storage.CreateProject("ns", "proj"); err != nil {
			done <- err
			return
		}
		_, err := m.storage.Write(context.Background(), "", "ns", "proj", "a.md", "x\n", nil)
		done <- err
	}()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-ctx.Done():
		t.Fatal("the publisher or a write waited on a subscriber that reads nothing")
	}

	other := dialWS(t, srv.URL)
	defer other.Close()
	awaitSubscribed(t, other)
	center.Notify("file.write", "ns/proj", "sentinel.md")
	require.NoError(t, other.SetReadDeadline(time.Now().Add(2*time.Minute))) // DERIVED: ends a run in which the frame never comes.
	for {
		_, frame, err := other.ReadMessage()
		require.NoError(t, err, "another subscriber did not receive")
		if strings.Contains(string(frame), "sentinel.md") {
			break
		}
	}

	require.NoError(t, silent.Close())
	for sendWaiting() {
		select {
		case <-ctx.Done():
			t.Fatal("the send to the client that left is still waiting")
		case <-look.C:
		}
	}
}
