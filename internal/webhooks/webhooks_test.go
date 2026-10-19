package webhooks

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED. The fifteen-second `time.After` is a HANG bound on Emit/Wait returning while a
// webhook endpoint is failing. Underneath it are the notifier's own already-bounded parts: an
// http.Client.Timeout of 10s per attempt and a retry whose backoff starts at 200ms — so what
// this bounds is the claim that Emit does NOT block on any of it. Fifteen seconds is above
// one attempt's ceiling and far below the whole retry sequence, which is what makes the
// assertion sharp: if Emit were blocking, this fires. It has never fired in a recorded run.

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestEmit_DeliversToSubscribedHook(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmit_DeliversToSubscribedHook")()
	type received struct {
		body []byte
		sig  string
	}
	ch := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		ch <- received{body: b, sig: r.Header.Get("X-Shoka-Signature")}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := New([]Config{{Name: "t", URL: srv.URL, Events: []string{"file_written"}}})
	n.Emit(Event{Event: "file_written", Namespace: "ns", Project: "p", Path: "a.md", CommitHash: "abc", Timestamp: time.Now()})
	n.Wait()

	select {
	case got := <-ch:
		var ev Event
		if err := json.Unmarshal(got.body, &ev); err != nil {
			t.Fatalf("bad json: %v", err)
		}
		if ev.Event != "file_written" || ev.Namespace != "ns" || ev.Project != "p" || ev.Path != "a.md" || ev.CommitHash != "abc" {
			t.Fatalf("unexpected payload: %+v", ev)
		}
		if got.sig != "" {
			t.Fatalf("expected no signature without secret, got %q", got.sig)
		}
	default:
		t.Fatal("webhook was not delivered")
	}
}

func TestEmit_Signature(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmit_Signature")()
	var mu sync.Mutex
	var body []byte
	var sig string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		body, _ = io.ReadAll(r.Body)
		sig = r.Header.Get("X-Shoka-Signature")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	secret := "s3cr3t"
	n := New([]Config{{URL: srv.URL, Events: []string{"file_written"}, Secret: secret}})
	n.Emit(Event{Event: "file_written", Namespace: "ns", Project: "p", Timestamp: time.Now()})
	n.Wait()

	mu.Lock()
	defer mu.Unlock()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	if sig != want {
		t.Fatalf("signature = %q, want %q", sig, want)
	}
}

func TestEmit_OnlySubscribedEvents(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmit_OnlySubscribedEvents")()
	var count int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&count, 1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	n := New([]Config{{URL: srv.URL, Events: []string{"file_deleted"}}})
	n.Emit(Event{Event: "file_written", Namespace: "ns", Project: "p", Timestamp: time.Now()})
	n.Wait()

	if c := atomic.LoadInt32(&count); c != 0 {
		t.Fatalf("expected no delivery for unsubscribed event, got %d", c)
	}
}

func TestEmit_FailureDoesNotBlockOrPanic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmit_FailureDoesNotBlockOrPanic")()
	// Connection-refused URL; delivery must fail quietly without blocking Wait.
	testspan.Repeatable(t, "TestEmit_FailureDoesNotBlockOrPanic", func() {
		n := New([]Config{{URL: "http://127.0.0.1:1/nope", Events: []string{"file_written"}}})
		done := make(chan struct{})
		go func() {
			n.Emit(Event{Event: "file_written", Namespace: "ns", Project: "p", Timestamp: time.Now()})
			n.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			t.Fatal("Emit/Wait blocked on a failing webhook")
		}
	})
}

// TestEmit_ARelocationDeliversItsOrigin is the delivered BODY, over the wire, for the two
// halves of the rule: a relocation names where it came from, and an event that relocates
// nothing serializes exactly as it did before the fields existed.
//
// The bytes are compared and not unmarshalled into a struct: a subscriber parses bytes,
// and "the key is absent" is a fact about them that a round-trip through this package's
// own type cannot express.
func TestEmit_ARelocationDeliversItsOrigin(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmit_ARelocationDeliversItsOrigin")()
	bodies := make(chan []byte, 2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies <- b
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	at := time.Date(2026, 8, 20, 11, 22, 33, 44, time.UTC)
	n := New([]Config{{Name: "t", URL: srv.URL, Events: []string{"project_moved", "project_created"}}})

	n.Emit(Event{Event: "project_moved", Namespace: "newns", Project: "proj",
		OldNamespace: "oldns", OldProject: "proj", Timestamp: at})
	n.Wait()
	select {
	case got := <-bodies:
		want := `{"event":"project_moved","namespace":"newns","project":"proj","timestamp":"2026-08-20T11:22:33.000000044Z","old_namespace":"oldns","old_project":"proj"}`
		if string(got) != want {
			t.Fatalf("project_moved body:\n got %s\nwant %s", got, want)
		}
	default:
		t.Fatal("project_moved was not delivered")
	}

	n.Emit(Event{Event: "project_created", Namespace: "ns", Project: "proj", Timestamp: at})
	n.Wait()
	select {
	case got := <-bodies:
		// Byte for byte what the six-field body produced: an event that relocates
		// nothing carries no origin, and the two keys are absent rather than empty.
		want := `{"event":"project_created","namespace":"ns","project":"proj","timestamp":"2026-08-20T11:22:33.000000044Z"}`
		if string(got) != want {
			t.Fatalf("project_created body:\n got %s\nwant %s", got, want)
		}
	default:
		t.Fatal("project_created was not delivered")
	}
}
