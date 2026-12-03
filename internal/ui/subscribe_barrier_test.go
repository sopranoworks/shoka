package ui

import (
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The window the old tests guessed at: after the upgrade and before SubscribeAs a published
// event reaches nobody. The seam holds exactly that window.
//
// OLD SHAPE (dial, sleep, publish): with the handler held the sleep ends, the event is
// published to no subscriber and is gone for good - released afterwards, the connection never
// receives it. That is the loss a loaded machine produced, made certain.
// NEW SHAPE (awaitSubscribed): cannot return while the handler is held, and once it returns a
// publish reaches the connection.

func TestSubscribeWindow_AnEventPublishedBeforeSubscribeIsLost(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSubscribeWindow_AnEventPublishedBeforeSubscribeIsLost")()
	m, center := newNotifyManager(t)
	release := make(chan struct{})
	m.holdBeforeSubscribe = func() { <-release }
	srv := httptest.NewServer(m)
	defer srv.Close()

	conn := dialWS(t, srv.URL)
	defer conn.Close()
	// DERIVED: decides nothing. The handler is held on a channel, so any length gives the
	// same verdict; it stands for the guess earlier tests made.
	time.Sleep(50 * time.Millisecond)
	center.Notify("file.write", "ns/proj", "lost.md")
	close(release)

	// The handler subscribes now; the event published before it is not delivered.
	awaitSubscribed(t, conn)
	expectNoNotify(t, conn, "file.write", "lost.md", 300*time.Millisecond)
}

func TestSubscribeWindow_AwaitSubscribedWaitsForTheSubscription(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSubscribeWindow_AwaitSubscribedWaitsForTheSubscription")()
	m, center := newNotifyManager(t)
	release := make(chan struct{})
	m.holdBeforeSubscribe = func() { <-release }
	srv := httptest.NewServer(m)
	defer srv.Close()

	conn := dialWS(t, srv.URL)
	defer conn.Close()

	returned := make(chan struct{})
	go func() {
		awaitSubscribed(t, conn)
		close(returned)
	}()
	select {
	case <-returned:
		t.Fatal("awaitSubscribed returned while the handler was held before SubscribeAs")
	// DERIVED: not a ceiling on anything. The handler cannot answer while it is held, so this
	// is only how long a wait that does not wait for it is given to show itself.
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	select {
	case <-returned:
	case <-time.After(5 * time.Second): // DERIVED: a hang bound; the handler has been released
		t.Fatal("awaitSubscribed did not return after the handler was released")
	}
	center.Notify("file.write", "ns/proj", "kept.md")
	expectNotify(t, conn, "file.write", "kept.md", 2*time.Second)
}
