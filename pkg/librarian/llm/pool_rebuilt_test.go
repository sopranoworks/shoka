package llm

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// The ten-second `time.After` in every select is a HANG bound on an in-process channel
// handoff, DERIVED from testspan.InProcessLatency — the worst goroutine start-to-run ever
// measured in this repository, 81µs under the race detector. Ten seconds is 123,000 times
// it, so it cannot be reached by a pool that is slow, only by one that has stopped.
//
// The twenty-millisecond sleeps are settles: there is no signal for "the goroutine I just
// started has reached the queue", so the test sleeps 247 times that same 81µs.
//
// The 700ms sleep in TestARetryDoesNotDoubleTheCallersCeiling is NOT a ceiling — it is the
// stand-in endpoint's stated delay, and the test is about what the retry does with it. Its
// number is part of the subject.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// What the pool's rebuild decided, pinned with NO endpoint and NO model.
//
// The four defects reports/2026-09-10-inside-the-pool.md established, each with a pin
// here: a hold's cadence paid by the wrong caller and bounded by nothing; a duration
// nobody derived; every queued job released at once when it cleared; and a retry taking a
// second full ceiling in the one role that did not wrap its expiry.
//
// Everything the stand-ins report is read on the test's own goroutine, for pool_test.go's
// reason: a counter written from workers and read from a test measures nothing and passes.

// stepEmbedder is a stand-in the test answers request by request. It reports every entry
// and exit on an UNBUFFERED channel, so the test sees each crossing in the order it
// happened and a dispatch nobody expected cannot hide.
type stepEmbedder struct {
	events chan embedEvent
	answer chan error
}

func newStepEmbedder() *stepEmbedder {
	return &stepEmbedder{events: make(chan embedEvent), answer: make(chan error)}
}

func (s *stepEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	select {
	case s.events <- embedEvent{text: text, enter: true}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	var err error
	select {
	case err = <-s.answer:
	case <-ctx.Done():
		err = ctx.Err()
	}
	select {
	case s.events <- embedEvent{text: text, enter: false}:
	case <-ctx.Done():
	}
	if err != nil {
		return nil, err
	}
	return vector.New([]float64{1})
}

// entered reads the next event and requires it to be an entry.
func (s *stepEmbedder) entered(t *testing.T) string {
	t.Helper()
	select {
	case ev := <-s.events:
		if !ev.enter {
			t.Fatalf("expected an entry, got the exit of %q", ev.text)
		}
		return ev.text
	case <-time.After(10 * time.Second):
		t.Fatalf("no request reached the stand-in in 10s")
		return ""
	}
}

// answerOne answers the request now inside and reads its exit.
func (s *stepEmbedder) answerOne(t *testing.T, err error) {
	t.Helper()
	select {
	case s.answer <- err:
	case <-time.After(10 * time.Second):
		t.Fatalf("nothing was inside the stand-in to answer")
	}
	select {
	case ev := <-s.events:
		if ev.enter {
			t.Fatalf("expected an exit, got the entry of %q", ev.text)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the answered request never left the stand-in")
	}
}

// TestAJobThatFailsTwiceDoesNotMakeTheNextCallerWaitACeiling is the first of the four
// defects, and it is the one the whole rebuild is for.
//
// Until 2026-09-10 a request whose two attempts both failed set `holding` and armed a
// timer for one `request_timeout`, and the dispatch guard then refused to hand ANY job to
// ANY idle worker until it fired. The caller that paid was the NEXT one, it had no ceiling
// of its own over that interval, and it was told nothing about what it was waiting for.
// Four of seven questions in one run paid ninety seconds each, and the endpoint was
// answering throughout (reports/2026-09-10-inside-the-pool.md §3).
//
// The assertion is a wall clock against the ceiling, which is the only thing that can
// tell the two designs apart: under the old one the next caller's request could not leave
// for a whole `request_timeout` whatever the endpoint did.
func TestAJobThatFailsTwiceDoesNotMakeTheNextCallerWaitACeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAJobThatFailsTwiceDoesNotMakeTheNextCallerWaitACeiling")()
	const ceiling = 3 * time.Second
	g := newGate()
	_, d := holdingPoolCeiling(t, 1, ceiling)
	e := queued(g, d)

	// One request, refused twice: the condition, unchanged.
	out := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("A: %q", got)
	}
	g.refuse(t)
	if got := g.took(t); got != "A" {
		t.Fatalf("the retry is the same request; the stand-in saw %q", got)
	}
	g.refuse(t)
	if err := waitErr(t, out); !errors.Is(err, errRefused) {
		t.Fatalf("A: %v", err)
	}
	if _, holding := d.holding(); !holding {
		t.Fatalf("setup: one request unserved twice and the pool has not measured it")
	}

	// The next caller. Its request must reach the endpoint AT ONCE, not one ceiling
	// later, and be answered.
	started := time.Now()
	next := call(e, "B")
	if got := g.took(t); got != "B" {
		t.Fatalf("B: %q", got)
	}
	g.serve(t)
	if err := waitErr(t, next); err != nil {
		t.Fatalf("B: %v", err)
	}
	waited := time.Since(started)
	if waited >= ceiling {
		t.Fatalf("the caller after a double failure waited %s against a %s ceiling: it is paying for the last caller's failure",
			waited.Round(time.Millisecond), ceiling)
	}
	// And being served cleared the state, which is the whole of the recovery rule.
	if f, holding := d.holding(); holding {
		t.Fatalf("the next request was served and the pool is still holding since %v: %v", f.Since, f.Cause)
	}
	t.Logf("after a request failed twice, the next caller was served in %s against a %s ceiling",
		waited.Round(time.Millisecond), ceiling)
}

// TestAQueuedJobIsBoundedByTheRolesCeiling is §3.1: a caller with NO deadline of its own
// does not wait forever at the door.
//
// The ceiling used to be armed inside the provider call (openai.go, anthropic.go,
// gemini.go, rankhttp.go), so it covered the round trip and nothing before it: a request
// waiting for a place was bounded only by its caller's context, which for an MCP client
// that set no deadline is not a bound (progress/2026-09-07-one-request-pool.md §4.5 said
// so, and this is the pin that was missing). It is now applied once, at submission.
//
// The caller here passes context.Background(). The only thing that can end its wait is the
// role's ceiling, and the error has to say so.
func TestAQueuedJobIsBoundedByTheRolesCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAQueuedJobIsBoundedByTheRolesCeiling")()
	const ceiling = 400 * time.Millisecond
	testspan.Repeatable(t, "TestAQueuedJobIsBoundedByTheRolesCeiling", func() {
		s := newStepEmbedder()
		// TWO doors on one pool, and the ceiling is the DOOR's rather than the pool's for
		// exactly this reason: it is the client's configuration, and two clients on one role
		// may have been built from different ones. Here it makes the pin deterministic — the
		// occupier has no ceiling, so nothing but the test frees the place, and what ends B's
		// wait can only be B's own.
		p, occupier := holdingPoolCeiling(t, 1, 0)
		d := p.door(serviceOf, ceiling)
		held := queued(s, occupier)
		e := queued(s, d)

		// A occupies the one place and is never answered. Its context is the test's to end,
		// so nothing of this pin's is left running inside the stand-in when it returns.
		occupied, releaseA := context.WithCancel(context.Background())
		t.Cleanup(releaseA)
		go func() { _, _ = held.Embed(occupied, "A") }()
		if got := s.entered(t); got != "A" {
			t.Fatalf("A: %q", got)
		}

		// B has no deadline. Its wait ends on the ceiling, and it was never sent.
		out := make(chan error, 1)
		started := time.Now()
		go func() {
			_, err := e.Embed(context.Background(), "B")
			out <- err
		}()
		var err error
		select {
		case err = <-out:
		case <-time.After(10 * time.Second):
			t.Fatalf("a caller with no deadline waited more than 10s behind one request: the queue has no bound")
		}
		waited := time.Since(started)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want the ceiling's DeadlineExceeded, got %v after %s", err, waited)
		}
		var ce *ceilingExceeded
		if !errors.As(err, &ce) {
			t.Fatalf("the error must name WHICH bound ended the wait, got %T: %v", err, err)
		}
		if !strings.Contains(err.Error(), "request_timeout ceiling") || !strings.Contains(err.Error(), ceiling.String()) {
			t.Fatalf("the error must name the ceiling and its length: %v", err)
		}
		var u *unsent
		if !errors.As(err, &u) {
			t.Fatalf("B was never sent and the error must say so, got %T: %v", err, err)
		}
		if waited > 5*time.Second {
			t.Fatalf("the ceiling is %s and the caller waited %s", ceiling, waited)
		}
		// Nothing of B's reached the endpoint.
		select {
		case ev := <-s.events:
			t.Fatalf("the stand-in saw %+v: a request whose wait ended at the door was sent", ev)
		default:
		}
		releaseA()
		t.Logf("a caller with no deadline, queued behind one request: %v (after %s)", err, waited.Round(time.Millisecond))
	})
}

// TestARetryDoesNotDoubleTheCallersCeiling is §3.4, in the wall clock a caller sees.
//
// The ceiling was armed inside each provider call, and job.exec's retry re-entered that
// call — so a request that was refused once and then hung cost its caller TWO full
// ceilings. Measured four times within 2 ms against a 1m30s setting
// (reports/2026-09-10-y3-and-y4.md §2.3): 3m0.001777776s, 3m0.001028815s,
// 3m0.001609218s, and one more.
//
// Both attempts are now inside the one ceiling the caller was promised.
func TestARetryDoesNotDoubleTheCallersCeiling(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestARetryDoesNotDoubleTheCallersCeiling")()
	// The first attempt is held for most of the ceiling before it is refused, and the
	// second is never answered. That is what tells the two designs apart: sharing the
	// caller's one ceiling, the whole call ends at about `ceiling`; arming a fresh one
	// for the retry, it ends at about `spend + ceiling`.
	const ceiling = 1 * time.Second
	const spend = 700 * time.Millisecond
	g := newGate()
	_, d := holdingPoolCeiling(t, 1, ceiling)
	e := queued(g, d)

	started := time.Now()
	out := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("A: %q", got)
	}
	time.Sleep(spend)
	// Refused after most of the ceiling is gone: an event, so the same request goes
	// again — on what is LEFT of the caller's ceiling.
	g.refuse(t)
	if got := g.took(t); got != "A" {
		t.Fatalf("the retry is the same request; the stand-in saw %q", got)
	}
	// The second attempt is never answered, so what ends it is the ceiling.
	err := waitErr(t, out)
	took := time.Since(started)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the second attempt hung; the ceiling must end it, got %v after %s", err, took)
	}
	var ce *ceilingExceeded
	if !errors.As(err, &ce) {
		t.Fatalf("the ceiling ended the call and must name itself, got %T: %v", err, err)
	}
	if limit := spend + ceiling/2; took >= limit {
		t.Fatalf("one request, refused after %s and then hung, cost its caller %s against a %s ceiling (limit %s): "+
			"the retry took a ceiling of its own", spend, took.Round(time.Millisecond), ceiling, limit)
	}
	if took < ceiling-ceiling/4 {
		t.Fatalf("the call returned in %s, well inside the %s ceiling: it is not the ceiling that ended it", took, ceiling)
	}
	t.Logf("refused after %s then hung: the caller waited %s against a %s ceiling (it used to be %s + a whole second one)",
		spend, took.Round(time.Millisecond), ceiling, spend)
}

// TestTheBoundHoldsAcrossTheStatedWait is §3.4's last clause and §5's "the bound is a
// bound during a retry": the slot a retrying job holds is not handed to anybody else
// while it waits out the wait the ENDPOINT stated.
//
// reports/2026-09-10-inside-the-pool.md §4.4 established that it is held and named the
// cost. It stays held, and the cost is stated rather than hidden: at a level of one the
// pool sends nothing for that interval — which is what the endpoint asked for, since a
// service that says "not for another n seconds" would not serve a different request in
// that interval either. It is also the ONE duration in the pool that Shoka did not choose.
func TestTheBoundHoldsAcrossTheStatedWait(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBoundHoldsAcrossTheStatedWait")()
	// TWO consumers, so a worker is free throughout: what keeps the retry's gap closed
	// has to be the pool's own count of what it has dispatched against the level, and
	// not the accident of there being nobody to dispatch to. At one consumer the
	// unbuffered hand-off would hold the gap on its own and the pin would assert
	// nothing.
	g := newGate()
	p, d := holdingPool(t, 2)
	e := queued(g, d)

	// A 429 with a Retry-After the endpoint stated. serviceOf reads it as not served,
	// with the wait, so job.exec retries after honouring it.
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Retry-After", "1")
	rateLimited := &openai.Error{StatusCode: 429, Response: resp}

	out := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("A: %q", got)
	}
	// B queues behind A while A is in flight.
	behind := call(e, "B")
	awaitReceived(t, p, 2) // B is in the queue before A's refusal is sent

	g.reply(t, rateLimited)
	// A's slot is held across the stated wait. Nothing else may be dispatched into
	// the gap, so the next thing the stand-in sees is A again and not B.
	if got := g.took(t); got != "A" {
		t.Fatalf("the retry must be the same request on the same slot; the stand-in saw %q", got)
	}
	if n := len(g.arrived); n != 0 {
		t.Fatalf("%d requests were dispatched into the retry's gap while a worker was free; the level is 1", n)
	}
	g.serve(t)
	if err := waitErr(t, out); err != nil {
		t.Fatalf("the retry was served: %v", err)
	}
	// And B follows, on the freed slot.
	if got := g.took(t); got != "B" {
		t.Fatalf("B: %q", got)
	}
	g.serve(t)
	if err := waitErr(t, behind); err != nil {
		t.Fatalf("B: %v", err)
	}
}

// TestRecoveryIsNotAStampede is §3.3 and §3.6 in one, and it is the third defect: when the
// old hold cleared, the guard admitted the whole admitted prefix in one turn and every
// queued job went at once, at a backend that had just been decided to be in trouble.
//
// The rule that replaced it is one sentence — the level starts at one, rises by one when a
// request is served and the level itself was what held work back, and falls by one when
// one is not served — and this asserts it by COUNTING WHAT REACHES THE STAND-IN, one round
// at a time, not by reading a state back out of the mechanism. The level is read only to
// decide when the test may answer, the way drive reads it.
//
// The bound is four, so a pool that released everything on recovery would put four inside
// at once in the first round and be caught on the round's own count.
func TestRecoveryIsNotAStampede(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRecoveryIsNotAStampede")()
	const bound = 4
	testspan.Repeatable(t, "TestRecoveryIsNotAStampede", func() {
		s := newStepEmbedder()
		p, d := holdingPool(t, bound)
		e := queued(s, d)

		// Twelve callers, so there is always more queued than the level allows.
		const total = 12
		errs := make(chan error, total)
		for i := 0; i < total; i++ {
			go func(i int) {
				_, err := e.Embed(context.Background(), fmt.Sprintf("q-%02d", i))
				errs <- err
			}(i)
		}

		// The first request fails twice: the endpoint has stopped serving, and the level is
		// at its floor.
		first := s.entered(t)
		s.answerOne(t, errRefused)
		if got := s.entered(t); got != first {
			t.Fatalf("the retry is the same request; the stand-in saw %q after %q", got, first)
		}
		s.answerOne(t, errRefused)
		if err := <-errs; !errors.Is(err, errRefused) {
			t.Fatalf("the first caller gets the endpoint's error: %v", err)
		}
		// The next dispatch is what proves the worker's report reached the owner — the
		// caller's error is delivered before the report is sent, so asking the pool
		// anything before a dispatch would be asking it mid-message. It is the head of the
		// queue, alone, which is the probe the old mechanism dispatched after a cadence.
		s.entered(t)
		if _, holding := d.holding(); !holding {
			t.Fatalf("setup: the pool has not measured the endpoint")
		}
		if got := p.inspect().level; got != 1 {
			t.Fatalf("after a request the endpoint did not serve, the level is %d; the floor is 1", got)
		}

		// Recovery, and the assertion is pure COUNTING: after k requests have been served,
		// at most 1+k may be inside the stand-in at once. A pool that released its backlog
		// on the first success would put four inside with k=0 and be caught on the first
		// entry; one that never widened would never reach the bound and be caught at the end.
		//
		// The level is read at each ENTRY, and only to decide when the test may answer —
		// an entry implies a dispatch, so the value read there is the one that dispatch was
		// made under. Nothing is asserted from it.
		inside, servedCount, peak, lvl := 1, 0, 1, 1
		for servedCount < total-1 {
			if inside > 0 && (inside >= lvl || servedCount+inside >= total-1) {
				select {
				case s.answer <- nil:
				case <-time.After(10 * time.Second):
					t.Fatalf("nothing was inside the stand-in to answer")
				}
			}
			select {
			case ev := <-s.events:
				if !ev.enter {
					inside--
					servedCount++
					continue
				}
				inside++
				if inside > peak {
					peak = inside
				}
				if inside > bound {
					t.Fatalf("%d requests inside the stand-in at once; the configured bound is %d", inside, bound)
				}
				if inside > 1+servedCount {
					t.Fatalf("%d requests inside the stand-in at once after %d served: the level rises by ONE per success, so at most %d",
						inside, servedCount, 1+servedCount)
				}
				lvl = p.inspect().level
			case <-time.After(10 * time.Second):
				t.Fatalf("no event for 10s: %d served of %d, %d inside", servedCount, total-1, inside)
			}
		}
		if peak != bound {
			t.Fatalf("the level never reached the configured bound: the peak inside the stand-in was %d of %d", peak, bound)
		}
		if f, holding := d.holding(); holding {
			t.Fatalf("requests are being served and the pool is still holding since %v: %v", f.Since, f.Cause)
		}
		for i := 1; i < total; i++ {
			if err := <-errs; err != nil {
				t.Fatalf("caller %d: %v", i, err)
			}
		}
		t.Logf("after the endpoint stopped serving: never more than 1+served inside the stand-in at once, and the peak reached the bound of %d", bound)
	})
}

// TestBuildingAClientDoesNotEraseWhatThePoolMeasured is §3.5, and it is the fourth defect:
// the guard stopped traffic at one door while a NEW door reset the guard.
//
// llm.NewClient called clientBuilt, whose owner arm cleared the state unconditionally.
// reports/2026-09-10-inside-the-pool.md §4.6 measured the consequence: livegate.ToolsUsable
// (since removed) built a client of its own before every chat ladder row and an instrument
// built a second,
// so the pool's belief about the endpoint was wiped by two unrelated constructions, and
// every figure in that report was taken under a state something else had reset.
//
// What the pool has measured is a fact about an ENDPOINT. The one thing that legitimately
// discards it is a rebuild that re-points the role, which is decidable from the resolved
// address (client.go, endpointID) rather than from the fact of construction.
func TestBuildingAClientDoesNotEraseWhatThePoolMeasured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBuildingAClientDoesNotEraseWhatThePoolMeasured")()
	g := newGate()
	p, d := holdingPool(t, 1)
	e := queued(g, d)

	out := call(e, "A")
	g.took(t)
	g.refuse(t)
	g.took(t)
	g.refuse(t)
	waitErr(t, out)
	// The next dispatch is the barrier: a caller's error is delivered before the
	// worker's report is sent, so a state read taken straight after it would be a read
	// taken mid-message. This probe is left in flight for the whole of the pin and
	// answered at the end.
	probe := call(e, "probe")
	g.took(t)
	before, holding := d.holding()
	if !holding {
		t.Fatalf("setup: the pool has not measured the endpoint")
	}

	// A client built against the SAME endpoint. The measurement stands.
	p.builtFor(standIn)
	after, holding := d.holding()
	if !holding {
		t.Fatalf("constructing a client against the same endpoint erased a measurement of that endpoint")
	}
	if !after.Since.Equal(before.Since) || !errors.Is(after.Cause, errRefused) {
		t.Fatalf("the measurement changed across a construction: %+v then %+v", before, after)
	}

	// A client built against a DIFFERENT endpoint. What was measured is about somewhere
	// else, so it goes — and the level goes back to its floor with it.
	p.builtFor("stand-in @ somewhere else")
	if f, holding := d.holding(); holding {
		t.Fatalf("re-pointing the role kept a measurement of the endpoint it no longer asks: since %v, %v", f.Since, f.Cause)
	}
	if got := p.inspect().level; got != 1 {
		t.Fatalf("after re-pointing, the level is %d; nothing has been shown about the new endpoint, so it is 1", got)
	}
	g.serve(t)
	if err := waitErr(t, probe); err != nil {
		t.Fatalf("the probe: %v", err)
	}
	t.Logf("measured %v at %s; a construction at the same endpoint kept it, one at another endpoint discarded it",
		before.Cause, before.Since.Format(time.RFC3339Nano))
}

// TestTheShippedConstructorsDoNotEraseWhatThePoolMeasured is the same through the wiring
// that produced the defect: two NewEmbedder calls against one address, the way
// the removed livegate.ToolsUsable and an instrument produced two clients against one backend.
func TestTheShippedConstructorsDoNotEraseWhatThePoolMeasured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheShippedConstructorsDoNotEraseWhatThePoolMeasured")()
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	var seen atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"error":{"message":"upstream is restarting","type":"server_error"}}`)
	}))
	t.Cleanup(srv.Close)

	first, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.(io.Closer).Close() })
	d := first.(*queuedBatchEmbedder).door

	if _, err := first.Embed(context.Background(), "one"); err == nil {
		t.Fatalf("the stand-in refuses every request")
	}
	if got := seen.Load(); got != 2 {
		t.Fatalf("one Embed against a refusing endpoint is two requests (the attempt and the retry), the endpoint saw %d", got)
	}
	// A second call is the barrier: it can only have been dispatched after the first
	// one's report reached the owner, so the state read below is not taken mid-message.
	if _, err := first.Embed(context.Background(), "two"); err == nil {
		t.Fatalf("the stand-in refuses every request")
	}
	measured, holding := d.holding()
	if !holding {
		t.Fatalf("setup: the role has not measured the endpoint")
	}

	// A second embedder against the same address — a reload, a probe, a gate rung.
	second, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.(io.Closer).Close() })
	if f, holding := second.(Held).Holding(); !holding {
		t.Fatalf("a second client against the same address erased the measurement: %+v", f)
	} else if !f.Since.Equal(measured.Since) {
		t.Fatalf("the measurement changed across the construction: %+v then %+v", measured, f)
	}

	// A third against ANOTHER address: nothing has been measured about it.
	elsewhere, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = elsewhere.(io.Closer).Close() })
	if f, holding := elsewhere.(Held).Holding(); holding {
		t.Fatalf("a client at another address inherited a measurement of the first: %+v", f)
	}
	t.Logf("two embedders at %s share one measurement (%v); one at another address inherits none", srv.URL, measured.Cause)
}

// TestChatAndEmbeddingClassifyAnIdenticalExpiryIdentically is §3.4's "one rule, and say
// which", and the rule is: the ROLE wraps nothing, the POOL names the ceiling, so an
// expiry reads the same way for every role.
//
// It did not. The embedding and ranking paths called ceilingError and the chat path
// returned the SDK error unchanged, so serviceOf found a *ceilingExceeded for two roles
// and fell through to didNotServe's context.DeadlineExceeded arm for the third. The chat
// role therefore read its own ceiling as endpointUnserved and RETRIED it, paying a second
// full ceiling; the other two read it as endpointNotServing and did not.
//
// The count is what tells them apart: one CreateMessage and one Embed against a silent
// endpoint are ONE request each, not two.
func TestChatAndEmbeddingClassifyAnIdenticalExpiryIdentically(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestChatAndEmbeddingClassifyAnIdenticalExpiryIdentically")()
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	const ceiling = 400 * time.Millisecond

	// An endpoint that never answers. The body is drained first, because net/http only
	// notices a client hanging up once it has read past the body.
	stop := make(chan struct{})
	var chatSeen, embedSeen atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if strings.Contains(r.URL.Path, "embeddings") {
			embedSeen.Add(1)
		} else {
			chatSeen.Add(1)
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })

	chat, err := NewClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", RequestTimeout: ceiling})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chat.(io.Closer).Close() })
	emb, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", RequestTimeout: ceiling})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = emb.(io.Closer).Close() })

	chatStarted := time.Now()
	_, chatErr := chat.CreateMessage(context.Background(), CreateMessageParams{
		Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: "q"}}}},
	})
	chatTook := time.Since(chatStarted)

	embStarted := time.Now()
	_, embErr := emb.Embed(context.Background(), "q")
	embTook := time.Since(embStarted)

	for _, c := range []struct {
		role string
		err  error
		took time.Duration
		seen int64
		held Held
	}{
		{"chat", chatErr, chatTook, chatSeen.Load(), chat.(Held)},
		{"embedding", embErr, embTook, embedSeen.Load(), emb.(Held)},
	} {
		var ce *ceilingExceeded
		if !errors.As(c.err, &ce) {
			t.Fatalf("%s: an expiry must name the ceiling for every role, got %T: %v", c.role, c.err, c.err)
		}
		if read, _ := serviceOf(c.err); read != endpointNotServing {
			t.Fatalf("%s: the ceiling firing is one observation at the ceiling's price and is NOT sent again; read as %v", c.role, read)
		}
		if c.seen != 1 {
			t.Fatalf("%s: the endpoint saw %d requests for one call; a ceiling expiry is not retried, so it is exactly 1", c.role, c.seen)
		}
		if c.took >= 2*ceiling {
			t.Fatalf("%s: one call cost %s against a %s ceiling", c.role, c.took.Round(time.Millisecond), ceiling)
		}
		// And what the POOL learned from it, which is what the reading decides and
		// what a count of requests cannot see: an expiry is the endpoint taking a
		// request and not finishing it, so the role has measured it. Read as
		// endpointUnserved instead — which is what the chat role did until
		// 2026-09-10 — the pool learns NOTHING from an expiry, because the retry
		// that would have made it a state cannot run inside a spent ceiling.
		f, holding := c.held.Holding()
		if !holding {
			t.Fatalf("%s: the endpoint took a request and did not finish it inside the ceiling, and the role measured nothing", c.role)
		}
		if !errors.As(f.Cause, &ce) {
			t.Fatalf("%s: the measured cause must be the ceiling, got %T: %v", c.role, f.Cause, f.Cause)
		}
	}
	t.Logf("chat: %s, %d request; embedding: %s, %d request — one ceiling, one attempt, one reading",
		chatTook.Round(time.Millisecond), chatSeen.Load(), embTook.Round(time.Millisecond), embedSeen.Load())
}

// TestNoTimerRemainsInThePool is §3.6a stated as an assertion rather than as a claim in a
// report: every interval the pool used to invent is gone from pool.go, and the one that
// remains is the one the ENDPOINT stated.
//
// It reads the file because that is where the property lives — a duration nobody derived
// is a source-level fact, and the mechanism that would otherwise assert it is the thing
// under test. The one permitted use is sleepUntil's timer, honouring a Retry-After.
func TestNoTimerRemainsInThePool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoTimerRemainsInThePool")()
	src, err := readPoolSource()
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"time.After(", "time.Sleep(", "time.Tick(", "time.NewTicker("} {
		if strings.Contains(src, banned) {
			t.Fatalf("pool.go uses %s: the pool waits for a report and for nothing else", banned)
		}
	}
	if n := strings.Count(src, "time.NewTimer("); n != 1 {
		t.Fatalf("pool.go creates %d timers; exactly one is allowed, and it is sleepUntil honouring the wait the ENDPOINT stated", n)
	}
	fn := src[strings.Index(src, "func sleepUntil("):]
	if !strings.Contains(fn[:strings.Index(fn, "\n}")], "time.NewTimer(") {
		t.Fatalf("the one timer in pool.go is not sleepUntil's: something else waits for a clock")
	}
}

// readPoolSource reads pool.go beside this test. It is the only file-reading pin in the
// package, and it exists because "there is no interval anywhere in this design" is a
// property of the SOURCE: a mechanism cannot be asked whether it waits for a clock without
// waiting for one.
func readPoolSource() (string, error) {
	b, err := os.ReadFile("pool.go")
	if err != nil {
		return "", err
	}
	return string(b), nil
}
