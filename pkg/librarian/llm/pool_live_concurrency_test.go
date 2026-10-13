package llm

// TestASecondRealCallerIsNotChargedForTheFirstsFailure is open.md item EP's own residual
// gap, closed with real concurrency rather than the sequential stand-in
// TestAJobThatFailsTwiceDoesNotMakeTheNextCallerWaitACeiling already proves the mechanism
// with: that test calls A, waits for it to fully resolve, THEN calls B — one caller after
// another, never two at once. This drives two GENUINE callers through the real pool at the
// same time, with real net/http round trips against a real (loopback) server: caller A is
// still occupying the pool's one slot, mid-failure, when caller B is submitted, and B's own
// bound is what is measured against — not a stand-in's manually-pumped channel.

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestASecondRealCallerIsNotChargedForTheFirstsFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestASecondRealCallerIsNotChargedForTheFirstsFailure")()
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")

	const aCeiling = 300 * time.Millisecond
	const bCeiling = 5 * time.Second

	// The FIRST request this server sees (caller A's) hangs until ITS OWN caller gives
	// up — a real ceiling firing on a real, in-flight HTTP request, not a synthetic
	// error handed to a stand-in. Every request after it (caller B's) is answered at
	// once, so B's own wait is measured against the pool's queue and ceiling, not
	// against the server.
	var seen atomic.Int64
	firstArrived := make(chan struct{})
	var closeOnce int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		n := seen.Add(1)
		if n == 1 {
			if atomic.CompareAndSwapInt32(&closeOnce, 0, 1) {
				close(firstArrived)
			}
			<-r.Context().Done()
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"chatcmpl-b","object":"chat.completion","model":"m",
			"choices":[{"index":0,"message":{"role":"assistant","content":"pong"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(srv.Close)

	// Two independent doors onto the SAME pool: chatPool is process-wide (chat.go), so
	// both clients share its one slot (InFlight: 1) and its holding state, exactly as
	// two real callers of the same deployment's chat role would. Different ceilings on
	// purpose — A's is short so this test finishes quickly and deterministically; B's
	// is the caller's own generous budget, which is what proves B is bounded by ITS OWN
	// ceiling and not by A's.
	a, err := NewClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", InFlight: 1, RequestTimeout: aCeiling})
	if err != nil {
		t.Fatalf("client A: %v", err)
	}
	t.Cleanup(func() { _ = a.(io.Closer).Close() })
	b, err := NewClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", InFlight: 1, RequestTimeout: bCeiling})
	if err != nil {
		t.Fatalf("client B: %v", err)
	}
	t.Cleanup(func() { _ = b.(io.Closer).Close() })

	msg := func() CreateMessageParams {
		return CreateMessageParams{Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "q"}}}}}
	}

	aDone := make(chan error, 1)
	go func() {
		_, aErr := a.CreateMessage(context.Background(), msg())
		aDone <- aErr
	}()

	// B is submitted the moment A's request has genuinely reached the server — A is
	// occupying the pool's one slot, mid-failure, exactly the concurrency EP's own text
	// says no harness in the tree drives.
	select {
	case <-firstArrived:
	// DERIVED: a hang bound against a loopback server of this test's own: A's request reaches it in milliseconds,
	// so reaching the bound means it never arrived and the test fails.
	case <-time.After(10 * time.Second):
		t.Fatal("caller A's request never reached the server")
	}

	bStart := time.Now()
	_, bErr := b.CreateMessage(context.Background(), msg())
	bWaited := time.Since(bStart)

	var aErr error
	select {
	case aErr = <-aDone:
	// DERIVED: a hang bound against the loopback server's failure of A; B's wait is measured above and A resolving
	// is bounded by the pool's own ceiling, so this only stops a stuck test.
	case <-time.After(10 * time.Second):
		t.Fatal("caller A never resolved")
	}

	var ce *ceilingExceeded
	if !errors.As(aErr, &ce) {
		t.Fatalf("caller A: expected a ceiling expiry, got %T: %v", aErr, aErr)
	}
	if read, _ := serviceOf(aErr); read != endpointNotServing {
		t.Fatalf("caller A's ceiling firing must be measured as the endpoint not serving; read as %v", read)
	}

	if bErr != nil {
		t.Fatalf("caller B: %v (waited %s)", bErr, bWaited.Round(time.Millisecond))
	}
	if bWaited >= bCeiling {
		t.Fatalf("caller B waited %s against its own %s ceiling: it paid for more than its own budget", bWaited.Round(time.Millisecond), bCeiling)
	}
	// The real number this proves: B's wait is bounded by A's (short) ceiling plus a
	// fast local round trip, not by B's own (long) ceiling and not unbounded.
	if bWaited >= 2*aCeiling {
		t.Fatalf("caller B waited %s to be served after A's %s ceiling freed the slot — it is paying for A's failure, not just queueing behind it",
			bWaited.Round(time.Millisecond), aCeiling)
	}
	t.Logf("A failed (ceiling fired) after occupying the one slot; B, queued concurrently behind it with its own %s "+
		"ceiling, was served in %s — bounded by A's %s ceiling and a fast round trip, not by B's own ceiling and not by A's failure.",
		bCeiling, bWaited.Round(time.Millisecond), aCeiling)
}
