package llm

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
	"github.com/sopranoworks/shoka/pkg/vector"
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

// neverElapses is a probe cadence no test waits out, so "not dispatched" is a state the
// test can observe rather than a race it has to win.
const neverElapses = time.Hour

// holdingPool is a pool of the test's own with the SHIPPED reading on its door.
func holdingPool(t *testing.T, consumers int, cadence time.Duration) (*pool, *door) {
	t.Helper()
	p := newPool("embedding request", consumers)
	t.Cleanup(p.close)
	p.clientBuilt(cadence)
	return p, p.door(serviceOf)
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
	g := newGate()
	_, d := holdingPool(t, 1, neverElapses)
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

	// "and a third submission is not sent" — the directive's words. The next request is
	// held: its own context is what ends its wait, and it never reaches the endpoint.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err := e.Embed(ctx, "B")
	var hb *held
	if !errors.As(err, &hb) {
		t.Fatalf("a request submitted while holding got %T: %v", err, err)
	}
	if n := len(g.arrived); n != 0 {
		t.Fatalf("%d requests reached the endpoint while the pool was holding", n)
	}
	t.Logf("unserved twice on one request; holding since %s, cause %v; the next request was %v",
		f.Since.Format(time.RFC3339Nano), f.Cause, err)
}

// TestTheEndpointUnservedOnceThenServingDoesNotHold is the complement, and it is why the
// condition is two observations of one request rather than one: an endpoint that dropped
// one request and answered its retry is working, and a pool that held on the first
// failure would stop feeding an endpoint that is serving.
func TestTheEndpointUnservedOnceThenServingDoesNotHold(t *testing.T) {
	g := newGate()
	_, d := holdingPool(t, 1, neverElapses)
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
	g := newGate()
	// Cadence zero: no interval between probes, so the probe is dispatched as soon as
	// nothing else is in flight. What is being pinned here is WHICH request is sent and
	// to whom its answer goes, not the interval.
	_, d := holdingPool(t, 1, 0)
	e := queued(g, d)

	failing := call(e, "A")
	if got := g.took(t); got != "A" {
		t.Fatalf("A: %q", got)
	}
	// B, C and D queue behind A while it is still in flight, in an order the test
	// establishes the way TestPool_ArrivalOrderHolds establishes it.
	outB := call(e, "B")
	time.Sleep(20 * time.Millisecond)
	outC := call(e, "C")
	time.Sleep(20 * time.Millisecond)
	outD := call(e, "D")
	time.Sleep(20 * time.Millisecond)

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
	g := newGate()
	_, d := holdingPool(t, 1, neverElapses)
	e := queued(g, d)

	out := call(e, "A")
	g.took(t)
	g.refuse(t)
	g.took(t)
	g.refuse(t)
	waitErr(t, out)
	if _, holding := d.holding(); !holding {
		t.Fatalf("setup: the pool is not holding")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := e.Embed(ctx, "B")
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
	t.Logf("held error: %v", err)
}

// TestNothingIsDispatchedWhileHolding counts what reaches the stand-in, which is the only
// way to assert it: reading the pool's own state back would ask the mechanism whether it
// did what it says it does.
//
// The bound is two, so a pool that had merely serialised its work — rather than stopped —
// would send two of the four at once and be caught.
func TestNothingIsDispatchedWhileHolding(t *testing.T) {
	g := newGate()
	_, d := holdingPool(t, 2, neverElapses)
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
	if _, holding := d.holding(); !holding {
		t.Fatalf("setup: the pool is not holding")
	}

	for i := 0; i < 4; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		_, err := e.Embed(ctx, fmt.Sprintf("held-%d", i))
		cancel()
		var hb *held
		if !errors.As(err, &hb) {
			t.Fatalf("request %d while holding got %T: %v", i, err, err)
		}
	}
	if n := len(g.arrived); n != 0 {
		var saw []string
		for len(g.arrived) > 0 {
			saw = append(saw, <-g.arrived)
		}
		t.Fatalf("%d requests reached the endpoint while holding: %v", n, saw)
	}
	t.Logf("four requests submitted while holding, none dispatched, each told it was held")
}

// TestTheThreeRolesHoldIndependently: the state is a pool's, and there are three pools.
// A chat endpoint that has stopped serving must not stop a project being indexed.
func TestTheThreeRolesHoldIndependently(t *testing.T) {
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
		p.clientBuilt(neverElapses)
		d := p.door(serviceOf)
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
}

// TestTheDispatchersReadingIsNotTheStatusCards pins the two rows where the two readings
// of one error differ, which is the whole reason serviceOf exists beside classifyError.
// A single function with a flag would let these two drift into one.
func TestTheDispatchersReadingIsNotTheStatusCards(t *testing.T) {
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
		refuseFirst.Store(2)
		if _, err := e.Embed(context.Background(), "two"); err == nil {
			t.Fatalf("both attempts were refused; the caller must get the endpoint's error")
		}
		if got := seen.Load(); got != 2 {
			t.Fatalf("the endpoint saw %d requests for one Embed: with the SDK's own two retries on it is six, "+
				"with nothing retrying it is one, and with the dispatcher's one it is two", got)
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
