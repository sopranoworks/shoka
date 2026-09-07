package librarian

// What a generation holds while nobody is waiting for it.
//
// pkg/mcpserve/disconnect_test.go establishes the premise these measure against: a
// caller that hangs up, or that simply stops reading, does NOT close the tool
// handler's context. Only MCP's own cancellation notification does. So a generation
// whose agent has given up keeps running with a live context, and the question is
// what it occupies while it does.
//
// The backend here is a stand-in that sleeps to order. That is deliberate and not a
// convenience: queueing is a timing question, and a controlled sleep measures it
// exactly, where a real model would measure the model. Nothing in this file touches
// an inference server.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/stretchr/testify/require"
)

// slowBackend is an OpenAI-compatible stand-in that answers in one round-trip after
// a controlled delay, recording when each request arrived and when it was answered.
type slowBackend struct {
	srv *httptest.Server

	mu       sync.Mutex
	arrivals []time.Time
	answers  []time.Time

	// hold, when non-nil, is closed by the test to release every in-flight request
	// at once; delay is used when hold is nil.
	hold  chan struct{}
	delay time.Duration

	// gate, when non-nil, receives once per arrival before the request is served.
	gate chan struct{}
}

func newSlowBackend(t *testing.T, delay time.Duration) *slowBackend {
	t.Helper()
	b := &slowBackend{delay: delay}
	b.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b.mu.Lock()
		b.arrivals = append(b.arrivals, time.Now())
		b.mu.Unlock()
		if b.gate != nil {
			b.gate <- struct{}{}
		}
		if b.hold != nil {
			<-b.hold
		} else {
			time.Sleep(b.delay)
		}
		b.mu.Lock()
		b.answers = append(b.answers, time.Now())
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chatcmpl-slow", "object": "chat.completion", "model": "stand-in",
			"choices": []any{map[string]any{
				"index": 0, "finish_reason": "stop",
				"message": map[string]any{"role": "assistant", "content": "the answer is 42"},
			}},
		})
	}))
	t.Cleanup(b.srv.Close)
	return b
}

func (b *slowBackend) counts() (int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.arrivals), len(b.answers)
}

// librarian builds ONE librarian on this backend. Production holds one — the client
// is swapped only on a config reload — so a measurement that built a fresh client per
// call would be measuring its own fixture's connection pools.
func (b *slowBackend) librarian(t *testing.T) *Librarian {
	t.Helper()
	client, err := llm.NewClient(llm.LLMConfig{
		Provider: llm.ProviderOpenAI,
		BaseURL:  b.srv.URL + "/v1",
		Model:    theModelName,
	})
	require.NoError(t, err)
	return New(client, 6)
}

// ask runs one question through lib against a fresh fixture corpus.
func ask(t *testing.T, ctx context.Context, lib *Librarian) (Result, error) {
	t.Helper()
	root, ignore, _ := fixtureCorpus(t)
	return lib.Ask(ctx, Request{
		Question:       "what is the answer?",
		Root:           root,
		IgnorePatterns: ignore,
	})
}

// TestHolds_NothingInTheLibrarianQueuesASecondGeneration answers the first half of
// "does a second call wait?" for pkg/librarian's own loop. It is deliberately not a
// threshold on elapsed time: the backend refuses to answer either request until BOTH
// have arrived, so the test can only finish if the two overlap.
//
// Since 2026-09-07 the chat client is a door onto the chat pool (pkg/librarian/llm,
// chat.go), whose default admits exactly this: a second client's generation beside a
// running one. A THIRD would wait in the pool — that is the bound's whole purpose, and
// llm.TestTheChatBoundIsTheSettingAndTwoClientsShareIt pins it; this pin still holds
// what it held, that the second is not queued behind the first.
func TestHolds_NothingInTheLibrarianQueuesASecondGeneration(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "stand-in-placeholder")
	b := newSlowBackend(t, 0)
	b.hold = make(chan struct{})
	b.gate = make(chan struct{}, 2)

	lib := b.librarian(t)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = ask(t, context.Background(), lib)
		}()
	}

	// Both must reach the backend before either is answered.
	deadline := time.After(10 * time.Second)
	for i := range 2 {
		select {
		case <-b.gate:
		case <-deadline:
			arrived, _ := b.counts()
			t.Fatalf("only %d of 2 concurrent generations reached the backend before the "+
				"deadline (waiting for arrival %d). Something now serialises generations "+
				"inside this process; find it and say so, because it decides how long one "+
				"abandoned call blocks the next agent", arrived, i+1)
		}
	}
	close(b.hold)
	wg.Wait()
	for i, err := range errs {
		require.NoError(t, err, "concurrent Ask %d", i)
	}
}

// TestHolds_TheRerankPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt names the one
// place in this package where a second caller demonstrably waits for a first, and
// shows that a caller whose agent has gone is exactly the caller that holds it
// longest: a ranking is one job on the rerank pool (pkg/librarian/llm, ranking.go),
// the pool's one worker is held for the whole of it, an abandoned call's context is
// not done so nothing ends it early — and a second ranking waits in the pool's queue,
// which its own context CAN end.
//
// Until 2026-09-07 this pinned `rerankGate`, a process-wide one-place channel, and it
// held the gate directly; that is gone, so the held ranking is a real one whose first
// pair the stand-in holds.
func TestHolds_TheRerankPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt(t *testing.T) {
	s := newHoldingRerankServer(t)
	ce := s.encoder()

	// The abandoned ranking: its caller is gone but its context is alive, so nothing
	// releases the worker early.
	abandoned := make(chan error, 1)
	go func() {
		_, err := ce.Rerank(context.Background(), "q", []string{"abandoned"})
		abandoned <- err
	}()
	if ev := s.next(t); !ev.enter || ev.doc != "abandoned" {
		t.Fatalf("expected the abandoned ranking's pair to enter, got %+v", ev)
	}

	// A second agent's ranking, with a live context of its own: it waits.
	entered := make(chan time.Time, 1)
	go func() {
		start := time.Now()
		_, _ = ce.Rerank(context.Background(), "q", []string{"second"})
		entered <- start
	}()
	select {
	case ev := <-s.events:
		t.Fatalf("a second ranking reached the endpoint while the first still held the worker (%+v). "+
			"If the pool has stopped serialising, pkg/librarian/llm/ranking.go's whole argument "+
			"about two rankings sharing one decode no longer holds", ev)
	case <-time.After(200 * time.Millisecond):
	}

	// A third, whose context ends while it waits: it leaves at once, and was never sent.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ce.Rerank(ctx, "q", []string{"third"})
	require.ErrorIs(t, err, context.Canceled)
	require.Contains(t, err.Error(), "ranking abandoned by its caller")

	held := 200 * time.Millisecond
	// Release the abandoned ranking's pair and its re-read; the second then enters.
	for i := 0; i < 2; i++ {
		s.release <- struct{}{}
		if ev := s.next(t); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
		if ev := s.next(t); !ev.enter {
			t.Fatalf("expected an entry, got %+v", ev)
		}
	}
	require.NoError(t, <-abandoned)
	select {
	case start := <-entered:
		t.Fatalf("the second ranking returned before its pairs were released (waited %v)", time.Since(start))
	default:
	}
	for i := 0; i < 2; i++ {
		s.release <- struct{}{}
		if ev := s.next(t); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
		if i == 0 {
			if ev := s.next(t); !ev.enter {
				t.Fatalf("expected the re-read to enter, got %+v", ev)
			}
		}
	}
	select {
	case start := <-entered:
		t.Logf("second ranking waited %v for a worker held by a caller that had gone (held ~%v)",
			time.Since(start).Round(time.Millisecond), held)
	case <-time.After(5 * time.Second):
		t.Fatalf("the second ranking never completed after the first was released")
	}
}

// TestHolds_ADeadContextStopsTheLoopBeforeItsNextStep answers "does the loop take
// its next step after its context is dead?".
func TestHolds_ADeadContextStopsTheLoopBeforeItsNextStep(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "stand-in-placeholder")
	b := newSlowBackend(t, 0)
	b.hold = make(chan struct{})
	b.gate = make(chan struct{}, 4)

	lib := b.librarian(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := ask(t, ctx, lib)
		done <- err
	}()

	<-b.gate // the first generation has reached the backend
	cancel()
	close(b.hold)

	select {
	case err := <-done:
		require.Error(t, err, "Ask returned no error though its context was cancelled mid-call")
	case <-time.After(10 * time.Second):
		t.Fatalf("Ask did not return within 10s of its context being cancelled")
	}

	// Give a loop that ignored its context time to issue another round-trip.
	time.Sleep(200 * time.Millisecond)
	arrived, _ := b.counts()
	require.Equal(t, 1, arrived,
		"the loop issued %d requests after its context was cancelled at the first. A dead "+
			"context must stop the loop, not merely fail the request in flight", arrived-1)
}

// TestHolds_AnAbandonedAskRunsToCompletionAndLeavesNothing measures the other side of
// the same question, and it is the one that matters: a caller that has GONE has not
// cancelled anything (see pkg/mcpserve/disconnect_test.go), so its context is alive
// and the loop keeps going. What it leaves behind, once it finishes, is nothing.
//
// The baseline is taken AFTER one abandoned call rather than before, because the
// first call through a backend creates the fixed cost of having one — a listener, a
// connection, the transport's read and write loops — and that cost is not a leak. The
// question is whether each FURTHER abandoned call adds to it.
func TestHolds_AnAbandonedAskRunsToCompletionAndLeavesNothing(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "stand-in-placeholder")

	settle := func() int {
		var n int
		for range 20 {
			runtime.GC()
			time.Sleep(20 * time.Millisecond)
			n = runtime.NumGoroutine()
		}
		return n
	}

	b := newSlowBackend(t, 50*time.Millisecond)
	lib := b.librarian(t)
	// Nobody waits for these: the result is dropped on the floor, exactly as it is
	// when the agent that asked has moved on.
	abandon := func() {
		done := make(chan struct{})
		go func() {
			defer close(done)
			_, err := ask(t, context.Background(), lib)
			require.NoError(t, err)
		}()
		<-done
	}

	abandon()
	baseline := settle()

	const more = 4
	for range more {
		abandon()
	}
	after := settle()

	arrived, answered := b.counts()
	require.Equal(t, 1+more, arrived)
	require.Equal(t, 1+more, answered)
	t.Logf("%d abandoned Asks each ran to completion (%d requests issued, %d answered) with "+
		"no caller reading any result", 1+more, arrived, answered)
	t.Logf("goroutines: %d after the first abandoned call, %d after %d more", baseline, after, more)
	require.LessOrEqual(t, after, baseline+2,
		"%d further abandoned calls left %d extra goroutines behind. The finding this file "+
			"records is that an abandoned generation costs its RUN, not a leak; a leak would "+
			"be a different defect and must not be filed under this one", more, after-baseline)
}

// TestHolds_TheSDKRetryTurnsOneSlowFailureIntoThree measures what the transport
// multiplies. The SDK's default MaxRetries is 2 — three attempts — and it retries a
// 5xx, so a backend that is slow AND failing costs three generations for one Ask.
func TestHolds_TheSDKRetryTurnsOneSlowFailureIntoThree(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "stand-in-placeholder")

	var attempts atomic.Int32
	const perAttempt = 120 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		attempts.Add(1)
		time.Sleep(perAttempt) // the generation the backend performs before giving up
		http.Error(w, `{"error":{"message":"overloaded"}}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(srv.Close)

	client, err := llm.NewClient(llm.LLMConfig{
		Provider: llm.ProviderOpenAI,
		BaseURL:  srv.URL + "/v1",
		Model:    theModelName,
	})
	require.NoError(t, err)
	start := time.Now()
	_, askErr := ask(t, context.Background(), New(client, 6))
	elapsed := time.Since(start)
	require.Error(t, askErr)

	n := attempts.Load()
	t.Logf("one Ask against a slow, failing backend cost %d backend attempts in %v "+
		"(%v of backend work each)", n, elapsed.Round(time.Millisecond), perAttempt)
	require.EqualValues(t, 3, n,
		"the SDK's retry policy is Shoka's, unstated: %d attempts, not the 3 measured. If "+
			"this changed, the cost of one abandoned Ask changed with it", n)
}
