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
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/openai/openai-go/v3"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"google.golang.org/genai"
)

// The holding state, pinned with NO endpoint and NO model: a stand-in the TEST answers
// one request at a time, so which requests reach it and in what order is the test's
// decision rather than a schedule's. Everything the stand-in reports is read on the
// test's own goroutine, for pool_test.go's reason: a counter written from workers and
// read from a test measures nothing and passes.
//
// What is asserted here and not in pool_test.go: the pool's belief about the ENDPOINT.
// Those pins run through a door that reads every outcome as the endpoint serving
// (alwaysServed), because they are about the bound and the order; these open doors with
// the SHIPPED reading (serviceOf), so a refusal here is read exactly as a refusal in
// production is.

// gate is a stand-in endpoint the test drives. A request that reaches it appears on
// arrived at once — buffered, so a dispatch the test did not expect can be COUNTED
// rather than deadlocking — and then waits for the test to answer it.
type gate struct {
	arrived chan string
	answer  chan error
}

func newGate() *gate {
	return &gate{arrived: make(chan string, 64), answer: make(chan error)}
}

func (g *gate) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	select {
	case g.arrived <- text:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	select {
	case err := <-g.answer:
		if err != nil {
			return nil, err
		}
		return vector.New([]float64{1})
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// took reads the next request that reached the stand-in, or fails.
func (g *gate) took(t *testing.T) string {
	t.Helper()
	select {
	case text := <-g.arrived:
		return text
	case <-time.After(10 * time.Second):
		t.Fatalf("no request reached the stand-in in 10s")
		return ""
	}
}

// refuse answers the request now at the stand-in the way a refused connection does: no
// status reached us, which is what serviceOf reads as the endpoint not serving it.
func (g *gate) refuse(t *testing.T) {
	t.Helper()
	g.reply(t, errRefused)
}

// serve answers it with a vector.
func (g *gate) serve(t *testing.T) { t.Helper(); g.reply(t, nil) }

func (g *gate) reply(t *testing.T, err error) {
	t.Helper()
	select {
	case g.answer <- err:
	case <-time.After(10 * time.Second):
		t.Fatalf("nothing was waiting at the stand-in to answer")
	}
}

// errRefused is the shape net/http actually returns for a refused connection — a
// *url.Error over a *net.OpError over ECONNREFUSED — and not a string that reads like
// one. serviceOf recognises the type; a stand-in error that merely SAID "connection
// refused" would be read as the endpoint answering, which is what a reply Shoka would not
// use is, and the pins would then be measuring nothing.
var errRefused error = &url.Error{
	Op:  "Post",
	URL: "http://127.0.0.1:1/v1/embeddings",
	Err: &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED},
}

// standIn is the endpoint identity these pools are built for. It is a string because that
// is what identifies an endpoint to a pool (client.go, endpointID: the wire and the
// address); the pins here never re-point a pool, so any one value serves, and the pin that
// IS about re-pointing supplies two of its own.
const standIn = "stand-in @ nowhere"

// holdingPool is a pool of the test's own with the SHIPPED reading on its door.
//
// It no longer takes a cadence. There is none: until 2026-09-10 a pool that had measured
// its endpoint not serving armed a timer for one `request_timeout` and dispatched nothing
// at all until it fired, and every pin here had to pass a duration long enough not to
// elapse so that "not dispatched" was observable. What replaced it is the level (pool.go),
// which needs no clock: at its floor the pool dispatches the head of the queue and nothing
// else, and the head's outcome is what decides the next.
func holdingPool(t *testing.T, consumers int) (*pool, *door) {
	return holdingPoolCeiling(t, consumers, 0)
}

// holdingPoolCeiling is the same with the role's request ceiling on the door.
func holdingPoolCeiling(t *testing.T, consumers int, ceiling time.Duration) (*pool, *door) {
	t.Helper()
	p := newPool("embedding request", consumers)
	t.Cleanup(p.close)
	p.builtFor(standIn)
	return p, p.door(serviceOf, ceiling)
}

// call issues one Embed on its own goroutine and returns the channel its outcome
// arrives on.
func call(e Embedder, text string) chan error {
	out := make(chan error, 1)
	go func() {
		_, err := e.Embed(context.Background(), text)
		out <- err
	}()
	return out
}

// awaitReceived returns once the pool's owner has taken n submissions off its submit
// channel, which is the fact a test needs before it starts the next caller so that arrival
// order is the order the test says: a request that has been RECEIVED is in the queue (the
// owner always receives, and admission is a separate act), and one that has not is not.
//
// The count is read by asking the owner, so the read cannot get ahead of the owner's own
// loop; what is polled is the monotone count itself, because the owner announces nothing
// when it takes a submission. The ten-second bound is a hang bound on a goroutine reaching
// a channel (testspan.InProcessLatency, 81µs) — a loaded machine cannot reach it.
func awaitReceived(t *testing.T, p *pool, n int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for p.inspect().received < n {
		if time.Now().After(deadline) {
			t.Fatalf("the pool received %d submissions, wanted %d", p.inspect().received, n)
		}
		time.Sleep(time.Millisecond)
	}
}

func waitErr(t *testing.T, out chan error) error {
	t.Helper()
	select {
	case err := <-out:
		return err
	case <-time.After(10 * time.Second):
		t.Fatalf("the caller's request never resolved")
		return nil
	}
}

// TestTheEndpointUnservedTwiceOnOneRequestHolds is the CONDITION, and it is the whole of
// it: the request the endpoint most recently did not serve was sent again and was not
// served again. One failure is an EVENT and enters nothing; the second observation of the
// same request is what makes it a state, and nothing counts anything.
//
// It also pins what the retry is: the SAME request, on the same slot, without going back
// into the queue — the stand-in sees the same text twice with no other request between.
func TestTheEndpointUnservedTwiceOnOneRequestHolds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheEndpointUnservedTwiceOnOneRequestHolds")()
	g := newGate()
	_, d := holdingPool(t, 1)
	e := queued(g, d)

	out := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("first attempt: the stand-in saw %q", got)
	}
	if f, holding := d.holding(); holding {
		t.Fatalf("nothing has failed yet and the pool is holding since %v: %v", f.Since, f.Cause)
	}
	g.refuse(t)

	// One failure is an event. The same request goes again, on the same slot.
	if got := g.took(t); got != "A" {
		t.Fatalf("the retry must be the same request, the stand-in saw %q", got)
	}
	g.refuse(t)

	if err := waitErr(t, out); !errors.Is(err, errRefused) {
		t.Fatalf("the caller gets the last attempt's error, got %v", err)
	}

	// RE-PINNED 2026-09-10. What stood here asserted "and a third submission is not
	// sent": the next request was held, never reached the endpoint, and its own context
	// ended its wait. That is no longer right and was the defect this directive removes —
	// the pool armed a timer for one `request_timeout` and dispatched NOTHING to anybody
	// until it fired, so the caller that paid was the next one, with no ceiling of its
	// own and nothing telling it what it was waiting for
	// (reports/2026-09-10-inside-the-pool.md §3).
	//
	// What is asserted instead is what the mechanism that replaced it does: the level is
	// at its floor, so the next request IS sent — one, alone, as the head of the queue,
	// which is the probe the old mechanism dispatched anyway after waiting a cadence for
	// no derivable reason. A caller BEHIND it waits, and that caller is the one told it
	// was held.
	out = call(e, "B")
	if got := g.took(t); got != "B" {
		t.Fatalf("the next request is the probe and must be sent; the stand-in saw %q", got)
	}
	// B's DISPATCH is the barrier for reading what the pool believes. A caller's error
	// is delivered from inside job.exec, before the worker sends its report to the
	// owner, so a read taken straight after A returned would be a read taken
	// mid-message — and under load it is. The owner cannot dispatch B without having
	// processed A's report first, so once B has reached the stand-in the belief is in.
	f, holding := d.holding()
	if !holding {
		t.Fatalf("one request unserved twice: the pool is not holding")
	}
	if !errors.Is(f.Cause, errRefused) {
		t.Fatalf("the holding cause is the endpoint's last answer, got %v", f.Cause)
	}
	if f.Since.IsZero() {
		t.Fatalf("holding since when? %+v", f)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := e.Embed(ctx, "C")
	var hb *held
	if !errors.As(err, &hb) {
		t.Fatalf("a request queued behind the probe got %T: %v", err, err)
	}
	if n := len(g.arrived); n != 0 {
		t.Fatalf("%d further requests reached the endpoint beside the probe", n)
	}
	g.serve(t)
	if err := waitErr(t, out); err != nil {
		t.Fatalf("the probe was served, so its caller gets the answer: %v", err)
	}
	t.Logf("unserved twice on one request; holding since %s, cause %v; the next request was sent as the probe and the one behind it was %v",
		f.Since.Format(time.RFC3339Nano), f.Cause, err)
}

// TestTheEndpointUnservedOnceThenServingDoesNotHold is the complement, and it is why the
// condition is two observations of one request rather than one: an endpoint that dropped
// one request and answered its retry is working, and a pool that held on the first
// failure would stop feeding an endpoint that is serving.
func TestTheEndpointUnservedOnceThenServingDoesNotHold(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheEndpointUnservedOnceThenServingDoesNotHold")()
	g := newGate()
	_, d := holdingPool(t, 1)
	e := queued(g, d)

	out := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("first attempt: %q", got)
	}
	g.refuse(t)
	if got := g.took(t); got != "A" {
		t.Fatalf("retry: %q", got)
	}
	g.serve(t)

	if err := waitErr(t, out); err != nil {
		t.Fatalf("the retry was served, so the caller gets the answer: %v", err)
	}
	if f, holding := d.holding(); holding {
		t.Fatalf("one failure then a served retry must not hold; holding since %v: %v", f.Since, f.Cause)
	}
	// The next request goes straight through.
	out = call(e, "B")
	if got := g.took(t); got != "B" {
		t.Fatalf("the pool did not dispatch after a served retry, it saw %q", got)
	}
	g.serve(t)
	if err := waitErr(t, out); err != nil {
		t.Fatalf("B: %v", err)
	}
}

// TestTheProbeIsACallersOwnRequestAndRecoveryReleasesTheRestInOrder is the probe and the
// recovery in one, because the probe IS the recovery: the head of the queue is dispatched
// as a real request a real caller asked for, its answer goes to that caller, and being
// served is what clears the state and lets everything behind it through in the order it
// was submitted.
//
// A synthetic probe would be a request nobody wanted, costing the endpoint a decode it
// will not use and answered by a different path than the one being watched. This pin
// fails if one is used: B's own caller would not get B's vector.
func TestTheProbeIsACallersOwnRequestAndRecoveryReleasesTheRestInOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheProbeIsACallersOwnRequestAndRecoveryReleasesTheRestInOrder")()
	g := newGate()
	// What is being pinned here is WHICH request is sent and to whom its answer goes.
	p, d := holdingPool(t, 1)
	e := queued(g, d)

	failing := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("A: %q", got)
	}
	// B, C and D queue behind A while it is still in flight, in an order the test
	// establishes the way TestPool_ArrivalOrderHolds establishes it.
	awaitReceived(t, p, 1) // A
	outB := call(e, "B")
	awaitReceived(t, p, 2)
	outC := call(e, "C")
	awaitReceived(t, p, 3)
	outD := call(e, "D")
	awaitReceived(t, p, 4)

	g.refuse(t)
	if got := g.took(t); got != "A" {
		t.Fatalf("retry: %q", got)
	}
	g.refuse(t)
	if err := waitErr(t, failing); !errors.Is(err, errRefused) {
		t.Fatalf("A: %v", err)
	}

	// The probe is the head of the queue, and it is B.
	if got := g.took(t); got != "B" {
		t.Fatalf("the probe must be the head of the queue; the stand-in saw %q", got)
	}
	if n := len(g.arrived); n != 0 {
		t.Fatalf("%d further requests went out beside the probe", n)
	}
	g.serve(t)
	if err := waitErr(t, outB); err != nil {
		t.Fatalf("the probe's answer must reach the caller who submitted it: %v", err)
	}
	if f, holding := d.holding(); holding {
		t.Fatalf("the probe was served and the pool is still holding since %v: %v", f.Since, f.Cause)
	}

	// Recovery: everything held proceeds, in the order it was submitted.
	for _, want := range []string{"C", "D"} {
		if got := g.took(t); got != want {
			t.Fatalf("held work must proceed in submission order; wanted %q, the stand-in saw %q", want, got)
		}
		g.serve(t)
	}
	if err := waitErr(t, outC); err != nil {
		t.Fatalf("C: %v", err)
	}
	if err := waitErr(t, outD); err != nil {
		t.Fatalf("D: %v", err)
	}
}

// TestAHeldSubmittersOwnContextStillBoundsItAndItsErrorSaysHeld is what a caller gets.
//
// Three things, and the third is a change to an existing classification: the wait is
// bounded by the caller's OWN context and by nothing the pool imposes; the error says the
// request was HELD, not sent, and carries the endpoint's last answer; and it classifies as
// a backend verdict rather than as a cancellation, because the reason it never left is a
// measurement the probe made and the caller is entitled to it.
func TestAHeldSubmittersOwnContextStillBoundsItAndItsErrorSaysHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAHeldSubmittersOwnContextStillBoundsItAndItsErrorSaysHeld")()
	g := newGate()
	_, d := holdingPool(t, 1)
	e := queued(g, d)

	out := call(e, "A")
	g.took(t)
	g.refuse(t)
	g.took(t)
	g.refuse(t)
	waitErr(t, out)

	// The level is at its floor, so ONE request is dispatched: B is it, and it sits at
	// the stand-in. Its dispatch is also the barrier for reading the pool's belief (see
	// TestTheEndpointUnservedTwiceOnOneRequestHolds). C is the subject — queued behind
	// an endpoint the pool has measured not serving, which is the interval this pin is
	// about.
	probe := call(e, "B")
	if got := g.took(t); got != "B" {
		t.Fatalf("the head must be dispatched as the probe; the stand-in saw %q", got)
	}
	if _, holding := d.holding(); !holding {
		t.Fatalf("setup: the pool is not holding")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := e.Embed(ctx, "C")
	waited := time.Since(started)

	var hb *held
	if !errors.As(err, &hb) {
		t.Fatalf("want a held error, got %T: %v", err, err)
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a held caller's own context is still what bounds it; the error does not carry it: %v", err)
	}
	if waited > 5*time.Second {
		t.Fatalf("the caller waited %s for a 150ms context: the pool imposed a bound of its own", waited)
	}
	if !strings.Contains(err.Error(), "held, not sent") {
		t.Fatalf("the error must distinguish held from sent: %q", err.Error())
	}
	if !strings.Contains(err.Error(), errRefused.Error()) {
		t.Fatalf("the error must carry the endpoint's last answer: %q", err.Error())
	}

	got := classifyError(err)
	if got.Kind != HealthUnreachable {
		t.Fatalf("a held request classifies as %s; it must be %s — the probe measured the endpoint",
			got.Kind, HealthUnreachable)
	}
	if !got.IsBackendVerdict() {
		t.Fatalf("a held request is evidence about the backend and must reach the card")
	}
	// The complement, unchanged: a request abandoned in a queue that was merely full
	// measured nothing and stays a cancellation.
	p := &pool{subject: "embedding request"}
	if k := classifyError(p.abandonedQueued(2, context.DeadlineExceeded)); k.Kind != HealthCancelled {
		t.Fatalf("a queue that was merely full measures nothing; got %s", k.Kind)
	}
	g.serve(t)
	if err := waitErr(t, probe); err != nil {
		t.Fatalf("the probe: %v", err)
	}
	t.Logf("held error: %v", err)
}

// TestAtMostOneIsDispatchedWhileTheEndpointIsNotServing counts what reaches the stand-in,
// which is the only way to assert it: reading the pool's own state back would ask the
// mechanism whether it did what it says it does.
//
// The bound is two and the level has fallen to one, so a pool that had ignored the outcome
// would send two of the four at once and be caught, and one that had stopped entirely
// would send none — which is what it used to do.
//
// RE-PINNED 2026-09-10. It was TestNothingIsDispatchedWhileHolding, and it asserted that
// ZERO of four requests reached the endpoint while the pool was holding. That is what this
// directive removes: nothing decided the cadence those four were waiting for, none of them
// was told what it was waiting for, and the endpoint in the run that exposed it was
// answering throughout. The floor of one is what replaced the stop, so the assertion moves
// from "none" to "exactly one, and the other three are told why they are behind it".
func TestAtMostOneIsDispatchedWhileTheEndpointIsNotServing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAtMostOneIsDispatchedWhileTheEndpointIsNotServing")()
	g := newGate()
	_, d := holdingPool(t, 2)
	e := queued(g, d)

	out := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("A: %q", got)
	}
	g.refuse(t)
	if got := g.took(t); got != "A" {
		t.Fatalf("retry: %q", got)
	}
	g.refuse(t)
	waitErr(t, out)

	// Four callers arrive. The first is the head and is dispatched; it sits at the
	// stand-in unanswered for the whole of the rest of this pin, and its dispatch is the
	// barrier for reading the pool's belief (see
	// TestTheEndpointUnservedTwiceOnOneRequestHolds).
	probe := call(e, "probe")
	if got := g.took(t); got != "probe" {
		t.Fatalf("the head must be dispatched; the stand-in saw %q", got)
	}
	if _, holding := d.holding(); !holding {
		t.Fatalf("setup: the pool is not holding")
	}
	for i := 0; i < 3; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_, err := e.Embed(ctx, fmt.Sprintf("behind-%d", i))
		cancel()
		var hb *held
		if !errors.As(err, &hb) {
			t.Fatalf("request %d queued behind the probe got %T: %v", i, err, err)
		}
	}
	if n := len(g.arrived); n != 0 {
		var saw []string
		for len(g.arrived) > 0 {
			saw = append(saw, <-g.arrived)
		}
		t.Fatalf("%d requests reached the endpoint beside the probe, with the level at its floor and the bound 2: %v", n, saw)
	}
	g.serve(t)
	if err := waitErr(t, probe); err != nil {
		t.Fatalf("the probe: %v", err)
	}
	t.Logf("bound 2, level at its floor: one request dispatched, three behind it each told it was held")
}

// TestTheThreeRolesHoldIndependently: the state is a pool's, and there are three pools.
// A chat endpoint that has stopped serving must not stop a project being indexed.
func TestTheThreeRolesHoldIndependently(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheThreeRolesHoldIndependently")()
	testspan.Repeatable(t, "TestTheThreeRolesHoldIndependently", func() {
		if chatPool == embedPool || embedPool == rankingPool || chatPool == rankingPool {
			t.Fatalf("the three roles must be three pools")
		}
		gs := map[string]*gate{}
		ds := map[string]*door{}
		es := map[string]Embedder{}
		for _, role := range []string{"chat request", "embedding request", "ranking"} {
			g := newGate()
			p := newPool(role, 1)
			t.Cleanup(p.close)
			p.builtFor(standIn)
			d := p.door(serviceOf, 0)
			gs[role], ds[role], es[role] = g, d, queued(g, d)
		}

		// One role's endpoint stops serving.
		failing := "chat request"
		out := call(es[failing], "A")
		gs[failing].took(t)
		gs[failing].refuse(t)
		gs[failing].took(t)
		gs[failing].refuse(t)
		waitErr(t, out)
		// The next dispatch on the failing role is the barrier (see
		// TestTheEndpointUnservedTwiceOnOneRequestHolds); it is left at the stand-in.
		go func() { _, _ = es[failing].Embed(context.Background(), "probe") }()
		gs[failing].took(t)
		if _, holding := ds[failing].holding(); !holding {
			t.Fatalf("%s: not holding", failing)
		}

		// The other two are untouched, and their requests go out and are served.
		for _, role := range []string{"embedding request", "ranking"} {
			if f, holding := ds[role].holding(); holding {
				t.Fatalf("%s is holding because %s is; since %v: %v", role, failing, f.Since, f.Cause)
			}
			o := call(es[role], "B")
			if got := gs[role].took(t); got != "B" {
				t.Fatalf("%s: %q", role, got)
			}
			gs[role].serve(t)
			if err := waitErr(t, o); err != nil {
				t.Fatalf("%s: %v", role, err)
			}
		}
	})
}

// TestTheDispatchersReadingIsNotTheStatusCards pins the two rows where the two readings
// of one error differ, which is the whole reason serviceOf exists beside classifyError.
// A single function with a flag would let these two drift into one.
func TestTheDispatchersReadingIsNotTheStatusCards(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDispatchersReadingIsNotTheStatusCards")()
	rateLimited := &openai.Error{StatusCode: 429}
	if got := classifyError(rateLimited); got.Kind != HealthReady {
		t.Fatalf("the card reads a 429 as %s; it has always read it as %s (auth and model are valid)", got.Kind, HealthReady)
	}
	if read, _ := serviceOf(rateLimited); read != endpointUnserved {
		t.Fatalf("the dispatcher must read a 429 as not served, got %v", read)
	}

	ceiling := &ceilingExceeded{ceiling: 90 * time.Second, err: context.DeadlineExceeded}
	if got := classifyError(ceiling); got.Kind != HealthUnreachable {
		t.Fatalf("the card reads a ceiling as %s, want %s", got.Kind, HealthUnreachable)
	}
	if read, _ := serviceOf(ceiling); read != endpointNotServing {
		t.Fatalf("the ceiling is a state on its own and is NOT sent again; got %v", read)
	}
	if !strings.Contains(ceiling.Error(), "request_timeout ceiling") {
		t.Fatalf("the ceiling error's own words changed: %q", ceiling.Error())
	}

	// A verdict is the endpoint working: the same request would get the same answer,
	// so it is not sent again and nothing holds.
	for _, code := range []int{400, 401, 403, 404, 422} {
		if read, _ := serviceOf(&openai.Error{StatusCode: code}); read != endpointServed {
			t.Fatalf("a %d is the endpoint's verdict on the request, got %v", code, read)
		}
	}
	for _, code := range []int{500, 502, 503} {
		if read, _ := serviceOf(&openai.Error{StatusCode: code}); read != endpointUnserved {
			t.Fatalf("a %d is not served, got %v", code, read)
		}
	}
	// Nothing was measured.
	p := &pool{subject: "embedding request"}
	for _, err := range []error{
		context.Canceled,
		p.abandonedQueued(2, context.DeadlineExceeded),
		p.closed(errClientClosed),
		p.heldBack(time.Now(), errRefused, context.DeadlineExceeded),
		&MissingCredentialError{Provider: "voyage", Vars: []string{"VOYAGE_API_KEY"}},
	} {
		if read, _ := serviceOf(err); read != nothingMeasured {
			t.Fatalf("%v measured nothing about the endpoint, read as %v", err, read)
		}
	}
	// A ranking reply that arrived and did not parse is the endpoint answering.
	if read, _ := serviceOf(&RankError{Provider: "p", StatusCode: 200, Problem: "unparseable reply"}); read != endpointServed {
		t.Fatalf("a 200 that would not parse is the endpoint answering")
	}
	// No status reached us at all, and the transport says so by TYPE.
	for _, err := range []error{
		errRefused,
		&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET},
		fmt.Errorf("reading the reply: %w", io.ErrUnexpectedEOF),
		fmt.Errorf("waiting: %w", context.DeadlineExceeded),
	} {
		if read, _ := serviceOf(err); read != endpointUnserved {
			t.Fatalf("%v is the endpoint not serving, read as %v", err, read)
		}
	}

	// And the direction that keeps a bad ANSWER from stopping a working endpoint: every
	// error the roles compose above the transport is a reply that ARRIVED, so it is the
	// endpoint serving. Read the other way each of these would be sent again, and an
	// endpoint answering the same wrong shape twice would hold the whole role.
	for _, err := range []error{
		fmt.Errorf("embedding response contained no data"),
		fmt.Errorf("embedding response carried 3 vectors for 4 inputs"),
		fmt.Errorf("embedding response repeated index 2"),
		fmt.Errorf("gemini embedding response contained no embeddings"),
		fmt.Errorf("%w: pair 1 scored 1 then 1.08", ErrJudgeNotReproducible),
	} {
		if read, _ := serviceOf(err); read != endpointServed {
			t.Fatalf("%q is a reply that arrived; the endpoint served it. Read as %v", err, read)
		}
	}
}

// TestTheRetryHonoursTheWaitTheEndpointStatedAndNoOther: the only duration a retry waits
// is one the endpoint named. There is no backoff, no jitter and no default, because a
// wait of a length this process invents is a number from nowhere.
func TestTheRetryHonoursTheWaitTheEndpointStatedAndNoOther(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRetryHonoursTheWaitTheEndpointStatedAndNoOther")()
	// Seconds, the common form.
	resp := &http.Response{Header: http.Header{}}
	resp.Header.Set("Retry-After", "3")
	if got := statedWait(resp); got != 3*time.Second {
		t.Fatalf("Retry-After: 3 is %v", got)
	}
	// An HTTP date.
	resp.Header.Set("Retry-After", time.Now().Add(30*time.Second).UTC().Format(http.TimeFormat))
	if got := statedWait(resp); got <= 0 || got > 31*time.Second {
		t.Fatalf("an HTTP-date Retry-After read as %v", got)
	}
	// A date already past, an unparseable value, no header, and a synthetic error whose
	// Response is nil: each states nothing.
	resp.Header.Set("Retry-After", time.Now().Add(-time.Minute).UTC().Format(http.TimeFormat))
	if got := statedWait(resp); got != 0 {
		t.Fatalf("a Retry-After already past states nothing, got %v", got)
	}
	resp.Header.Set("Retry-After", "soon")
	if got := statedWait(resp); got != 0 {
		t.Fatalf("an unreadable Retry-After states nothing, got %v", got)
	}
	if got := statedWait(&http.Response{Header: http.Header{}}); got != 0 {
		t.Fatalf("no header states nothing, got %v", got)
	}
	if got := statedWait(nil); got != 0 {
		t.Fatalf("a synthetic error carries no response and states nothing, got %v", got)
	}
	// And an error that reached us with no header retries with no wait at all.
	if _, wait := serviceOf(errRefused); wait != 0 {
		t.Fatalf("a refused connection states no wait; got %v", wait)
	}
	// Where the endpoint stated one, it is carried to the pool.
	rl := &openai.Error{StatusCode: 429, Response: resp}
	resp.Header.Set("Retry-After", "2")
	if read, wait := serviceOf(rl); read != endpointUnserved || wait != 2*time.Second {
		t.Fatalf("a 429 with a stated wait read as (%v, %v)", read, wait)
	}
	// The ranking role has no SDK to reach the header through, so its transport reads
	// it into the error instead.
	if read, wait := serviceOf(&RankError{StatusCode: 503, RetryAfter: 5 * time.Second}); read != endpointUnserved || wait != 5*time.Second {
		t.Fatalf("the ranking role's stated wait read as (%v, %v)", read, wait)
	}
}

// TestAGeminiRateLimitsStatedWaitIsReachedThroughDetails is item DO: genai.APIError
// carries no headers, so a Gemini 429's Retry-After is unreachable that way — but Google's
// standard error model states the same fact in the error BODY, as a google.rpc.RetryInfo
// entry in Details carrying retryDelay (a protobuf Duration string). That is reachable, and
// now read.
func TestAGeminiRateLimitsStatedWaitIsReachedThroughDetails(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAGeminiRateLimitsStatedWaitIsReachedThroughDetails")()
	stated := genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED", Details: []map[string]any{
		{"@type": "type.googleapis.com/google.rpc.Help"}, // a real error carries more than one
		{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "30s"},
	}}
	if read, wait := serviceOf(stated); read != endpointUnserved || wait != 30*time.Second {
		t.Fatalf("a Gemini 429 with a RetryInfo detail read as (%v, %v)", read, wait)
	}
	// Absent, malformed, or a non-positive delay all state nothing — the wire's
	// pre-existing behaviour, not a new failure mode.
	unstated := genai.APIError{Code: 429, Status: "RESOURCE_EXHAUSTED"}
	if read, wait := serviceOf(unstated); read != endpointUnserved || wait != 0 {
		t.Fatalf("a Gemini 429 with no RetryInfo detail read as (%v, %v), want an immediate retry", read, wait)
	}
	malformed := genai.APIError{Code: 429, Details: []map[string]any{
		{"@type": "type.googleapis.com/google.rpc.RetryInfo", "retryDelay": "not a duration"},
	}}
	if read, wait := serviceOf(malformed); read != endpointUnserved || wait != 0 {
		t.Fatalf("an unparseable retryDelay read as (%v, %v), want it to state nothing", read, wait)
	}
	if got := retryInfoWait(nil); got != 0 {
		t.Fatalf("no details states nothing, got %v", got)
	}
}

// --- the wiring: what the constructors hand out ---

// TestTheShippedRolesRetryOnceAndTheSDKsDoNot is the wiring pin, and it is item CP's own
// closing condition: an endpoint that refuses and then serves, reached through
// NewEmbedder rather than through a pool the test built.
//
// It counts the requests that ARRIVE, which is the only thing that can tell the two
// retries apart. openai-go retried twice inside the context Shoka hands it, so "one round
// trip" was one, two or three attempts and nothing above the SDK could say which; with
// its retries off and the dispatcher's one in their place, one Embed against an endpoint
// that never serves is exactly two requests. Six would be the SDK still retrying inside
// each of ours; one would be nothing retrying at all.
func TestTheShippedRolesRetryOnceAndTheSDKsDoNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheShippedRolesRetryOnceAndTheSDKsDoNot")()
	var seen atomic.Int64
	var refuseFirst atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen.Add(1) <= refuseFirst.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, `{"error":{"message":"upstream is restarting","type":"server_error"}}`)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"object": "list", "model": "m",
			"data": []map[string]any{{"object": "embedding", "index": 0, "embedding": []float64{1}}},
		})
	}))
	t.Cleanup(srv.Close)

	e, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: srv.URL, Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = e.(io.Closer).Close() })
	d := e.(*queuedBatchEmbedder).door

	t.Run("unserved once, then served: the caller gets the answer and nothing holds", func(t *testing.T) {
		seen.Store(0)
		refuseFirst.Store(1)
		v, err := e.Embed(context.Background(), "one")
		if err != nil {
			t.Fatalf("the second attempt was served, so the caller gets the vector: %v", err)
		}
		if v == nil {
			t.Fatalf("no vector")
		}
		if got := seen.Load(); got != 2 {
			t.Fatalf("the endpoint saw %d requests for one Embed; the dispatcher retries ONCE", got)
		}
		if f, holding := d.holding(); holding {
			t.Fatalf("the retry was served and the role is holding since %v: %v", f.Since, f.Cause)
		}
	})

	t.Run("unserved twice: two requests, not six, and the role holds", func(t *testing.T) {
		seen.Store(0)
		// Four, not two: the first Embed's attempt and retry are the subject, and the
		// barrier call below is two more that must also be refused — a served one
		// would clear the very belief this subtest is about.
		refuseFirst.Store(4)
		if _, err := e.Embed(context.Background(), "two"); err == nil {
			t.Fatalf("both attempts were refused; the caller must get the endpoint's error")
		}
		if got := seen.Load(); got != 2 {
			t.Fatalf("the endpoint saw %d requests for one Embed: with the SDK's own two retries on it is six, "+
				"with nothing retrying it is one, and with the dispatcher's one it is two", got)
		}
		// A further call is the barrier for reading the pool's belief: it can only have
		// been dispatched after the first one's report reached the owner (see
		// TestTheEndpointUnservedTwiceOnOneRequestHolds).
		if _, err := e.Embed(context.Background(), "again"); err == nil {
			t.Fatalf("the endpoint refuses every request in this subtest")
		}
		f, holding := d.holding()
		if !holding {
			t.Fatalf("one request unserved twice through the shipped wiring: the role is not holding")
		}
		t.Logf("holding since %s, cause %v", f.Since.Format(time.RFC3339Nano), f.Cause)
	})

	t.Run("the probe is the next caller's request, and being served recovers", func(t *testing.T) {
		seen.Store(0)
		refuseFirst.Store(0)
		if _, err := e.Embed(context.Background(), "three"); err != nil {
			t.Fatalf("the probe was served, so its caller gets the vector: %v", err)
		}
		if got := seen.Load(); got != 1 {
			t.Fatalf("the probe is ONE request, the endpoint saw %d", got)
		}
		if f, holding := d.holding(); holding {
			t.Fatalf("the probe was served and the role is still holding since %v: %v", f.Since, f.Cause)
		}
	})

	// And what a caller asks before submitting is the same door's answer.
	h, ok := e.(Held)
	if !ok {
		t.Fatalf("%T does not answer Held: a caller cannot ask whether the endpoint is failing", e)
	}
	if _, holding := h.Holding(); holding {
		t.Fatalf("Held disagrees with the door")
	}
}

// TestEveryRolesClientAnswersHeld: the readable state is reachable from what each
// constructor hands out, by the type assertion Dispatcher and BatchEmbedder are reached
// by. A caller with something better to do than wait has to be able to ask.
func TestEveryRolesClientAnswersHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryRolesClientAnswersHeld")()
	emb, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = emb.(io.Closer).Close() })
	gem, err := NewEmbedder(LLMConfig{Provider: ProviderGemini, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gem.(io.Closer).Close() })
	chat, err := NewClient(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = chat.(io.Closer).Close() })
	rank, err := NewRanker(LLMConfig{Provider: RankProviderCrossEncoder, BaseURL: "http://127.0.0.1:1/v1/rerank", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rank.(io.Closer).Close() })

	for name, v := range map[string]any{
		"openai embedder": emb,
		"gemini embedder": gem,
		"chat client":     chat,
		"ranker":          rank,
	} {
		h, ok := v.(Held)
		if !ok {
			t.Fatalf("%s (%T) does not answer Held", name, v)
		}
		f, holding := h.Holding()
		if holding {
			t.Fatalf("%s is holding on a fresh pool: since %v, %v", name, f.Since, f.Cause)
		}
		if !f.Since.IsZero() || f.Cause != nil {
			t.Fatalf("%s reports %+v while not holding; the value must be zero", name, f)
		}
	}
}
