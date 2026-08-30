package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// The bound is proved here with NO endpoint and NO model: a stand-in embedder that
// reports every entry and exit, a caller that fans out far wider than the bound, and an
// assertion on the peak. Everything the stand-in reports goes over ONE channel to the
// test's own goroutine, which is the only thing that counts — a counter incremented from
// thirty-two goroutines and read from a thirty-third measures nothing and passes.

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

// drive reads the stand-in's events on the test goroutine until `total` requests have
// left, releasing one whenever the bound is full (or when nothing more can arrive), and
// returns the peak number inside at once. It fails the moment the peak exceeds the bound
// rather than at the end, so a broken bound is reported as the crossing that broke it.
func drive(t *testing.T, rec *recordingEmbedder, total, bound int) (peak int, saw []string) {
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
				if cur == bound || entered == total {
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

// TestEmbedQueue_AtMostTheBoundIsInFlight is the peak assertion: thirty-two callers, and
// never more than DefaultEmbedInFlight inside the stand-in — and exactly that many, so the test
// cannot be satisfied by a queue that lets one through at a time.
func TestEmbedQueue_AtMostTheBoundIsInFlight(t *testing.T) {
	rec := newRecordingEmbedder()
	e := queued(rec, DefaultEmbedInFlight)
	t.Cleanup(func() { _ = e.(io.Closer).Close() })

	const fanOut = 32
	errs := make(chan error, fanOut)
	for i := 0; i < fanOut; i++ {
		go func(i int) {
			_, err := e.Embed(context.Background(), fmt.Sprintf("text-%02d", i))
			errs <- err
		}(i)
	}
	peak, _ := drive(t, rec, fanOut, DefaultEmbedInFlight)
	for i := 0; i < fanOut; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if peak != DefaultEmbedInFlight {
		t.Fatalf("peak in flight = %d, want exactly the bound %d", peak, DefaultEmbedInFlight)
	}
	t.Logf("fan-out %d, bound %d, peak observed %d", fanOut, DefaultEmbedInFlight, peak)
}

// TestEmbedQueue_ACancelledCallerNeverReachesTheEndpoint is the context case, twice over.
// A caller that gives up while QUEUED is never sent: the stand-in never sees its text, and
// the error says which interval it gave up in. A caller that gives up while IN FLIGHT frees
// its slot. After both, the bound is reached again by a fresh fan-out — the
// cancel-under-load check: a slot held for a result nobody will read only ever shows up as
// the bound never being reached again.
func TestEmbedQueue_ACancelledCallerNeverReachesTheEndpoint(t *testing.T) {
	rec := newRecordingEmbedder()
	e := queued(rec, DefaultEmbedInFlight)
	t.Cleanup(func() { _ = e.(io.Closer).Close() })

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
	next := func() embedEvent {
		select {
		case ev := <-rec.events:
			return ev
		case <-time.After(10 * time.Second):
			t.Fatalf("no event for 10s")
			return embedEvent{}
		}
	}

	// Fill the bound: A and B are inside and held.
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()
	call(ctxA, "A")
	call(context.Background(), "B")
	for i := 0; i < DefaultEmbedInFlight; i++ {
		if ev := next(); !ev.enter {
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
	if ev := next(); ev.enter || ev.text != "A" {
		t.Fatalf("expected A's exit, got %+v", ev)
	}
	a := <-results
	if a.text != "A" || !errors.Is(a.err, context.Canceled) {
		t.Fatalf("A: want context.Canceled, got %+v", a)
	}

	// Release B.
	rec.release <- struct{}{}
	if ev := next(); ev.enter || ev.text != "B" {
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
	peak, saw := drive(t, rec, again, DefaultEmbedInFlight)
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
}

// TestEmbedQueue_AQueuedWaitIsBoundedByTheCallerAlone: the caller's own deadline ending
// while its request is queued resolves it, names the interval, and the request is never
// sent — the request ceiling does not cover this interval, and the error says so.
func TestEmbedQueue_AQueuedWaitIsBoundedByTheCallerAlone(t *testing.T) {
	rec := newRecordingEmbedder()
	e := queued(rec, DefaultEmbedInFlight)
	t.Cleanup(func() { _ = e.(io.Closer).Close() })

	for i := 0; i < DefaultEmbedInFlight; i++ {
		go func() { _, _ = e.Embed(context.Background(), "held") }()
		if ev := <-rec.events; !ev.enter {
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
		if ev := <-rec.events; ev.enter || ev.text != "held" {
			t.Fatalf("expected a held exit, got %+v", ev)
		}
	}
}

// TestEmbedQueue_CloseFailsWhatIsQueuedAndSendsNothingMore is the shutdown definition:
// requests still queued resolve to errEmbedderClosed, requests in flight run to their own
// end and their callers get the answer, a submission after Close resolves to the error,
// and Close twice is harmless.
func TestEmbedQueue_CloseFailsWhatIsQueuedAndSendsNothingMore(t *testing.T) {
	rec := newRecordingEmbedder()
	e := queued(rec, DefaultEmbedInFlight)
	closer := e.(io.Closer)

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
		if ev := <-rec.events; !ev.enter {
			t.Fatalf("expected an entry")
		}
	}
	call("queued-1")
	call("queued-2")

	if err := closer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := closer.Close(); err != nil {
		t.Fatalf("second Close: %v", err)
	}

	// The two queued ones resolve now, to the closed error, while the in-flight two are
	// still held inside the stand-in.
	for i := 0; i < 2; i++ {
		select {
		case d := <-results:
			if !strings.HasPrefix(d.text, "queued-") || !errors.Is(d.err, errEmbedderClosed) {
				t.Fatalf("want a queued request resolved to errEmbedderClosed, got %+v", d)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("queued requests did not resolve on Close")
		}
	}
	// A submission after Close resolves to the same error and never reaches the stand-in.
	if _, err := e.Embed(context.Background(), "after"); !errors.Is(err, errEmbedderClosed) {
		t.Fatalf("after Close: want errEmbedderClosed, got %v", err)
	}
	// The in-flight ones run to their end and answer.
	for i := 0; i < DefaultEmbedInFlight; i++ {
		rec.release <- struct{}{}
		if ev := <-rec.events; ev.enter {
			t.Fatalf("expected an exit")
		}
		d := <-results
		if !strings.HasPrefix(d.text, "inflight-") || d.err != nil {
			t.Fatalf("an in-flight request should complete after Close, got %+v", d)
		}
	}
	select {
	case ev := <-rec.events:
		t.Fatalf("the stand-in saw %+v after Close", ev)
	default:
	}
}

// TestNewEmbedderIsQueued is the WIRING pin: what NewEmbedder returns is the queue, for
// every provider that embeds, and the batch capability of the provider behind it is
// neither lost nor invented.
func TestNewEmbedderIsQueued(t *testing.T) {
	oa, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = oa.(io.Closer).Close() })
	if _, ok := oa.(*queuedBatchEmbedder); !ok {
		t.Fatalf("openai: NewEmbedder returned %T, want *queuedBatchEmbedder (the provider offers the array input)", oa)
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

// TestEmbedRequestTimeoutIsTheCeilingAndNamesItself: the embedding client gets the same
// per-request bound the chat client has, from the same field, and when it is the ceiling
// that fires the error says so and says how long it was. When the CALLER's own deadline is
// the one that fires, the error is the caller's own and names no ceiling.
func TestEmbedRequestTimeoutIsTheCeilingAndNamesItself(t *testing.T) {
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

// --- 2026-08-30, "dispatch the work": Submit, the door, and the count as a setting. ---

// TestEmbedQueue_HeldHandlesFillTheBound is the directive's property at the queue: ONE
// caller, submitting one request after another and holding the handles, has the bound's
// worth of requests inside the stand-in at once — the shape the index build now has. It
// cannot be satisfied by a queue that admits one request and waits for its answer before
// the next, which is what Embed-then-next was.
func TestEmbedQueue_HeldHandlesFillTheBound(t *testing.T) {
	rec := newRecordingEmbedder()
	e := queued(rec, DefaultEmbedInFlight).(Dispatcher)
	t.Cleanup(func() { _ = e.(io.Closer).Close() })

	const total = 12
	handles := make(chan Pending, total)
	go func() {
		for i := 0; i < total; i++ {
			handles <- e.Submit(context.Background(), []string{fmt.Sprintf("held-%02d", i)})
		}
	}()
	peak, _ := drive(t, rec, total, DefaultEmbedInFlight)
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
}

// TestEmbedQueue_SubmitWaitsAtTheDoorWhenEveryConsumerIsBusy is the back-pressure: with
// the bound's worth inside and ONE waiting with the owner, the next Submit does not
// return until a consumer frees — and the moment one does, it returns. A queue that took
// every submission into a list would return at once, and a caller could hand it a
// corpus.
func TestEmbedQueue_SubmitWaitsAtTheDoorWhenEveryConsumerIsBusy(t *testing.T) {
	rec := newRecordingEmbedder()
	e := queued(rec, DefaultEmbedInFlight).(Dispatcher)
	t.Cleanup(func() { _ = e.(io.Closer).Close() })

	next := func() embedEvent {
		select {
		case ev := <-rec.events:
			return ev
		case <-time.After(10 * time.Second):
			t.Fatalf("no event for 10s")
			return embedEvent{}
		}
	}
	// Fill the consumers.
	var inside []Pending
	for i := 0; i < DefaultEmbedInFlight; i++ {
		inside = append(inside, e.Submit(context.Background(), []string{fmt.Sprintf("in-%d", i)}))
		if ev := next(); !ev.enter {
			t.Fatalf("expected an entry, got %+v", ev)
		}
	}
	// One more is taken by the owner and waits with it: Submit returns.
	waiting := e.Submit(context.Background(), []string{"waiting"})
	select {
	case <-waiting.Started():
		t.Fatalf("the waiting request was sent while every consumer was busy")
	default:
	}
	// The next one is at the door: Submit does not return.
	returned := make(chan Pending, 1)
	go func() { returned <- e.Submit(context.Background(), []string{"door"}) }()
	select {
	case <-returned:
		t.Fatalf("Submit returned with every consumer busy and one already waiting: the queue is taking a backlog")
	case <-time.After(200 * time.Millisecond):
	}
	// A consumer frees: the waiting request goes in, and the one at the door is taken.
	rec.release <- struct{}{}
	if ev := next(); ev.enter || !strings.HasPrefix(ev.text, "in-") {
		t.Fatalf("expected an exit of a held request, got %+v", ev)
	}
	if ev := next(); !ev.enter || ev.text != "waiting" {
		t.Fatalf("expected the waiting request to enter, got %+v", ev)
	}
	var door Pending
	select {
	case door = <-returned:
	case <-time.After(10 * time.Second):
		t.Fatalf("Submit at the door did not return after a consumer freed")
	}
	// Drain. Two are still inside (the other held one and the waiting one) and the door's
	// is with the owner. Each release lets exactly one out; the first exit frees a consumer,
	// which takes the door's request — so its entry follows that exit and nothing else
	// does. Every event is read, so no stand-in goroutine is left blocked on its report.
	rec.release <- struct{}{}
	if ev := next(); ev.enter {
		t.Fatalf("expected an exit, got %+v", ev)
	}
	if ev := next(); !ev.enter || ev.text != "door" {
		t.Fatalf("expected the door's request to enter after the first exit, got %+v", ev)
	}
	for i := 0; i < 2; i++ {
		rec.release <- struct{}{}
		if ev := next(); ev.enter {
			t.Fatalf("expected an exit, got %+v", ev)
		}
	}
	for _, h := range append(inside, waiting, door) {
		if _, err := h.Resolve(context.Background()); err != nil {
			t.Fatalf("resolve: %v", err)
		}
	}
	t.Logf("with %d inside and one waiting, Submit blocked at the door and returned on the first release", DefaultEmbedInFlight)
}

// TestTheConsumerCountIsTheSetting is the wiring of the setting: NewEmbedder starts as
// many consumers as LLMConfig.EmbedInFlight says, and the default when it says nothing
// is DefaultEmbedInFlight. Measured at the stand-in, not read off a field, for the
// number that matters; the field is read for the wiring through NewEmbedder, which has
// no stand-in to measure against.
func TestTheConsumerCountIsTheSetting(t *testing.T) {
	const set = 3
	rec := newRecordingEmbedder()
	e := queued(rec, set)
	t.Cleanup(func() { _ = e.(io.Closer).Close() })
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func(i int) {
			_, err := e.Embed(context.Background(), fmt.Sprintf("t-%d", i))
			errs <- err
		}(i)
	}
	peak, _ := drive(t, rec, 8, set)
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if peak != set {
		t.Fatalf("queued with %d consumers: peak %d", set, peak)
	}

	built, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m", EmbedInFlight: set})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = built.(io.Closer).Close() })
	if got := built.(*queuedBatchEmbedder).q.consumers; got != set {
		t.Fatalf("NewEmbedder with EmbedInFlight %d started %d consumers", set, got)
	}
	unset, err := NewEmbedder(LLMConfig{Provider: ProviderOpenAI, BaseURL: "http://127.0.0.1:1", Model: "m"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unset.(io.Closer).Close() })
	if got := unset.(*queuedBatchEmbedder).q.consumers; got != DefaultEmbedInFlight {
		t.Fatalf("NewEmbedder with EmbedInFlight unset started %d consumers, want DefaultEmbedInFlight %d", got, DefaultEmbedInFlight)
	}
	if _, ok := built.(Dispatcher); !ok {
		t.Fatalf("NewEmbedder's embedder is not a Dispatcher")
	}
	t.Logf("queued(…, %d): peak %d; NewEmbedder honours EmbedInFlight=%d and defaults to %d", set, peak, set, DefaultEmbedInFlight)
}
