package librarian

// One pair per request removed the co-tenancy this client CREATED inside a request. It did
// not remove the co-tenancy this client creates BETWEEN its own concurrent rankings: two
// rankings in flight occupy two slots, and llama-server fills one batch from every slot
// that is processing. These tests pin what closes that since 2026-09-07: a ranking is ONE
// JOB on the rerank pool (pkg/librarian/llm, ranking.go), the pool is the process's and
// shared by every client instance, and at its default of one the endpoint never sees two
// of this process's rankings at once.
//
// Until 2026-09-07 the same was pinned on `rerankGate`, a process-wide semaphore. Of the
// six pins that stood here: three are re-pinned below on the pool's wiring (no overlap,
// one uninterrupted run, shared between client instances); one is re-pinned without the
// gate helper it used (an empty ranking submits nothing); and two are RETIRED at this
// role in favour of the generic pins over the pool itself —
// TestCrossEncoder_TheGateSurvivesAFailedRanking (a 500 and a not-reproducible ranking
// both released the gate; a leak would have hung every later ranking) is
// llm.TestPool_AFailedJobFreesItsConsumer, since there is no acquire/release pair left to
// leak; TestCrossEncoder_AWaitingCallerLeavesWhenItsContextEnds (a cancelled caller
// behind a held gate issued nothing) is llm.TestPool_ACancelledCallerNeverReachesTheEndpoint,
// and its setup called acquireRerankGate directly, which is gone with the gate.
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

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// overlapServer answers /v1/rerank and records what it saw: how many requests were inside
// the handler at once, and the arrival order of the documents.
//
// The handler pauses briefly while it holds the count. That pause is NOT what any
// assertion reads — it only widens the window in which a second request would be visible,
// so that a missing bound is caught rather than merely being possible to catch. With the
// pool in place no pause can produce an overlap; without it, one request per goroutine is
// enough.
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

func (s *overlapServer) encoder() CrossEncoder {
	return NewHTTPCrossEncoder(s.URL+"/v1/rerank", "")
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
// it, reporting each entry and exit over one channel to the test's goroutine — the same
// shape llm's recording stand-in has, so that what is inside the endpoint at once is
// decided by the test and not by timing.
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

func (s *holdingRerankServer) encoder() CrossEncoder {
	return NewHTTPCrossEncoder(s.URL+"/v1/rerank", "")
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
// pairs at once — through NewHTTPCrossEncoder at the rerank pool's default.
func TestCrossEncoder_ConcurrentRankingsDoNotOverlap(t *testing.T) {
	s := newOverlapServer(t)
	ce := s.encoder()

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
	// 6 rankings x (3 pairs + 1 verification re-read).
	assert.Len(t, arrivals, 6*4)
}

// TestCrossEncoder_ARankingIsIssuedAsOneUninterruptedRun covers the part that a bare
// no-overlap check would miss: requests could take strict turns and still interleave
// ranking A's pairs with ranking B's. They must not — in particular the verification
// re-read must not be separated from the reading it verifies, or it measures the traffic
// the pool exists to exclude. This is the pin of "a ranking is one job": at the pool's
// default of one the endpoint's log is one worker's, and one worker issues one job at a
// time. (At a raised bound the runs are per worker and the endpoint's log interleaves
// them; the property holds per worker and this pin states it at the default.)
func TestCrossEncoder_ARankingIsIssuedAsOneUninterruptedRun(t *testing.T) {
	s := newOverlapServer(t)
	ce := s.encoder()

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

	// The last request of each run is the verification re-read of that ranking's first
	// passage — inside the run, which is the property §3.2 asks for.
	for i := 4; i < len(arrivals); i += 5 {
		require.Equal(t, arrivals[i-4], arrivals[i], "the re-read did not close its own ranking's run")
	}
}

// TestCrossEncoder_TwoClientsShareTheRerankPool pins the decision that the pool is the
// process's and not a client's. More than one HTTPCrossEncoder exists in a real process
// (the server builds one per application; the benchmark runner builds one to canonicalise
// the judge and another for the librarian), and two of them pointed at one judge are
// exactly the case a per-instance bound would wave through.
func TestCrossEncoder_TwoClientsShareTheRerankPool(t *testing.T) {
	s := newOverlapServer(t)
	first, second := s.encoder(), s.encoder()
	require.NotSame(t, first, second)

	var wg sync.WaitGroup
	for k, ce := range []CrossEncoder{first, second, first, second} {
		wg.Add(1)
		go func(k int, ce CrossEncoder) {
			defer wg.Done()
			_, err := ce.Rerank(context.Background(), "q", rankingPassages(k, 2))
			assert.NoError(t, err)
		}(k, ce)
	}
	wg.Wait()

	maxInFlight, arrivals := s.recorded()
	assert.Equal(t, 1, maxInFlight, "two client instances issued rerank requests at the same time")
	assert.Len(t, arrivals, 4*3)
}

// TestCrossEncoder_RankingsInFlightReachesThePool is the setting's wiring for this role:
// a client built with RankingsInFlight(n) has n rankings inside the endpoint at once —
// exactly n, and never n+1 — and one built without it has the default, one, again.
func TestCrossEncoder_RankingsInFlightReachesThePool(t *testing.T) {
	s := newHoldingRerankServer(t)
	const set = 3
	ce := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "", RankingsInFlight(set))
	t.Cleanup(func() { _ = ce.(*HTTPCrossEncoder).Close() })

	var wg sync.WaitGroup
	for k := 0; k < 6; k++ {
		wg.Add(1)
		go func(k int) {
			defer wg.Done()
			_, err := ce.Rerank(context.Background(), "q", rankingPassages(k, 1))
			assert.NoError(t, err)
		}(k)
	}
	// Six rankings of one pair each: with three in flight, three first pairs enter and
	// the fourth cannot until one is released.
	for i := 0; i < set; i++ {
		if ev := s.next(t); !ev.enter {
			t.Fatalf("expected an entry, got %+v", ev)
		}
	}
	select {
	case ev := <-s.events:
		t.Fatalf("a fourth request entered with RankingsInFlight(%d): %+v", set, ev)
	case <-time.After(200 * time.Millisecond):
	}
	// Drain: every release lets one out and one in, until the twelve (six pairs and
	// six re-reads) have all been seen.
	inside := set
	for entered := set; entered < 12 || inside > 0; {
		s.release <- struct{}{}
		if ev := s.next(t); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
		inside--
		if entered < 12 {
			if ev := s.next(t); !ev.enter {
				t.Fatalf("expected an entry, got %+v", ev)
			}
			entered++
			inside++
		}
	}
	wg.Wait()

	// Unset: back to the default, measured the same way.
	def := NewHTTPCrossEncoder(s.URL+"/v1/rerank", "")
	t.Cleanup(func() { _ = def.(*HTTPCrossEncoder).Close() })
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
	for i := 0; i < 4; i++ {
		s.release <- struct{}{}
		if ev := s.next(t); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
		if i < 3 {
			if ev := s.next(t); !ev.enter {
				t.Fatalf("expected an entry, got %+v", ev)
			}
		}
	}
	wg.Wait()
}

// TestCrossEncoder_AnEmptyRankingSubmitsNothing — nothing is issued, so nothing should
// queue behind it: with the pool's one worker held by another ranking, Rerank of no
// passages returns at once.
func TestCrossEncoder_AnEmptyRankingSubmitsNothing(t *testing.T) {
	s := newHoldingRerankServer(t)
	ce := s.encoder()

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
}
