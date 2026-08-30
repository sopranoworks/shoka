package llm

import (
	"context"
	"errors"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// embedInFlight is how many embedding requests ONE embedder has at its endpoint at once.
//
// # Why there is a bound at all
//
// Every embedding request Shoka issues goes to one endpoint, and in this environment that
// endpoint is one model on one GPU. Nothing upstream of the client agrees on how many
// requests to have outstanding: the vector worker embeds a file's chunks, a search embeds
// its query, a bench indexes a whole corpus, and each of them is correct on its own. Their
// sum is not. On 2026-08-29 the sum wedged the operator's embedding runner, and every row
// of the ladder then waited its whole budget for a one-word embedding that never came.
//
// # Why it is here and not in a caller
//
// A caller that limits itself limits itself. Two callers each holding to a limit still
// send the sum, and a third that was written later sends more. The only place every
// request passes through is the client that issues it, so that is where the bound is, and
// it is the ONLY place: NewEmbedder returns nothing but a queued embedder, and the
// provider embedders are unexported, so no path outside this package reaches the endpoint
// around the queue.
//
// # Why two, and why it is not a measurement
//
// The value is the smallest one under which two independent callers can both be in
// flight — an index build and a question — so that a query is not serialised behind every
// chunk of every file being indexed. One would serialise them; anything above two is a
// claim about the endpoint's capacity that nobody has measured and that
// `manifest/never.md` forbids writing into code from a measurement if somebody did. Too
// small costs wall-clock, which is recoverable; too large costs the operator's machine,
// which was not. So it starts at the conservative end and is a named constant, not a
// configuration key: a key is an invitation to raise it to make something faster, which
// is how the unbounded fan-out came to exist.
const embedInFlight = 2

// errEmbedderClosed resolves every request that was still queued when its embedder was
// closed. A request that had already reached a worker is not affected: it runs to its own
// end and its caller receives what it produced.
var errEmbedderClosed = errors.New("embedder closed: the request was queued and will not be sent")

// embedJob is what a submitter hands the owner goroutine: the caller's context, so the
// owner can drop the job when the caller has gone; exec, which a worker runs to issue the
// request and deliver the outcome; and fail, which delivers an error without running.
//
// Exactly one of exec and fail is ever called for a job, by exactly one goroutine: the
// submitter when the job could not be handed to the owner, the owner when the job is
// dropped or the queue closes, or the worker that received it. The result channel behind
// both is buffered for one value, so neither ever blocks and the outcome is delivered
// whether or not anyone is waiting for it yet.
type embedJob struct {
	ctx  context.Context
	exec func()
	fail func(error)
}

// embedQueue is the bound. ONE goroutine (own) holds the pending list and is the only
// thing that reads or writes it; a fixed number of workers (work) receive jobs from it one
// at a time over an unbuffered channel. The number of workers IS the in-flight limit: a
// worker holds one request from dispatch to outcome, and there is no counter anywhere
// that two goroutines could disagree about.
//
// # What owns each piece of state
//
//   - submit:   a channel, created once, never reassigned. Submitters send, the owner
//     receives. Unbuffered, so a job is either in the owner's hands or still the
//     submitter's — never in between, which is what makes close lossless.
//   - ready:    a channel, created once. The owner sends, workers receive, the owner
//     closes it at shutdown. Unbuffered, so a send completes only when a worker
//     is free: that is the whole of the admission control.
//   - closeReq: a channel; close() sends on it, the owner receives. A message, not a
//     flag, so closing twice or concurrently needs no guard.
//   - done:     closed by the owner alone when it returns. Everyone else only reads it.
//   - pending:  a local variable of own(). Nothing else has a reference to it.
//
// There is no mutex, no atomic and no semaphore in this file.
type embedQueue struct {
	submit   chan *embedJob
	ready    chan *embedJob
	closeReq chan struct{}
	done     chan struct{}
}

func newEmbedQueue(workers int) *embedQueue {
	q := &embedQueue{
		submit:   make(chan *embedJob),
		ready:    make(chan *embedJob),
		closeReq: make(chan struct{}),
		done:     make(chan struct{}),
	}
	go q.own()
	for i := 0; i < workers; i++ {
		go q.work()
	}
	return q
}

// own is the queue's single owner. It accepts submissions, hands the head of the queue
// to whichever worker is free, drops the head when its caller has gone, and on close
// fails everything still pending and releases the workers.
//
// Only the HEAD's context is watched. A job further back whose caller has gone is dropped
// when it becomes the head, which is before it could have been sent; watching every
// pending context would be a select over an unbounded set for no earlier effect.
func (q *embedQueue) own() {
	defer close(q.done)
	var pending []*embedJob
	for {
		// A nil channel is never ready in a select, so with nothing pending the
		// dispatch and drop cases simply do not exist this round.
		var ready chan<- *embedJob
		var headGone <-chan struct{}
		var head *embedJob
		if len(pending) > 0 {
			head = pending[0]
			ready = q.ready
			headGone = head.ctx.Done()
		}
		select {
		case job := <-q.submit:
			pending = append(pending, job)
		case ready <- head:
			pending[0] = nil
			pending = pending[1:]
		case <-headGone:
			pending[0] = nil
			pending = pending[1:]
			head.fail(abandonedQueued(head.ctx.Err()))
		case <-q.closeReq:
			for i, j := range pending {
				j.fail(errEmbedderClosed)
				pending[i] = nil
			}
			close(q.ready)
			return
		}
	}
}

// work is one in-flight slot. It runs one job at a time, from receipt to outcome, and
// exits when the owner closes ready. A job in progress when that happens runs to its
// own end.
func (q *embedQueue) work() {
	for job := range q.ready {
		job.exec()
	}
}

// close shuts the queue down: every request still pending resolves to errEmbedderClosed,
// no further submission is accepted, and the workers exit after the request each is
// holding, if any. It returns once the owner has done that. It does NOT wait for
// in-flight requests: each is bounded by its own caller's context and the provider's
// request ceiling, and a reload that waited on a hanging backend would be a reload that
// hangs. Calling it twice, or from two goroutines, is harmless.
func (q *embedQueue) close() {
	select {
	case q.closeReq <- struct{}{}:
	case <-q.done:
	}
	<-q.done
}

// outcome is what a handle carries: the value or the error, once.
type outcome[T any] struct {
	v   T
	err error
}

// handle is the future a submission returns. result is buffered for one value and written
// exactly once (see embedJob); started is closed by the worker that begins the request,
// so a caller that gives up can say whether its request had been sent.
type handle[T any] struct {
	result  chan outcome[T]
	started chan struct{}
}

// submit hands fn to the queue on behalf of ctx and returns the handle its outcome will
// arrive on. It does not wait for a slot; the only thing it waits for is the owner
// goroutine taking the message, which the owner is always ready to do unless it has
// closed. A caller whose context is already done, or whose embedder is closed, gets a
// handle that is already resolved to that error and nothing reaches the endpoint.
func submit[T any](q *embedQueue, ctx context.Context, fn func(context.Context) (T, error)) *handle[T] {
	h := &handle[T]{result: make(chan outcome[T], 1), started: make(chan struct{})}
	job := &embedJob{ctx: ctx}
	job.exec = func() {
		// Dispatched, but the caller has gone: the request is not sent. This is the
		// same drop the owner makes at the head, kept here because dispatch and
		// cancellation can be ready in the same instant and the owner chooses one.
		if err := ctx.Err(); err != nil {
			h.result <- outcome[T]{err: abandonedQueued(err)}
			return
		}
		close(h.started)
		v, err := fn(ctx)
		h.result <- outcome[T]{v: v, err: err}
	}
	job.fail = func(err error) { h.result <- outcome[T]{err: err} }
	select {
	case q.submit <- job:
	case <-q.done:
		job.fail(errEmbedderClosed)
	case <-ctx.Done():
		job.fail(abandonedQueued(ctx.Err()))
	}
	return h
}

// resolve waits for the outcome, or for the caller's own context, whichever is first.
// When the caller gives up, the error says whether the request was still queued or had
// been sent: the two are different intervals under different bounds (see
// LLMConfig.RequestTimeout and abandonedQueued), and a message that does not say which
// cannot be read.
//
// A request that had been sent is running on the same ctx, so the provider aborts it and
// the worker's slot frees itself; nothing here has to reclaim it.
func (h *handle[T]) resolve(ctx context.Context) (T, error) {
	select {
	case r := <-h.result:
		return r.v, r.err
	case <-ctx.Done():
	}
	// The context ended. An outcome may have landed in the same instant; it is the
	// better answer, so it is preferred over composing one.
	select {
	case r := <-h.result:
		return r.v, r.err
	default:
	}
	var zero T
	select {
	case <-h.started:
		return zero, fmt.Errorf("embedding request abandoned by its caller while in flight: %w", ctx.Err())
	default:
		return zero, abandonedQueued(ctx.Err())
	}
}

// abandonedQueued names the interval the caller's context ended in: the wait for a slot,
// before anything was sent. The request ceiling (LLMConfig.RequestTimeout) does not cover
// this interval — it starts when a worker begins the request — so the only bound on a
// queued wait is the caller's own context, and this says so.
func abandonedQueued(err error) error {
	return fmt.Errorf("embedding request abandoned by its caller while queued, before it was sent (%d in flight is the bound): %w", embedInFlight, err)
}

// queuedEmbedder is what NewEmbedder returns: the provider's embedder behind the queue.
// Embed and EmbedBatch are submit-then-resolve; nothing else is exported, and the inner
// embedder is reached by the workers alone.
type queuedEmbedder struct {
	inner Embedder
	q     *embedQueue
}

// queuedBatchEmbedder is the same over a provider that offers the array input. It is a
// separate type so that a provider WITHOUT batch support is not made to look as if it
// had it: callers type-assert for BatchEmbedder and fall back to Embed, and that choice
// stays theirs. One batch is one request and holds one slot.
type queuedBatchEmbedder struct {
	queuedEmbedder
	batch BatchEmbedder
}

// queued wraps a provider embedder in a queue of its own. Each embedder is one endpoint
// and one model, so the bound is per embedder: two embedders against two endpoints are
// two capacities, and a process-wide queue would bound the wrong thing.
func queued(inner Embedder) Embedder {
	base := queuedEmbedder{inner: inner, q: newEmbedQueue(embedInFlight)}
	if b, ok := inner.(BatchEmbedder); ok {
		return &queuedBatchEmbedder{queuedEmbedder: base, batch: b}
	}
	return &base
}

func (e *queuedEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	h := submit(e.q, ctx, func(ctx context.Context) (*vector.EvaluationVector, error) {
		return e.inner.Embed(ctx, text)
	})
	return h.resolve(ctx)
}

func (e *queuedBatchEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	h := submit(e.q, ctx, func(ctx context.Context) ([]*vector.EvaluationVector, error) {
		return e.batch.EmbedBatch(ctx, texts)
	})
	return h.resolve(ctx)
}

// Close shuts the queue down; see embedQueue.close. It is the io.Closer an owner of the
// embedder calls when replacing or discarding it. An embedder that is never closed keeps
// its owner and workers parked for the life of the process, which is a leak of three
// goroutines and nothing else — no request, no connection, no slot.
func (e *queuedEmbedder) Close() error {
	e.q.close()
	return nil
}
