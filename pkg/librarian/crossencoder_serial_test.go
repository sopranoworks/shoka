package librarian

// One pair per request removed the co-tenancy this client CREATED inside a request. It did
// not remove the co-tenancy this client creates BETWEEN its own concurrent rankings: two
// rankings in flight occupy two slots, and llama-server fills one batch from every slot
// that is processing. These tests pin the guard that closes that — process-wide, across
// client instances, and covering the verification re-read.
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
// so that a missing guard is caught rather than merely being possible to catch. With the
// guard in place no pause can produce an overlap; without it, one request per goroutine is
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
// pairs at once.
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
// the gate exists to exclude.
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

// TestCrossEncoder_TheGateIsSharedBetweenClientInstances pins the decision that the guard
// is package-level and not a field. More than one HTTPCrossEncoder exists in a real
// process, and two of them pointed at one judge are exactly the case a per-instance guard
// would wave through.
func TestCrossEncoder_TheGateIsSharedBetweenClientInstances(t *testing.T) {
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

// TestCrossEncoder_TheGateSurvivesAFailedRanking: a gate that leaks on the error path does
// not degrade one query, it stops every ranking the process will ever run again. The
// failure paths are the ones worth pinning because they are the ones not exercised by a
// working endpoint.
func TestCrossEncoder_TheGateSurvivesAFailedRanking(t *testing.T) {
	broken := newRerankServer(t)
	broken.status = http.StatusInternalServerError
	broken.body = "no"

	_, err := broken.encoder().Rerank(context.Background(), "q", []string{"body 0"})
	require.Error(t, err)

	drifting := newDriftingRerankServer(t)
	_, err = NewHTTPCrossEncoder(drifting.URL+"/v1/rerank", "").Rerank(context.Background(), "q", []string{"body 0"})
	require.ErrorIs(t, err, ErrJudgeNotReproducible)

	// If either path had kept the gate, this would block until the test binary's timeout.
	working := newOverlapServer(t)
	scores, err := working.encoder().Rerank(context.Background(), "q", []string{"body 0"})
	require.NoError(t, err)
	require.Equal(t, []float64{0.5}, scores)
}

// TestCrossEncoder_AWaitingCallerLeavesWhenItsContextEnds: the gate makes rankings queue,
// so it must not make a cancelled caller wait for somebody else's ranking to finish. It
// must also not issue anything while it waits.
func TestCrossEncoder_AWaitingCallerLeavesWhenItsContextEnds(t *testing.T) {
	s := newOverlapServer(t)
	ce := s.encoder()

	require.NoError(t, acquireRerankGate(context.Background()))
	defer releaseRerankGate()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := ce.Rerank(ctx, "q", []string{"body 0"})
	require.ErrorIs(t, err, context.Canceled)

	_, arrivals := s.recorded()
	require.Empty(t, arrivals, "a caller that never held the gate issued a request anyway")
}

// TestCrossEncoder_AnEmptyRankingDoesNotTakeTheGate — nothing is issued, so nothing should
// queue behind it.
func TestCrossEncoder_AnEmptyRankingDoesNotTakeTheGate(t *testing.T) {
	s := newOverlapServer(t)

	require.NoError(t, acquireRerankGate(context.Background()))
	defer releaseRerankGate()

	scores, err := s.encoder().Rerank(context.Background(), "q", nil)
	require.NoError(t, err)
	require.Nil(t, scores)
}
