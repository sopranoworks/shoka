package llm

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// Three kinds, and they are not the same thing.
//
// DERIVED — the ten-second `time.After` in every select that waits for something to have
// happened. What is being waited for is a goroutine in this process reaching a channel, and
// testspan.InProcessLatency records the worst that was ever measured here: 81µs under the
// race detector. Ten seconds is 123,000 times it. It is a HANG bound, not a budget: it
// cannot be reached by a pool that is merely slow, only by one that has stopped, and it has
// never been reached in any recorded run.
//
// NO SLEEP ESTABLISHES AN ORDER. A caller started on a goroutine is waited for at the owner
// (awaitReceived: the owner counts the submissions it has taken, and the test asks it),
// not slept for; the twenty-millisecond sleeps that did this were a guess that the
// goroutine had run, and a goroutine delayed past them reordered the callers or left the
// queue empty when the level was meant to rise (pool_test.go's atTheBound failed 3 runs in
// 40 at a load of 39).
//
// NOT A CEILING AT ALL — the sub-second deadlines (`context.WithTimeout(…, 50ms)`, the
// 200ms `time.After` after a negative check). Those are the SUBJECT: the test is about a
// caller's own deadline being honoured, or about something NOT returning within a stated
// window. Their numbers are part of what the test asserts, and §4 of the directive that
// wrote this comment forbids changing them.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The bound is proved here with NO endpoint and NO model: a stand-in that reports every
// entry and exit, a caller that fans out far wider than the bound, and an assertion on
// the peak. Everything the stand-in reports goes over ONE channel to the test's own
// goroutine, which is the only thing that counts — a counter incremented from thirty-two
// goroutines and read from a thirty-third measures nothing and passes.
//
// Two kinds of pin live here. The GENERIC ones (TestPool_*) run over a pool of their own
// through a bare door, and are pinned once for the mechanism every role shares. The
// WIRING ones (TestNewEmbedderIsQueued, TestNewClientIsPooled, TestTheConsumerCountIs…)
// run through the constructors against a loopback endpoint, and say that what a caller
// gets from NewEmbedder and NewClient is a door onto the role's one pool.

// embedEvent is one crossing of the stand-in's door: enter is true on the way in.
type embedEvent struct {
	text  string
	enter bool
}

// recordingEmbedder is the stand-in. It reports its entry, waits to be RELEASED by the
// test (or for its caller to give up), reports its exit, and answers. Holding a request
// until released is what lets the test decide, deterministically, how many are inside at
// once: nothing leaves until the test says so.
type recordingEmbedder struct {
	events  chan embedEvent
	release chan struct{}
}

func newRecordingEmbedder() *recordingEmbedder {
	return &recordingEmbedder{events: make(chan embedEvent), release: make(chan struct{})}
}

func (r *recordingEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	r.events <- embedEvent{text: text, enter: true}
	select {
	case <-r.release:
	case <-ctx.Done():
		r.events <- embedEvent{text: text, enter: false}
		return nil, ctx.Err()
	}
	r.events <- embedEvent{text: text, enter: false}
	return vector.New([]float64{1})
}

// testPool is a pool of the test's own, closed at cleanup, with one door open on it.
//
// Its door reads every outcome as THE ENDPOINT SERVING (alwaysServed), which is what
// these pins were written against and what they still assert: they are about the bound,
// the arrival order, withdrawal, retirement and shutdown, and none of them is about an
// endpoint's health. A door that read a stand-in's plain error as "not served" would
// retry it and hold the pool, which would change what
// TestPool_AFailedJobFreesItsConsumer counts without changing what it means to assert.
// The holding pins open their own doors with their own readings (holding_test.go), and
// the wiring pins go through the constructors, which supply the real one (serviceOf).
func testPool(t *testing.T, consumers int) (*pool, *door) {
	return testPoolCeiling(t, consumers, 0)
}

// testPoolCeiling is the same with a role ceiling on the door — the `request_timeout` a
// client was built with, which since 2026-09-10 bounds the caller's WHOLE wait and not one
// round trip (pool.go, submit). Zero is no ceiling, which is what testPool gives and what
// every pin about the bound, the order, withdrawal, retirement and shutdown wants: those
// are about the mechanism and not about the operator's number.
func testPoolCeiling(t *testing.T, consumers int, ceiling time.Duration) (*pool, *door) {
	t.Helper()
	p := newPool("embedding request", consumers)
	t.Cleanup(p.close)
	return p, p.door(alwaysServed, ceiling)
}

// atTheBound raises the pool's LEVEL to its configured bound the way production raises it:
// by having the endpoint serve requests while the level is what holds work back.
//
// Since 2026-09-10 a pool starts at a level of one whatever the operator configured — the
// configured number is a ceiling and the level is what the endpoint has shown it sustains
// (pool.go) — so a pin that begins by filling the bound has to earn it first. Nothing here
// is set and no state is written: every rise is a served request through the door under
// test, and the helper fails if the level did not get there.
func atTheBound(t *testing.T, p *pool, rec *recordingEmbedder, e Embedder, bound int) {
	t.Helper()
	if bound < 2 {
		return
	}
	n := bound * 2
	errs := make(chan error, n)
	before := p.inspect().received
	for i := 0; i < n; i++ {
		go func(i int) {
			_, err := e.Embed(context.Background(), fmt.Sprintf("warm-%02d", i))
			errs <- err
		}(i)
	}
	// The level rises only on a served request that finds the level the constraint AND work
	// still queued (pool.go: `constrained`). Callers started on goroutines are not queued
	// until the owner has received them, and a goroutine that runs late — a loaded
	// machine — leaves the queue empty when the first request is served, so the level
	// stays at one and the helper's own check below fails: 3 of 40 runs at a load of 39.
	// Every warm-up request is therefore in the owner's hands before the first is released.
	awaitReceived(t, p, before+n)
	drive(t, p, rec, n, bound)
	for i := 0; i < n; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("warming the level to %d: %v", bound, err)
		}
	}
	if got := p.inspect().level; got != bound {
		t.Fatalf("the level is %d after %d served requests; the configured bound is %d", got, n, bound)
	}
}

// alwaysServed is the reading under which nothing ever holds: every outcome, error or
// not, is the endpoint having answered.
func alwaysServed(error) (endpointReading, time.Duration) { return endpointServed, 0 }

// drive reads the stand-in's events on the test goroutine until `total` requests have
// left, releasing one whenever the pool has dispatched as many as it currently may (or
// when nothing more can arrive), and returns the peak number inside at once. It fails the
// moment the peak exceeds the bound rather than at the end, so a broken bound is reported
// as the crossing that broke it.
//
// # Why it asks the pool for the level
//
// Until 2026-09-10 it released at the CONFIGURED bound, because the pool ran there from
// its first request. It no longer does: the level starts at one and rises as the endpoint
// serves (pool.go), so releasing only at the bound would wait for a concurrency the pool
// has not yet earned and deadlock. The level is read to decide when to RELEASE — it is how
// the stand-in is driven, not what is asserted. What is asserted is still the peak: how
// many were inside the stand-in at once, counted on the test's own goroutine.
func drive(t *testing.T, p *pool, rec *recordingEmbedder, total, bound int) (peak int, saw []string) {
	t.Helper()
	cur, entered, left := 0, 0, 0
	for left < total {
		select {
		case ev := <-rec.events:
			saw = append(saw, ev.text)
			if ev.enter {
				cur++
				entered++
				if cur > peak {
					peak = cur
				}
				if cur > bound {
					t.Fatalf("%d requests inside the stand-in at once; the bound is %d", cur, bound)
				}
				if cur >= p.inspect().level || entered == total {
					rec.release <- struct{}{}
				}
			} else {
				cur--
				left++
				if cur > 0 && entered == total {
					rec.release <- struct{}{}
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no event for 10s: %d entered, %d left of %d, %d inside", entered, left, total, cur)
		}
	}
	return peak, saw
}

// next reads one event or fails.
func next(t *testing.T, rec *recordingEmbedder) embedEvent {
	t.Helper()
	select {
	case ev := <-rec.events:
		return ev
	case <-time.After(10 * time.Second):
		t.Fatalf("no event for 10s")
		return embedEvent{}
	}
}

// TestPool_AtMostTheBoundIsInFlight is the peak assertion: thirty-two callers, and never
// more than the bound inside the stand-in — and exactly that many by the end, so the test
// cannot be satisfied by a pool that lets one through at a time and never widens.
//
// RE-PINNED 2026-09-10. It used to assert that the peak was the bound from the FIRST
// request, which is what a pool that ran at the configured number always did. It no longer
// does and must not: the number is a ceiling, the level starts at one, and it rises as the
// endpoint serves. So what is asserted is unchanged in what it forbids — never more than
// the bound — and weakened in exactly one way in what it requires: the bound is reached
// over the course of the fan-out rather than at its first instant.
func TestPool_AtMostTheBoundIsInFlight(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AtMostTheBoundIsInFlight")()
	testspan.Repeatable(t, "TestPool_AtMostTheBoundIsInFlight", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, DefaultEmbedInFlight)
		e := queued(rec, d)

		const fanOut = 32
		errs := make(chan error, fanOut)
		for i := 0; i < fanOut; i++ {
			go func(i int) {
				_, err := e.Embed(context.Background(), fmt.Sprintf("text-%02d", i))
				errs <- err
			}(i)
		}
		peak, _ := drive(t, p, rec, fanOut, DefaultEmbedInFlight)
		for i := 0; i < fanOut; i++ {
			if err := <-errs; err != nil {
				t.Fatalf("caller %d: %v", i, err)
			}
		}
		if peak != DefaultEmbedInFlight {
			t.Fatalf("peak in flight = %d, want exactly the bound %d", peak, DefaultEmbedInFlight)
		}
		t.Logf("fan-out %d, bound %d, peak observed %d", fanOut, DefaultEmbedInFlight, peak)
	})
}

// TestPool_ACancelledCallerNeverReachesTheEndpoint is the context case, twice over. A
// caller that gives up while QUEUED is never sent: the stand-in never sees its text, and
// the error says which interval it gave up in. A caller that gives up while IN FLIGHT
// frees its slot. After both, the bound is reached again by a fresh fan-out — the
// cancel-under-load check: a slot held for a result nobody will read only ever shows up
// as the bound never being reached again.
func TestPool_ACancelledCallerNeverReachesTheEndpoint(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_ACancelledCallerNeverReachesTheEndpoint")()
	testspan.Repeatable(t, "TestPool_ACancelledCallerNeverReachesTheEndpoint", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, DefaultEmbedInFlight)
		e := queued(rec, d)
		atTheBound(t, p, rec, e, DefaultEmbedInFlight)

		type done struct {
			text string
			err  error
		}
		results := make(chan done, 8)
		call := func(ctx context.Context, text string) {
			go func() {
				_, err := e.Embed(ctx, text)
				results <- done{text, err}
			}()
		}

		// Fill the bound: A and B are inside and held.
		ctxA, cancelA := context.WithCancel(context.Background())
		defer cancelA()
		call(ctxA, "A")
		call(context.Background(), "B")
		for i := 0; i < DefaultEmbedInFlight; i++ {
			if ev := next(t, rec); !ev.enter {
				t.Fatalf("expected an entry, got exit of %q", ev.text)
			}
		}

		// C is queued behind them, and gives up.
		ctxC, cancelC := context.WithCancel(context.Background())
		call(ctxC, "C")
		cancelC()
		c := <-results
		if c.text != "C" {
			t.Fatalf("the first result to return should be the cancelled C, got %q", c.text)
		}
		if !errors.Is(c.err, context.Canceled) {
			t.Fatalf("C: want context.Canceled, got %v", c.err)
		}
		if !strings.Contains(c.err.Error(), "while queued") {
			t.Fatalf("C's error must say it was still queued, got: %v", c.err)
		}

		// A gives up while in flight: the stand-in returns on its context, and the slot frees.
		cancelA()
		if ev := next(t, rec); ev.enter || ev.text != "A" {
			t.Fatalf("expected A's exit, got %+v", ev)
		}
		a := <-results
		if a.text != "A" || !errors.Is(a.err, context.Canceled) {
			t.Fatalf("A: want context.Canceled, got %+v", a)
		}

		// Release B.
		rec.release <- struct{}{}
		if ev := next(t, rec); ev.enter || ev.text != "B" {
			t.Fatalf("expected B's exit, got %+v", ev)
		}
		if b := <-results; b.text != "B" || b.err != nil {
			t.Fatalf("B: %+v", b)
		}

		// Cancel-under-load: a fresh fan-out must reach the bound again, and C must not appear.
		const again = 8
		for i := 0; i < again; i++ {
			call(context.Background(), fmt.Sprintf("D%d", i))
		}
		peak, saw := drive(t, p, rec, again, DefaultEmbedInFlight)
		for i := 0; i < again; i++ {
			if d := <-results; d.err != nil {
				t.Fatalf("%s: %v", d.text, d.err)
			}
		}
		if peak != DefaultEmbedInFlight {
			t.Fatalf("after the cancellations the peak is %d, want the bound %d: a slot leaked", peak, DefaultEmbedInFlight)
		}
		for _, s := range saw {
			if s == "C" {
				t.Fatalf("the cancelled C reached the stand-in")
			}
		}
		t.Logf("C never reached the stand-in; peak after cancellations %d of bound %d", peak, DefaultEmbedInFlight)
	})
}

// TestPool_AQueuedWaitEndsOnTheCallersOwnDeadline: the caller's own deadline ending while
// its request is queued resolves it, names the interval, and the request is never sent.
//
// RE-PINNED 2026-09-10, and the change is in its NAME and its last clause. It was
// TestPool_AQueuedWaitIsBoundedByTheCallerAlone, and it asserted that the request ceiling
// did not cover this interval — which was true, and was the defect: a caller that set no
// deadline had no bound at the door at all. The caller's own deadline still ends its wait
// and is still named; that the ceiling ALSO ends it now is
// TestPool_AQueuedWaitIsBoundedByTheRolesCeiling below, and neither pin was deleted.
func TestPool_AQueuedWaitEndsOnTheCallersOwnDeadline(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AQueuedWaitEndsOnTheCallersOwnDeadline")()
	testspan.Repeatable(t, "TestPool_AQueuedWaitEndsOnTheCallersOwnDeadline", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, DefaultEmbedInFlight)
		e := queued(rec, d)
		atTheBound(t, p, rec, e, DefaultEmbedInFlight)

		for i := 0; i < DefaultEmbedInFlight; i++ {
			go func() { _, _ = e.Embed(context.Background(), "held") }()
			if ev := next(t, rec); !ev.enter {
				t.Fatalf("expected an entry")
			}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		_, err := e.Embed(ctx, "late")
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("want DeadlineExceeded, got %v", err)
		}
		if !strings.Contains(err.Error(), "while queued") || !strings.Contains(err.Error(), "in flight is the bound") {
			t.Fatalf("the error must name the queued interval and the bound, got: %v", err)
		}
		t.Logf("queued caller resolved with: %v", err)
		for i := 0; i < DefaultEmbedInFlight; i++ {
			rec.release <- struct{}{}
			if ev := next(t, rec); ev.enter || ev.text != "held" {
				t.Fatalf("expected a held exit, got %+v", ev)
			}
		}
	})
}

// TestPool_CloseFailsWhatIsQueuedAndSendsNothingMore is the shutdown definition of the
// pool itself (production never closes one; a harness or a test may): requests still
// queued resolve to errPoolClosed, requests in flight run to their own end and their
// callers get the answer, a submission after close resolves to the error, and close
// twice is harmless.
//
// The queued requests are handed in through Submit, which returns only once the owner
// holds them: a first version of this pin fired them from goroutines and closed at once,
// and a break that made close forget the queue walked past it (2026-09-07), because the
// two were still at the door when the pool went and were failed there instead.
func TestPool_CloseFailsWhatIsQueuedAndSendsNothingMore(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_CloseFailsWhatIsQueuedAndSendsNothingMore")()
	testspan.Repeatable(t, "TestPool_CloseFailsWhatIsQueuedAndSendsNothingMore", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, DefaultEmbedInFlight)
		e := queued(rec, d)
		atTheBound(t, p, rec, e, DefaultEmbedInFlight)
		disp := e.(Dispatcher)

		type done struct {
			text string
			err  error
		}
		results := make(chan done, 8)
		call := func(text string) {
			go func() {
				_, err := e.Embed(context.Background(), text)
				results <- done{text, err}
			}()
		}
		for i := 0; i < DefaultEmbedInFlight; i++ {
			call(fmt.Sprintf("inflight-%d", i))
			if ev := next(t, rec); !ev.enter {
				t.Fatalf("expected an entry")
			}
		}
		// In the owner's queue, admitted: Submit has returned.
		queued1 := disp.Submit(context.Background(), []string{"queued-1"})
		queued2 := disp.Submit(context.Background(), []string{"queued-2"})

		p.close()
		p.close()

		// The two queued ones resolve now, to the closed error, while the in-flight two are
		// still held inside the stand-in.
		for _, h := range []Pending{queued1, queued2} {
			select {
			case <-h.Done():
				if _, err := h.Resolve(context.Background()); !errors.Is(err, errPoolClosed) {
					t.Fatalf("want a queued request resolved to errPoolClosed, got %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("queued requests did not resolve on close")
			}
			select {
			case <-h.Started():
				t.Fatalf("a queued request was sent after close")
			default:
			}
		}
		// A submission after close resolves to the same error and never reaches the stand-in.
		if _, err := e.Embed(context.Background(), "after"); !errors.Is(err, errPoolClosed) {
			t.Fatalf("after close: want errPoolClosed, got %v", err)
		}
		// The in-flight ones run to their end and answer.
		for i := 0; i < DefaultEmbedInFlight; i++ {
			rec.release <- struct{}{}
			if ev := next(t, rec); ev.enter {
				t.Fatalf("expected an exit")
			}
			d := <-results
			if !strings.HasPrefix(d.text, "inflight-") || d.err != nil {
				t.Fatalf("an in-flight request should complete after close, got %+v", d)
			}
		}
		select {
		case ev := <-rec.events:
			t.Fatalf("the stand-in saw %+v after close", ev)
		default:
		}
	})
}

// TestPool_HeldHandlesFillTheBound is the dispatch property at the pool: ONE caller,
// submitting one request after another and holding the handles, has the bound's worth
// of requests inside the stand-in at once — the shape the index build has. It cannot be
// satisfied by a pool that admits one request and waits for its answer before the next.
func TestPool_HeldHandlesFillTheBound(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_HeldHandlesFillTheBound")()
	testspan.Repeatable(t, "TestPool_HeldHandlesFillTheBound", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, DefaultEmbedInFlight)
		e := queued(rec, d).(Dispatcher)

		const total = 12
		handles := make(chan Pending, total)
		go func() {
			for i := 0; i < total; i++ {
				handles <- e.Submit(context.Background(), []string{fmt.Sprintf("held-%02d", i)})
			}
		}()
		peak, _ := drive(t, p, rec, total, DefaultEmbedInFlight)
		for i := 0; i < total; i++ {
			h := <-handles
			if _, err := h.Resolve(context.Background()); err != nil {
				t.Fatalf("handle %d: %v", i, err)
			}
			select {
			case <-h.Done():
			default:
				t.Fatalf("handle %d resolved but Done is not closed", i)
			}
			select {
			case <-h.Started():
			default:
				t.Fatalf("handle %d resolved with Started open: it was never sent", i)
			}
		}
		if peak != DefaultEmbedInFlight {
			t.Fatalf("one submitter holding handles: peak in flight = %d, want the bound %d", peak, DefaultEmbedInFlight)
		}
		t.Logf("one submitter, %d handles held, bound %d, peak observed %d", total, DefaultEmbedInFlight, peak)
	})
}

// TestPool_BeyondTheDepthTheDoorWaitsInThePool is the back-pressure, restated for the
// pool's own queue (2026-09-07): with the bound's worth inside and AS MANY WAITING AS
// THERE ARE CONSUMERS, the next Submit does not return until a consumer frees — and the
// moment one does, it returns, and the request it admits is the one that had waited
// longest. A pool that took every submission into a list would return at once, and a
// caller could hand it a corpus; one that held only one would return later than the
// depth allows.
func TestPool_BeyondTheDepthTheDoorWaitsInThePool(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_BeyondTheDepthTheDoorWaitsInThePool")()
	testspan.Repeatable(t, "TestPool_BeyondTheDepthTheDoorWaitsInThePool", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, DefaultEmbedInFlight)
		e := queued(rec, d).(Dispatcher)
		atTheBound(t, p, rec, e.(Embedder), DefaultEmbedInFlight)

		// Fill the consumers.
		var inside []Pending
		for i := 0; i < DefaultEmbedInFlight; i++ {
			inside = append(inside, e.Submit(context.Background(), []string{fmt.Sprintf("in-%d", i)}))
			if ev := next(t, rec); !ev.enter {
				t.Fatalf("expected an entry, got %+v", ev)
			}
		}
		// The depth: one waiting per consumer, each Submit returning at once.
		var waiting []Pending
		for i := 0; i < DefaultEmbedInFlight; i++ {
			w := e.Submit(context.Background(), []string{fmt.Sprintf("waiting-%d", i)})
			select {
			case <-w.Started():
				t.Fatalf("a waiting request was sent while every consumer was busy")
			default:
			}
			waiting = append(waiting, w)
		}
		// Beyond it: Submit does not return.
		returned := make(chan Pending, 1)
		go func() { returned <- e.Submit(context.Background(), []string{"door"}) }()
		select {
		case <-returned:
			t.Fatalf("Submit returned with every consumer busy and the depth full: the pool is taking a backlog")
		case <-time.After(200 * time.Millisecond):
		}
		// A consumer frees: the longest-waiting request goes in, and the one at the door is
		// admitted.
		rec.release <- struct{}{}
		if ev := next(t, rec); ev.enter || !strings.HasPrefix(ev.text, "in-") {
			t.Fatalf("expected an exit of a held request, got %+v", ev)
		}
		if ev := next(t, rec); !ev.enter || ev.text != "waiting-0" {
			t.Fatalf("expected the longest-waiting request to enter, got %+v", ev)
		}
		var door Pending
		select {
		case door = <-returned:
		case <-time.After(10 * time.Second):
			t.Fatalf("Submit at the door did not return after a consumer freed")
		}
		// Drain, in order: each release lets exactly one out, and each exit lets the next
		// waiting request in. Every event is read, so no stand-in goroutine is left blocked.
		expect := []string{"waiting-1", "door"}
		for _, want := range expect {
			rec.release <- struct{}{}
			if ev := next(t, rec); ev.enter {
				t.Fatalf("expected an exit, got %+v", ev)
			}
			if ev := next(t, rec); !ev.enter || ev.text != want {
				t.Fatalf("expected %q to enter next, got %+v", want, ev)
			}
		}
		for i := 0; i < DefaultEmbedInFlight; i++ {
			rec.release <- struct{}{}
			if ev := next(t, rec); ev.enter {
				t.Fatalf("expected an exit, got %+v", ev)
			}
		}
		all := append(append(inside, waiting...), door)
		for _, h := range all {
			if _, err := h.Resolve(context.Background()); err != nil {
				t.Fatalf("resolve: %v", err)
			}
		}
		t.Logf("with %d inside and %d waiting, Submit waited in the pool and returned on the first release", DefaultEmbedInFlight, DefaultEmbedInFlight)
	})
}

// TestPool_ArrivalOrderHolds: N submitters, in an order the test establishes, reach the
// stand-in in that order — through the queue and through the door alike. The order is
// established by letting each door-waiter be admitted before the next is submitted; what
// the pin says is that admission and dispatch follow the owner's slice and nothing
// reorders it.
func TestPool_ArrivalOrderHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_ArrivalOrderHolds")()
	testspan.Repeatable(t, "TestPool_ArrivalOrderHolds", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, 1)
		e := queued(rec, d)

		call := func(text string) chan error {
			out := make(chan error, 1)
			go func() {
				_, err := e.Embed(context.Background(), text)
				out <- err
			}()
			return out
		}
		// A is inside; B is queued (depth 1); C waits at the door until B is dispatched.
		call("A")
		if ev := next(t, rec); !ev.enter || ev.text != "A" {
			t.Fatalf("got %+v", ev)
		}
		awaitReceived(t, p, 1) // A
		call("B")
		awaitReceived(t, p, 2) // B's submit message is received before C's is sent
		call("C")
		awaitReceived(t, p, 3)
		call("D")
		awaitReceived(t, p, 4)

		var saw []string
		for i := 0; i < 4; i++ {
			rec.release <- struct{}{}
			if ev := next(t, rec); ev.enter {
				t.Fatalf("expected an exit, got %+v", ev)
			}
			if i < 3 {
				ev := next(t, rec)
				if !ev.enter {
					t.Fatalf("expected an entry, got %+v", ev)
				}
				saw = append(saw, ev.text)
			}
		}
		if got := strings.Join(saw, ","); got != "B,C,D" {
			t.Fatalf("the stand-in saw %s after A; arrival order was B,C,D", got)
		}
	})
}

// TestPool_AWithdrawnJobIsRemovedAndNeverDispatched: a caller that gives up while its
// request is BEYOND the depth is told how many were ahead of it, its request is removed
// from the pool's queue, and the requests behind it move up — none of which the
// stand-in ever sees for the withdrawn one.
func TestPool_AWithdrawnJobIsRemovedAndNeverDispatched(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AWithdrawnJobIsRemovedAndNeverDispatched")()
	testspan.Repeatable(t, "TestPool_AWithdrawnJobIsRemovedAndNeverDispatched", func() {
		rec := newRecordingEmbedder()
		p, d := testPool(t, 1)
		e := queued(rec, d)

		go func() { _, _ = e.Embed(context.Background(), "A") }()
		if ev := next(t, rec); !ev.enter || ev.text != "A" {
			t.Fatalf("got %+v", ev)
		}
		awaitReceived(t, p, 1) // A
		go func() { _, _ = e.Embed(context.Background(), "B") }()
		awaitReceived(t, p, 2)
		ctxC, cancelC := context.WithCancel(context.Background())
		cErr := make(chan error, 1)
		go func() {
			_, err := e.Embed(ctxC, "C")
			cErr <- err
		}()
		awaitReceived(t, p, 3)
		dDone := make(chan error, 1)
		go func() {
			_, err := e.Embed(context.Background(), "D")
			dDone <- err
		}()
		awaitReceived(t, p, 4)

		cancelC()
		err := <-cErr
		if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "at the door") {
			t.Fatalf("C should have been abandoned at the door, got: %v", err)
		}
		if !strings.Contains(err.Error(), "1 ahead of it") {
			t.Fatalf("C had B queued ahead of it (A was in flight, not queued) and must be told so, got: %v", err)
		}
		t.Logf("C: %v", err)

		var saw []string
		for i := 0; i < 3; i++ {
			rec.release <- struct{}{}
			if ev := next(t, rec); ev.enter {
				t.Fatalf("expected an exit, got %+v", ev)
			}
			if i < 2 {
				ev := next(t, rec)
				saw = append(saw, ev.text)
			}
		}
		if got := strings.Join(saw, ","); got != "B,D" {
			t.Fatalf("after C withdrew the stand-in should see B then D, saw %s", got)
		}
		if err := <-dDone; err != nil {
			t.Fatalf("D: %v", err)
		}
	})
}

// failingEmbedder answers every request with an error, at once.
type failingEmbedder struct{ hits chan string }

func (f *failingEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	f.hits <- text
	return nil, errors.New("no")
}

// TestPool_AFailedJobFreesItsConsumer re-pins, on the mechanism, what
// TestCrossEncoder_TheGateSurvivesAFailedRanking pinned on the rerank gate: a job whose
// function returns an error frees the slot it held, so the pool's bound is reached again
// afterwards. There is no acquire/release pair left to leak; the break this catches is a
// worker that returns instead of looping.
func TestPool_AFailedJobFreesItsConsumer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AFailedJobFreesItsConsumer")()
	f := &failingEmbedder{hits: make(chan string, 64)}
	_, d := testPool(t, 1)
	e := queued(f, d)
	for i := 0; i < 5; i++ {
		if _, err := e.Embed(context.Background(), fmt.Sprintf("f%d", i)); err == nil {
			t.Fatalf("the stand-in fails every request")
		}
	}
	if got := len(f.hits); got != 5 {
		t.Fatalf("five failing requests through one consumer: %d reached the stand-in", got)
	}
}

// TestPool_ARetiredClientsQueuedWorkFailsAndItsReplacementIsSent is the retirement
// definition, and the reload state in one: two doors on one pool, the first with the
// bound in flight and more queued; it is retired; a request through the second door
// in the same instant is sent, the first door's queued requests fail WITHOUT being sent,
// what was in flight on it finishes and answers, and the pool and the second door are
// untouched. It is also the probe-under-contention pin (progress/2026-09-07-one-request-
// pool.md §4.5): the second door's first request — the new embedder's input-bound probe
// — waits behind at most one request per slot, never behind the retired door's backlog.
func TestPool_ARetiredClientsQueuedWorkFailsAndItsReplacementIsSent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_ARetiredClientsQueuedWorkFailsAndItsReplacementIsSent")()
	testspan.Repeatable(t, "TestPool_ARetiredClientsQueuedWorkFailsAndItsReplacementIsSent", func() {
		rec := newRecordingEmbedder()
		p, _ := testPool(t, DefaultEmbedInFlight)
		old := queued(rec, p.door(alwaysServed, 0))
		replacement := queued(rec, p.door(alwaysServed, 0))
		atTheBound(t, p, rec, old, DefaultEmbedInFlight)
		warmed := p.inspect().received

		type done struct {
			text string
			err  error
		}
		results := make(chan done, 16)
		call := func(e Embedder, text string) {
			go func() {
				_, err := e.Embed(context.Background(), text)
				results <- done{text, err}
			}()
		}
		for i := 0; i < DefaultEmbedInFlight; i++ {
			call(old, fmt.Sprintf("old-inflight-%d", i))
			if ev := next(t, rec); !ev.enter {
				t.Fatalf("expected an entry")
			}
		}
		call(old, "old-queued-1")
		call(old, "old-queued-2")
		// Both queued requests have reached the owner before the door is retired: the
		// warm-up's calls all completed (so the count before is settled), then the bound's
		// worth in flight and these two.
		awaitReceived(t, p, warmed+DefaultEmbedInFlight+2)

		_ = old.(io.Closer).Close()
		call(replacement, "probe")

		// The old door's queued requests fail now, unsent.
		for i := 0; i < 2; i++ {
			select {
			case d := <-results:
				if !strings.HasPrefix(d.text, "old-queued-") || !errors.Is(d.err, errClientClosed) {
					t.Fatalf("want an old queued request failed with errClientClosed, got %+v", d)
				}
				if strings.Contains(d.err.Error(), "context") {
					t.Fatalf("a retired request is not an abandoned one: %v", d.err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("the retired door's queued requests did not fail")
			}
		}
		// A submission through the retired door fails at once.
		if _, err := old.Embed(context.Background(), "old-after"); !errors.Is(err, errClientClosed) {
			t.Fatalf("after retirement: want errClientClosed, got %v", err)
		}
		// The in-flight ones finish and answer; the probe is the NEXT thing the stand-in
		// sees, after exactly one release — at most one request per slot ahead of it.
		rec.release <- struct{}{}
		if ev := next(t, rec); ev.enter || !strings.HasPrefix(ev.text, "old-inflight-") {
			t.Fatalf("expected an old in-flight exit, got %+v", ev)
		}
		if ev := next(t, rec); !ev.enter || ev.text != "probe" {
			t.Fatalf("the replacement's request should follow the first freed slot, got %+v", ev)
		}
		rec.release <- struct{}{}
		if ev := next(t, rec); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
		rec.release <- struct{}{}
		if ev := next(t, rec); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
		for i := 0; i < 3; i++ {
			d := <-results
			if d.err != nil {
				t.Fatalf("%s: %v — in-flight work on a retired door finishes, and the replacement's is sent", d.text, d.err)
			}
		}
		select {
		case ev := <-rec.events:
			t.Fatalf("the stand-in saw %+v: something of the retired door was sent", ev)
		default:
		}
	})
}

// TestPool_AQueuedAbandonmentIsNotABackendVerdict: an error the pool composed for a
// request that never left — a deadline that ended while queued, a retired client — is
// classified as the caller's, not the backend's, whichever context error it wraps.
// health.go used to call every DeadlineExceeded unreachable.
func TestPool_AQueuedAbandonmentIsNotABackendVerdict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPool_AQueuedAbandonmentIsNotABackendVerdict")()
	p := newPool("chat request", 1)
	t.Cleanup(p.close)
	for _, err := range []error{
		p.abandonedQueued(1, context.DeadlineExceeded),
		p.abandonedAtTheDoor(1, 3, context.DeadlineExceeded),
		p.abandonedBeforeQueued(context.DeadlineExceeded),
		p.closed(errClientClosed),
		fmt.Errorf("librarian: step 3: %w", p.abandonedQueued(1, context.DeadlineExceeded)),
	} {
		if got := classifyError(err); got.IsBackendVerdict() {
			t.Fatalf("%v was classified %s: a request that never left measured nothing about the backend", err, got.Kind)
		}
	}
	if got := classifyError(p.abandonedInFlight(context.DeadlineExceeded)); !got.IsBackendVerdict() {
		t.Fatalf("a deadline that ended a request IN FLIGHT is a measurement and stays one, got %s", got.Kind)
	}
}

// --- the wiring: what the constructors hand out ---

// TestNewEmbedderIsQueued is the WIRING pin: what NewEmbedder returns is a door onto the
// embedding pool, for every provider that embeds, and the batch capability of the
// provider behind it is neither lost nor invented.
func TestNewEmbedderIsQueued(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewEmbedderIsQueued")()
	oa, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oa.(io.Closer).Close() })
	q, ok := oa.(*queuedBatchEmbedder)
	if !ok {
		t.Fatalf("openai: NewEmbedder returned %T, want *queuedBatchEmbedder (the provider offers the array input)", oa)
	}
	if q.door.p != embedPool {
		t.Fatalf("openai: the embedder's door is not onto the embedding pool")
	}
	ge, err := NewEmbedder(LLMConfig{Provider: ProviderGemini, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ge.(io.Closer).Close() })
	if _, ok := ge.(*queuedEmbedder); !ok {
		t.Fatalf("gemini: NewEmbedder returned %T, want *queuedEmbedder", ge)
	}
	if _, ok := ge.(BatchEmbedder); ok {
		t.Fatalf("gemini: the queue must not invent a batch capability the provider lacks")
	}
}

// TestNewClientIsPooled is the same for the chat role: every provider's client comes
// back behind a door onto the chat pool, and the capturing client is that same door.
func TestNewClientIsPooled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewClientIsPooled")()
	for _, prov := range []string{ProviderOpenAI, ProviderAnthropic, ProviderGemini} {
		c, err := NewClient(LLMConfig{Provider: prov, BaseURL: "http://127.0.0.1:1", Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.(io.Closer).Close() })
		pw, ok := c.(*pooledClient)
		if !ok {
			t.Fatalf("%s: NewClient returned %T, want *pooledClient", prov, c)
		}
		if pw.door.p != chatPool {
			t.Fatalf("%s: the client's door is not onto the chat pool", prov)
		}
	}
	cc := NewCapturingClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if pw, ok := cc.Client.(*pooledClient); !ok || pw.door.p != chatPool {
		t.Fatalf("the capturing client is %T, want the pooled door every other chat client is", cc.Client)
	}
}

// loopbackEmbeddings is an OpenAI-shaped embeddings endpoint that behaves as the
// recording stand-in does: one event per entry and exit over the test's channel, held
// until released. It is what lets the WIRING be measured through NewEmbedder rather
// than read off a field.
func loopbackEmbeddings(t *testing.T, rec *recordingEmbedder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The SDK sends one text as a string and several as an array.
		var body struct {
			Input json.RawMessage `json:"input"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		var inputs []string
		var one string
		if json.Unmarshal(body.Input, &one) == nil {
			inputs = []string{one}
		} else {
			_ = json.Unmarshal(body.Input, &inputs)
		}
		if _, err := rec.Embed(r.Context(), strings.Join(inputs, "+")); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		data := make([]map[string]any, len(inputs))
		for i := range inputs {
			data[i] = map[string]any{"object": "embedding", "index": i, "embedding": []float64{1}}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data, "model": "m"})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// loopbackChat is the same for an OpenAI-shaped chat endpoint: the user text is the
// event's text.
func loopbackChat(t *testing.T, rec *recordingEmbedder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		text := ""
		if n := len(body.Messages); n > 0 {
			text = body.Messages[n-1].Content
		}
		if _, err := rec.Embed(r.Context(), text); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "x", "object": "chat.completion", "model": "m",
			"choices": []map[string]any{{"index": 0, "message": map[string]string{"role": "assistant", "content": "ok"}, "finish_reason": "stop"}},
			"usage":   map[string]int{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// TestTheConsumerCountIsTheSetting is the wiring of the setting, restated for the pool
// (2026-09-07): NewEmbedder hands LLMConfig.InFlight to the embedding pool, TWO
// embedders built against one stand-in add no pool — the peak under both together is the
// bound, not twice it, which is the reload state — and the default when the setting says
// nothing is DefaultEmbedInFlight. Measured at a loopback endpoint through the
// constructor, never read off a field.
func TestTheConsumerCountIsTheSetting(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheConsumerCountIsTheSetting")()
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	testspan.Repeatable(t, "TestTheConsumerCountIsTheSetting", func() {
		rec := newRecordingEmbedder()
		srv := loopbackEmbeddings(t, rec)

		const set = 3
		first, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", InFlight: set})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = first.(io.Closer).Close() })
		second, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", InFlight: set})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = second.(io.Closer).Close() })

		errs := make(chan error, 16)
		for i := 0; i < 8; i++ {
			go func(i int) {
				_, err := first.Embed(context.Background(), fmt.Sprintf("a-%d", i))
				errs <- err
			}(i)
			go func(i int) {
				_, err := second.Embed(context.Background(), fmt.Sprintf("b-%d", i))
				errs <- err
			}(i)
		}
		peak, _ := drive(t, embedPool, rec, 16, set)
		for i := 0; i < 16; i++ {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if peak != set {
			t.Fatalf("two embedders with InFlight %d against one stand-in: peak %d, want exactly %d", set, peak, set)
		}
		if _, ok := first.(Dispatcher); !ok {
			t.Fatalf("NewEmbedder's embedder is not a Dispatcher")
		}

		// Unset: the default, measured the same way.
		unset, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unset.(io.Closer).Close() })
		for i := 0; i < 8; i++ {
			go func(i int) {
				_, err := unset.Embed(context.Background(), fmt.Sprintf("u-%d", i))
				errs <- err
			}(i)
		}
		peak, _ = drive(t, embedPool, rec, 8, DefaultEmbedInFlight)
		for i := 0; i < 8; i++ {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if peak != DefaultEmbedInFlight {
			t.Fatalf("InFlight unset: peak %d, want DefaultEmbedInFlight %d", peak, DefaultEmbedInFlight)
		}
		t.Logf("two embedders at InFlight=%d: peak %d; unset: peak %d (DefaultEmbedInFlight)", set, peak, DefaultEmbedInFlight)
	})
}

// TestTheChatBoundIsTheSettingAndTwoClientsShareIt is the same for NewClient: thirty-two
// concurrent CreateMessage calls over two clients, never more than the chat bound inside
// the stand-in, exactly the bound at the peak, and the default when unset.
func TestTheChatBoundIsTheSettingAndTwoClientsShareIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheChatBoundIsTheSettingAndTwoClientsShareIt")()
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")
	testspan.Repeatable(t, "TestTheChatBoundIsTheSettingAndTwoClientsShareIt", func() {
		rec := newRecordingEmbedder()
		srv := loopbackChat(t, rec)

		ask := func(c Client, text string, errs chan error) {
			go func() {
				_, err := c.CreateMessage(context.Background(), CreateMessageParams{
					Messages: []Message{{Role: RoleUser, Content: []Block{{Type: BlockText, Text: text}}}},
				})
				errs <- err
			}()
		}

		const set = 3
		first, err := NewClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", InFlight: set})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = first.(io.Closer).Close() })
		second := NewCapturingClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", InFlight: set})
		t.Cleanup(func() { _ = second.Client.(io.Closer).Close() })

		errs := make(chan error, 32)
		for i := 0; i < 16; i++ {
			ask(first, fmt.Sprintf("a-%d", i), errs)
			ask(second, fmt.Sprintf("b-%d", i), errs)
		}
		peak, _ := drive(t, chatPool, rec, 32, set)
		for i := 0; i < 32; i++ {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if peak != set {
			t.Fatalf("two chat clients with InFlight %d: peak %d, want exactly %d", set, peak, set)
		}
		if got := len(second.Exchanges); got != 16 {
			t.Fatalf("the capturing client recorded %d exchanges for 16 calls", got)
		}

		unset, err := NewClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unset.(io.Closer).Close() })
		for i := 0; i < 8; i++ {
			ask(unset, fmt.Sprintf("u-%d", i), errs)
		}
		peak, _ = drive(t, chatPool, rec, 8, DefaultChatInFlight)
		for i := 0; i < 8; i++ {
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
		}
		if peak != DefaultChatInFlight {
			t.Fatalf("InFlight unset: peak %d, want DefaultChatInFlight %d", peak, DefaultChatInFlight)
		}
		t.Logf("two chat clients at InFlight=%d: peak %d; unset: peak %d (DefaultChatInFlight)", set, peak, DefaultChatInFlight)
	})
}

// TestEmbedRequestTimeoutIsTheCeilingAndNamesItself: the embedding client gets the same
// per-request bound the chat client has, from the same field, and when it is the ceiling
// that fires the error says so and says how long it was. When the CALLER's own deadline is
// the one that fires, the error is the caller's own and names no ceiling.
func TestEmbedRequestTimeoutIsTheCeilingAndNamesItself(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedRequestTimeoutIsTheCeilingAndNamesItself")()
	// An endpoint that never answers: it holds the request until the client gives up. The
	// body is drained first, because net/http only notices a client hanging up — and only
	// cancels r.Context() — once it has started reading past the body; a handler that
	// waits on the context with the body unread waits for itself, and srv.Close then
	// waits for the handler. stop is the way out for any handler still parked at cleanup.
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	t.Cleanup(func() { close(stop); srv.Close() })
	t.Setenv("OPENAI_API_KEY", "placeholder-for-a-loopback-stand-in")

	const ceiling = 100 * time.Millisecond
	e, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", RequestTimeout: ceiling})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.(io.Closer).Close() })

	started := time.Now()
	_, err = e.Embed(context.Background(), "probe")
	took := time.Since(started)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want DeadlineExceeded from the ceiling, got %v after %s", err, took)
	}
	if !strings.Contains(err.Error(), "request_timeout ceiling") || !strings.Contains(err.Error(), ceiling.String()) {
		t.Fatalf("the error must name the ceiling and its length, got: %v", err)
	}
	if took > 10*time.Second {
		t.Fatalf("the ceiling is %s and the call took %s", ceiling, took)
	}
	t.Logf("Embed against a silent endpoint: %v (after %s)", err, took.Round(time.Millisecond))

	_, err = e.(BatchEmbedder).EmbedBatch(context.Background(), []string{"a", "b"})
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "request_timeout ceiling") {
		t.Fatalf("EmbedBatch must have the same ceiling and name it, got: %v", err)
	}

	// The caller's own, shorter deadline: the ceiling did not fire and is not named.
	long, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m", RequestTimeout: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = long.(io.Closer).Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = long.Embed(ctx, "probe")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want the caller's DeadlineExceeded, got %v", err)
	}
	if strings.Contains(err.Error(), "request_timeout ceiling") {
		t.Fatalf("the caller's own deadline fired; the error must not blame the ceiling: %v", err)
	}
	t.Logf("Embed under the caller's own 50ms deadline: %v", err)
}
