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

// The pin that stood here until 2026-09-07 — a second caller waits for a first on the
// ranking pool, and a caller whose agent has gone is the one that holds it longest — is
// pkg/librarian/llm's now (rank_serial_test.go,
// TestHolds_TheRankingPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt): this package
// holds no ranking client any more, so the one place a second caller demonstrably waits
// for a first is where the role is.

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

// TestHolds_OneSlowFailureCostsTwoGenerations measures what the transport multiplies.
//
// RE-PINNED and RENAMED 2026-09-08. It was
// TestHolds_TheSDKRetryTurnsOneSlowFailureIntoThree, and it asserted THREE attempts on
// the reading that "the SDK's retry policy is Shoka's, unstated": openai-go's default
// MaxRetries is 2, it retries a 5xx, and nothing in this repository had chosen that.
// The measurement was right and the policy was nobody's.
//
// The policy is now chosen, and it is the dispatcher's: ONE further attempt of the same
// request, in the pool's worker, where it is one decision for the three roles and can be
// counted (pool.go, job.exec); the SDKs' own are off (WithMaxRetries(0)). So one Ask
// against a slow, failing backend costs TWO generations, not three, and the finding this
// test exists to record — that a transport multiplies what an abandoned Ask costs — is
// unchanged and now has a number somebody argued.
//
// The name goes because it asserted the opposite of what it now asserts; it is recorded
// here rather than lost, per the directive's §2.
func TestHolds_OneSlowFailureCostsTwoGenerations(t *testing.T) {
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
	require.EqualValues(t, 2, n,
		"the retry policy in force is the dispatcher's one further attempt: %d attempts, not 2. "+
			"Three would mean an SDK's own retries are back inside each of ours; one would mean "+
			"nothing retries at all, and a slow backend's every failure would reach the caller "+
			"on its first refusal", n)
}
