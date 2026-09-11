package llm

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the five- and ten-second `time.After` in a select. Both are HANG bounds on an
// in-process handoff whose worst measured latency is testspan.InProcessLatency (81µs, under
// the race detector): ten seconds is 123,000 times it and five is 61,000 times it. Neither
// has been reached in a recorded run. The two values differ only because the tree grew them
// separately; either is far enough above the thing it bounds that the difference cannot
// matter, and neither is tuned.
//
// NOT A CEILING — the 200ms `time.After` that follows a negative check, and the
// one-millisecond sleep inside the overlap stand-in. The first is how long the test is
// willing to say "this did not happen", the second is the overlap the test is ABOUT. Both
// are part of the subject, not bounds on it.

// One pair per request removed the co-tenancy the cross-encoder client CREATED inside a
// request. It did not remove the co-tenancy this process creates BETWEEN its own
// concurrent rankings: two rankings in flight occupy two slots, and llama-server fills one
// batch from every slot that is processing. These pin what closes that: a ranking is ONE
// JOB on the ranking pool (ranking.go), the pool is the process's and shared by every
// ranker, and at the cross-encoder provider's default of one the endpoint never sees two
// of this process's rankings at once. Carried from pkg/librarian/crossencoder_serial_test.go
// on 2026-09-07, when the role moved here.
//
// Every assertion here is on a RECORDING of what the endpoint saw, never on elapsed time.
// A timing-based test would pass on a slow machine for the wrong reason.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overlapServer answers /v1/rerank and records what it saw: how many requests were inside
// the handler at once, and the arrival order of the documents. The handler pauses briefly
// while it holds the count; that pause is NOT what any assertion reads — it only widens
// the window in which a second request would be visible.
type overlapServer struct {
	*httptest.Server
	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	arrivals    []string
}

const overlapWiden = time.Millisecond

func newOverlapServer(t *testing.T) *overlapServer {
	t.Helper()
	s := &overlapServer{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		doc := ""
		if docs, ok := body["documents"].([]any); ok && len(docs) == 1 {
			doc, _ = docs[0].(string)
		}

		s.mu.Lock()
		s.inFlight++
		if s.inFlight > s.maxInFlight {
			s.maxInFlight = s.inFlight
		}
		s.arrivals = append(s.arrivals, doc)
		s.mu.Unlock()

		time.Sleep(overlapWiden)

		s.mu.Lock()
		s.inFlight--
		s.mu.Unlock()

		w.Header().Set("Content-Type", "application/json")
		// A constant score, so the verification re-read always agrees and the ranking is
		// never refused for a reason this test is not about.
		_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.5}]}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *overlapServer) ranker(t *testing.T) Ranker {
	t.Helper()
	return crossEncoderAt(t, s.URL+"/v1/rerank", "")
}

func (s *overlapServer) recorded() (int, []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.maxInFlight, append([]string(nil), s.arrivals...)
}

// holdEvent is one crossing of the holding server's door: enter is true on the way in.
type holdEvent struct {
	doc   string
	enter bool
}

// holdingRerankServer answers /v1/rerank and HOLDS every request until the test releases
// it, reporting each entry and exit over one channel to the test's goroutine, so that
// what is inside the endpoint at once is decided by the test and not by timing.
type holdingRerankServer struct {
	*httptest.Server
	events  chan holdEvent
	release chan struct{}
}

func newHoldingRerankServer(t *testing.T) *holdingRerankServer {
	t.Helper()
	s := &holdingRerankServer{events: make(chan holdEvent), release: make(chan struct{})}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		doc := ""
		if docs, ok := body["documents"].([]any); ok && len(docs) == 1 {
			doc, _ = docs[0].(string)
		}
		s.events <- holdEvent{doc: doc, enter: true}
		select {
		case <-s.release:
		case <-r.Context().Done():
			s.events <- holdEvent{doc: doc, enter: false}
			return
		}
		s.events <- holdEvent{doc: doc, enter: false}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"index":0,"relevance_score":0.5}]}`))
	}))
	t.Cleanup(s.Close)
	return s
}

func (s *holdingRerankServer) ranker(t *testing.T) Ranker {
	t.Helper()
	return crossEncoderAt(t, s.URL+"/v1/rerank", "")
}

func (s *holdingRerankServer) next(t *testing.T) holdEvent {
	t.Helper()
	select {
	case ev := <-s.events:
		return ev
	case <-time.After(10 * time.Second):
		t.Fatalf("no event for 10s")
		return holdEvent{}
	}
}

// rankingPassages names every passage of ranking k with the same prefix, so the arrival
// log can be read back as "which ranking was this request part of".
func rankingPassages(k, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("r%02d/passage %d", k, i)
	}
	return out
}

func rankingOf(doc string) string {
	if i := strings.IndexByte(doc, '/'); i >= 0 {
		return doc[:i]
	}
	return doc
}

// TestCrossEncoder_ConcurrentRankingsDoNotOverlap is the requirement in one line: however
// many callers a process has, the judge is never asked to score two of this process's
// pairs at once — through NewRanker at the cross-encoder provider's default.
func TestCrossEncoder_ConcurrentRankingsDoNotOverlap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_ConcurrentRankingsDoNotOverlap")()
	s := newOverlapServer(t)
	ce := s.ranker(t)

	var wg sync.WaitGroup
	for k := 0; k < 6; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			_, err := ce.Rerank(context.Background(), "q", rankingPassages(k, 3))
			assert.NoError(t, err)
		}(k)
	}
	wg.Wait()

	maxInFlight, arrivals := s.recorded()
	assert.Equal(t, 1, maxInFlight, "two rerank requests were inside the endpoint at once")
	assert.Len(t, arrivals, 6*4)
}

// TestCrossEncoder_ARankingIsIssuedAsOneUninterruptedRun: requests could take strict
// turns and still interleave ranking A's pairs with ranking B's. They must not — in
// particular the verification re-read must not be separated from the reading it
// verifies. This is the pin of "a ranking is one job".
func TestCrossEncoder_ARankingIsIssuedAsOneUninterruptedRun(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_ARankingIsIssuedAsOneUninterruptedRun")()
	s := newOverlapServer(t)
	ce := s.ranker(t)

	var wg sync.WaitGroup
	for k := 0; k < 5; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			_, err := ce.Rerank(context.Background(), "q", rankingPassages(k, 4))
			assert.NoError(t, err)
		}(k)
	}
	wg.Wait()

	_, arrivals := s.recorded()
	require.Len(t, arrivals, 5*5) // 5 rankings x (4 pairs + 1 re-read)

	seen := map[string]bool{}
	current := ""
	runLen := 0
	for _, doc := range arrivals {
		r := rankingOf(doc)
		if r == current {
			runLen++
			continue
		}
		require.Falsef(t, seen[r], "ranking %s was resumed after another ranking's requests: %v", r, arrivals)
		if current != "" {
			require.Equalf(t, 5, runLen, "ranking %s was interrupted after %d requests: %v", current, runLen, arrivals)
		}
		seen[r] = true
		current = r
		runLen = 1
	}
	require.Equal(t, 5, runLen, "the last ranking was cut short: %v", arrivals)
	require.Len(t, seen, 5)

	for i := 4; i < len(arrivals); i += 5 {
		require.Equal(t, arrivals[i-4], arrivals[i], "the re-read did not close its own ranking's run")
	}
}

// TestCrossEncoder_TwoRankersShareThePool pins the decision that the pool is the process's
// and not a ranker's: more than one ranker exists in a real process (the server builds
// one per application; the benchmark runner builds one to canonicalise the judge and
// another for the librarian), and two of them pointed at one judge are exactly the case
// a per-instance bound would wave through.
func TestCrossEncoder_TwoRankersShareThePool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_TwoRankersShareThePool")()
	s := newOverlapServer(t)
	first, second := s.ranker(t), s.ranker(t)
	require.NotSame(t, first, second)

	var wg sync.WaitGroup
	for k, ce := range []Ranker{first, second, first, second} {
		wg.Add(1)
		go func(k int, ce Ranker) {
			defer wg.Done()
			_, err := ce.Rerank(context.Background(), "q", rankingPassages(k, 2))
			assert.NoError(t, err)
		}(k, ce)
	}
	wg.Wait()

	maxInFlight, arrivals := s.recorded()
	assert.Equal(t, 1, maxInFlight, "two ranker instances issued rerank requests at the same time")
	assert.Len(t, arrivals, 4*3)
}

// TestCrossEncoder_InFlightReachesThePool is the setting's wiring for this role: a ranker
// built with InFlight n has at most n rankings inside the endpoint at once — exactly n at
// the peak, and never n+1 — and one built without it has the provider's default, one.
//
// RE-PINNED 2026-09-10. It used to assert that n rankings were inside FROM THE FIRST,
// because the pool ran at the configured number from its first request. The number is now
// a ceiling and the level starts at one, rising by one per ranking the endpoint SERVES
// while the level is what holds work back (pool.go). So the first ranking is alone —
// asserted here and not asserted before — and n is reached over the run.
//
// The unit is worth stating: this provider issues one pair per request plus a verification
// re-read, all inside ONE job, so what the level counts is RANKINGS and what the server
// sees is requests. The two coincide while each ranking is sequential, which it is.
func TestCrossEncoder_InFlightReachesThePool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_InFlightReachesThePool")()
	s := newHoldingRerankServer(t)
	const set = 3
	t.Setenv(RerankKeyEnv, "")
	ce := mustRanker(t, LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: s.URL + "/v1/rerank", InFlight: set})

	var wg sync.WaitGroup
	const rankings = 6
	for k := 0; k < rankings; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			_, err := ce.Rerank(context.Background(), "q", rankingPassages(k, 1))
			assert.NoError(t, err)
		}(k)
	}

	// The first ranking is alone: nothing has been shown about the endpoint yet.
	if ev := s.next(t); !ev.enter {
		t.Fatalf("expected an entry, got %+v", ev)
	}
	select {
	case ev := <-s.events:
		t.Fatalf("a second ranking entered before the endpoint had served one: %+v", ev)
	case <-time.After(200 * time.Millisecond):
	}

	// One pair per request plus the verification re-read: two requests per ranking.
	peak := rankDrive(t, s, 2*rankings, set, 1)
	if peak != set {
		t.Fatalf("with InFlight %d the peak inside the endpoint was %d, want exactly %d", set, peak, set)
	}
	wg.Wait()

	// Unset: back to the provider's default, one, which is both floor and ceiling — so
	// the level cannot move at all and there is nothing to earn.
	def := s.ranker(t)
	for k := 0; k < 2; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			_, err := def.Rerank(context.Background(), "q", rankingPassages(10+k, 1))
			assert.NoError(t, err)
		}(k)
	}
	if ev := s.next(t); !ev.enter {
		t.Fatalf("expected an entry, got %+v", ev)
	}
	select {
	case ev := <-s.events:
		t.Fatalf("a second ranking entered at the default bound: %+v", ev)
	case <-time.After(200 * time.Millisecond):
	}
	if peak := rankDrive(t, s, 4, 1, 1); peak != 1 {
		t.Fatalf("at the provider's default the peak inside the endpoint was %d, want 1", peak)
	}
	wg.Wait()
}

// rankDrive releases the holding server's requests until `total` have left, and returns
// the peak number inside at once. It fails the moment the peak exceeds the bound.
//
// It reads the ranking pool's LEVEL to decide when to release — the same thing drive does
// in pool_test.go and for the same reason: since 2026-09-10 the pool does not run at the
// configured number from its first request, so releasing only at that number would wait
// for a concurrency it has not yet earned. Nothing is asserted from the reading; what is
// asserted is the count.
//
// alreadyInside is how many the caller has already read an entry for.
func rankDrive(t *testing.T, s *holdingRerankServer, total, bound, alreadyInside int) int {
	t.Helper()
	inside, left, peak, lvl := alreadyInside, 0, alreadyInside, 1
	for left < total {
		if inside > 0 && (inside >= lvl || left+inside >= total) {
			select {
			case s.release <- struct{}{}:
			case <-time.After(10 * time.Second):
				t.Fatalf("nothing was inside the endpoint to release")
			}
		}
		ev := s.next(t)
		if ev.enter {
			inside++
			if inside > peak {
				peak = inside
			}
			if inside > bound {
				t.Fatalf("%d requests inside the endpoint at once; the bound is %d", inside, bound)
			}
			lvl = rankingPool.inspect().level
			continue
		}
		inside--
		left++
	}
	return peak
}

// TestCrossEncoder_AnEmptyRankingSubmitsNothing — nothing is issued, so nothing should
// queue behind it: with the pool's one worker held by another ranking, Rerank of no
// passages returns at once.
func TestCrossEncoder_AnEmptyRankingSubmitsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCrossEncoder_AnEmptyRankingSubmitsNothing")()
	s := newHoldingRerankServer(t)
	ce := s.ranker(t)
	testspan.Repeatable(t, "TestCrossEncoder_AnEmptyRankingSubmitsNothing", func() {

		held := make(chan error, 1)
		go func() {
			_, err := ce.Rerank(context.Background(), "q", []string{"held"})
			held <- err
		}()
		if ev := s.next(t); !ev.enter || ev.doc != "held" {
			t.Fatalf("expected the held ranking to enter, got %+v", ev)
		}

		done := make(chan struct{})
		go func() {
			scores, err := ce.Rerank(context.Background(), "q", nil)
			assert.NoError(t, err)
			assert.Nil(t, scores)
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("an empty ranking waited behind the held one: it was submitted")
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
		require.NoError(t, <-held)
	})
}

// TestHolds_TheRankingPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt names the one
// place where a second caller demonstrably waits for a first, and
// shows that a caller whose agent has gone is exactly the caller that holds it
// longest: a ranking is one job on the rerank pool (ranking.go),
// the pool's one worker is held for the whole of it, an abandoned call's context is
// not done so nothing ends it early — and a second ranking waits in the pool's queue,
// which its own context CAN end.
//
// Until 2026-09-07 this pinned `rerankGate`, a process-wide one-place channel, and it
// held the gate directly; that is gone, so the held ranking is a real one whose first
// pair the stand-in holds. It stood in pkg/librarian until the same day, when the role
// moved here.
func TestHolds_TheRankingPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHolds_TheRankingPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt")()
	s := newHoldingRerankServer(t)
	ce := s.ranker(t)

	// The abandoned ranking: its caller is gone but its context is alive, so nothing
	// releases the worker early.
	testspan.Repeatable(t, "TestHolds_TheRankingPoolIsTheSerialisationAndAnAbandonedCallerHoldsIt", func() {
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
				"If the pool has stopped serialising, ranking.go's whole argument "+
				"about two rankings sharing one decode no longer holds", ev)
		case <-time.After(200 * time.Millisecond):
		}

		// A third, whose context ends while it waits: it leaves at once, and was never sent.
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, err := ce.Rerank(ctx, "q", []string{"third"})
		require.ErrorIs(t, err, context.Canceled)
		// RE-PINNED 2026-09-10: the words are "ranking abandoned while queued". They used
		// to be "abandoned by its caller", which was the only bound that could end this wait
		// then. The role's `request_timeout` now ends it too (pool.go, submit), so the text
		// names the INTERVAL and the cause names WHICH bound — here, the caller's own.
		// Whether it stops inside the queue's depth or beyond it depends on what else is
		// waiting, and both say "abandoned while" and then name their own interval.
		require.Contains(t, err.Error(), "ranking abandoned while")
		require.NotContains(t, err.Error(), "request_timeout ceiling",
			"this caller's own context ended the wait; the error must not blame the ceiling")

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
	})
}
