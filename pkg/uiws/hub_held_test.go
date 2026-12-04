package uiws

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A client that stops reading holds the send to it. Another client still joins.
func TestHub_AClientJoinsWhileAnotherHasStoppedReading(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHub_AClientJoinsWhileAnotherHasStoppedReading")()
	hub := NewHub()
	srv := hubServer(t, hub)
	silent := dialScoped(t, srv.URL, "*") // reads nothing
	waitForClients(t, hub, 1)

	sent := make(chan struct{})
	go func() {
		defer close(sent)
		hub.Broadcast(MsgNotify, notifyPayload{Kind: "file.write", Target: strings.Repeat("x", 32<<20)})
	}()
	// DERIVED: ends the run if the send never comes to wait on the socket.
	arrive, stop := context.WithTimeout(context.Background(), 2*time.Minute)
	defer stop()
	// DERIVED: the interval paces the looking; nothing is decided by it.
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	for !broadcastBlocked() {
		select {
		case <-arrive.Done():
			t.Fatal("the broadcast never came to wait on the socket")
		case <-sent:
			t.Fatal("the broadcast ended: the payload did not fill the socket")
		case <-look.C:
		}
	}

	joined := make(chan struct{})
	go func() { defer close(joined); hub.Add(&Client{}) }()
	// DERIVED: ends the look for an answer. The client does not read, so a join that needs the
	// send to end has none however long it is given.
	given, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case <-joined:
		answered = true
	case <-given.Done():
	}
	_ = silent.Close()
	<-sent
	<-joined
	if !answered {
		t.Error("a client did not join while the broadcast waited on one that had stopped reading")
	}
}

func broadcastBlocked() bool {
	buf := make([]byte, 1<<20)
	for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
		if strings.Contains(g, "(*Hub).Broadcast(") && strings.Contains(g, "waitWrite") {
			return true
		}
	}
	return false
}

// A send to a client that takes nothing ends, the connection with it, and the broadcast goes on.
func TestHub_ASendToAClientThatTakesNothingEnds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHub_ASendToAClientThatTakesNothingEnds")()
	hub := NewHub()
	srv := hubServer(t, hub)
	silent := dialScoped(t, srv.URL, "*") // reads nothing
	defer silent.Close()
	waitForClients(t, hub, 1)
	for _, c := range hub.connected() {
		// CONFIGURED: the client's own wait, shortened so the test sees it pass.
		c.sendWait = 100 * time.Millisecond
	}

	sent := make(chan struct{})
	go func() {
		defer close(sent)
		hub.Broadcast(MsgNotify, notifyPayload{Kind: "file.write", Target: strings.Repeat("x", 32<<20)})
	}()
	select {
	case <-sent:
	// DERIVED: a HANG bound, six hundred times the wait set above.
	case <-time.After(time.Minute / 2):
		t.Fatal("the send to a client that takes nothing did not end")
	}
	waitForClients(t, hub, 0)
}
