package llm

import (
	"context"
	"errors"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// DefaultEmbedInFlight is how many embedding requests ONE embedder has at its endpoint at
// once when the configuration does not say. The setting is
// `librarian.classifier.in_flight` (internal/config), resolved by the librarian's
// configuration owner (internal/libconfig) into LLMConfig.EmbedInFlight, which NewEmbedder
// reads; an absent, zero or negative value resolves to this.
//
// # Why there is a bound at all
//
// Every embedding request Shoka issues goes to one endpoint, and in this environment that
// endpoint is one model on one machine. Nothing upstream of the client agrees on how many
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
// # Why the number is a setting, and what the default is argued from
//
// Until 2026-08-30 this was `embedInFlight = 2`, a constant, on the argument that a
// configuration key is an invitation to raise it. That argument assumed the bound was
// doing something. It was not: the one caller with more than one request to make — the
// index build — waited for each answer before asking for the next, so the endpoint saw
// one request at a time and the constant bounded nothing (measured at da8a46db: the
// in-flight count was one for the whole of a 242-second build). Now that a caller can hold
// several handles (Dispatcher), how many requests are at the endpoint at once is decided
// here — and how many an endpoint can take is a property of THAT endpoint, which the
// operator knows and this package cannot: one runner with one parallel slot answers two
// requests no faster than one, a served model behind a balancer answers eight. So it is a
// setting beside the endpoint's address and model, and this is what applies when it is
// not set.
//
// Two is argued, not measured. It is the smallest number at which the endpoint is never
// left idle between two of our requests — while one is being answered the next is already
// there, so the endpoint's own throughput is the only limit — and the smallest at which a
// second caller's one request (a question) can be at the endpoint beside a build's. One
// would serialise everything behind whatever is in flight; anything above two is a claim
// about the endpoint's capacity that this package has no basis for, and that
// `manifest/never.md` forbids writing from a measurement. The operator has the basis,
// and the key.
const DefaultEmbedInFlight = 2

// errEmbedderClosed resolves every request that was still queued when its embedder was
// closed. A request that had already reached a worker is not affected: it runs to its own
// end and its caller receives what it produced.
var errEmbedderClosed = errors.New("embedder closed: the request was queued and will not be sent")

// Pending is the handle Dispatcher.Submit returns: a request the queue has taken and the
// caller has not yet asked the answer of. A caller holds one per request it handed in and
// resolves each where it needs the vectors — the index build, at the write of that file.
type Pending interface {
	// Resolve returns the vectors, one per text in the order the texts were given, or
	// the error. It waits for the outcome or for ctx, whichever is first; once the
	// outcome is in it returns at once, as often as it is asked.
	Resolve(ctx context.Context) ([]*vector.EvaluationVector, error)
	// Done is closed once the outcome is in. A caller holding several handles reads it
	// to ask which of them are complete without waiting on any.
	Done() <-chan struct{}
	// Started is closed when a consumer has begun the request — the moment it left for
	// the endpoint, and the moment the request ceiling started. A handle that resolves
	// with Started still open was never sent: dropped while queued, or answered without
	// the endpoint (see Resolved).
	Started() <-chan struct{}
}

// Dispatcher is the half of an embedder that lets a caller hand work in without waiting
// for the answer. Embed and EmbedBatch are Submit followed by Resolve; a caller with more
// than one request to make calls Submit for each, keeps the handles, and resolves them
// where it needs each answer, so that its second request is at the endpoint while its
// first is being answered. NewEmbedder's embedders are Dispatchers; a wrapper that is
// placed between one and its caller forwards Submit the way it forwards EmbedBatch, or
// the caller behind it is back to one request at a time.
//
// # What Submit waits for, and what it does not
//
// Submit returns once the queue has TAKEN the request; it does not wait for a consumer to
// answer it. But it does not return before the queue has room, either. The queue holds
// one request per consumer in flight and ONE waiting — the one the owner is offering to
// the next consumer to free — and a Submit that arrives when every consumer is busy and
// that place is taken BLOCKS at the door until a consumer frees. That is the whole of the
// back-pressure, and it is the queue's rather than the caller's because what a caller
// would do with a refusal is wait: the index build's only other work is to chunk the next
// file, microseconds against a request of seconds, and a question has nothing else to do
// at all. A caller at the door holds its own request, so the queue's memory is one request
// per consumer plus one whatever a caller's backlog, callers are admitted in the order
// they arrived, and a caller that gives up at the door is dropped by its own context
// before anything was sent.
//
// A caller never learns how many consumers there are. It submits as fast as the door
// admits and resolves in whatever order suits its write; how many requests are at the
// endpoint at once is the queue's alone.
type Dispatcher interface {
	Submit(ctx context.Context, texts []string) Pending
}

// Resolved is a handle whose outcome is already in — what a wrapper returns for a request
// it could answer without the endpoint, a cache hit for instance. Its Done is closed from
// the start; its Started never closes, because nothing was sent.
func Resolved(vecs []*vector.EvaluationVector, err error) Pending {
	h := &handle[[]*vector.EvaluationVector]{done: make(chan struct{}), started: make(chan struct{})}
	h.deliver(outcome[[]*vector.EvaluationVector]{v: vecs, err: err})
	return h
}

// embedJob is what a submitter hands the owner goroutine: the caller's context, so the
// owner can drop the job when the caller has gone; exec, which a worker runs to issue the
// request and deliver the outcome; and fail, which delivers an error without running.
//
// Exactly one of exec and fail is ever called for a job, by exactly one goroutine: the
// submitter when the job could not be handed to the owner, the owner when the job is
// dropped or the queue closes, or the worker that received it. Each delivers the outcome
// once, and the handle's done channel is closed by that delivery and nothing else.
type embedJob struct {
	ctx  context.Context
	exec func()
	fail func(error)
}

// embedQueue is the bound. ONE goroutine (own) holds the one request waiting and is the
// only thing that reads or writes it; a fixed number of workers (work) receive jobs from
// it one at a time over an unbuffered channel. The number of workers IS the in-flight
// limit: a worker holds one request from dispatch to outcome, and there is no counter
// anywhere that two goroutines could disagree about.
//
// # What owns each piece of state
//
//   - submit:   a channel, created once, never reassigned. Submitters send, the owner
//     receives — and receives ONLY while it holds nothing, so a submitter whose
//     request the owner cannot yet take waits on the send. Unbuffered, so a job
//     is either in the owner's hands or still the submitter's, never in between,
//     which is what makes close lossless and the wait at the door a wait the
//     submitter's own context can end.
//   - ready:    a channel, created once. The owner sends, workers receive, the owner
//     closes it at shutdown. Unbuffered, so a send completes only when a worker
//     is free: that is the whole of the admission control.
//   - closeReq: a channel; close() sends on it, the owner receives. A message, not a
//     flag, so closing twice or concurrently needs no guard.
//   - done:     closed by the owner alone when it returns. Everyone else only reads it.
//   - head:     a local variable of own(), the one request waiting. Nothing else has a
//     reference to it.
//
// There is no mutex, no atomic and no semaphore in this file.
type embedQueue struct {
	consumers int
	submit    chan *embedJob
	ready     chan *embedJob
	closeReq  chan struct{}
	done      chan struct{}
}

func newEmbedQueue(consumers int) *embedQueue {
	if consumers < 1 {
		consumers = DefaultEmbedInFlight
	}
	q := &embedQueue{
		consumers: consumers,
		submit:    make(chan *embedJob),
		ready:     make(chan *embedJob),
		closeReq:  make(chan struct{}),
		done:      make(chan struct{}),
	}
	go q.own()
	for i := 0; i < consumers; i++ {
		go q.work()
	}
	return q
}

// own is the queue's single owner. It takes one submission at a time and offers it to
// whichever worker is free; while it holds one it takes no other, so every further
// submitter waits at the door. It drops the request it holds when its caller has gone,
// and on close fails it and releases the workers.
//
// Until 2026-08-30 the owner accepted every submission into a list and watched only the
// head's context. That list was the bound's whole slack: a caller could hand in its
// entire backlog and a request from anyone else then waited behind all of it. Holding
// ONE is what makes the wait at the door the back-pressure — see Dispatcher — and it
// costs the consumers nothing: when a worker frees, the request it takes is the one the
// owner was already holding, and the owner's next receive is from a submitter already
// blocked on the send.
func (q *embedQueue) own() {
	defer close(q.done)
	var head *embedJob
	for {
		// A nil channel is never ready in a select. With a request in hand the owner
		// does not receive; with none it has nothing to offer or to drop. Whichever
		// half it is not doing this round simply does not exist.
		var submit <-chan *embedJob
		var ready chan<- *embedJob
		var headGone <-chan struct{}
		if head == nil {
			submit = q.submit
		} else {
			ready = q.ready
			headGone = head.ctx.Done()
		}
		select {
		case job := <-submit:
			head = job
		case ready <- head:
			head = nil
		case <-headGone:
			head.fail(abandonedQueued(q.consumers, head.ctx.Err()))
			head = nil
		case <-q.closeReq:
			if head != nil {
				head.fail(errEmbedderClosed)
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

// close shuts the queue down: the request still waiting resolves to errEmbedderClosed
// and so does every submitter at the door, no further submission is accepted, and the
// workers exit after the request each is holding, if any. It returns once the owner has
// done that. It does NOT wait for in-flight requests: each is bounded by its own caller's
// context and the provider's request ceiling, and a reload that waited on a hanging
// backend would be a reload that hangs. Calling it twice, or from two goroutines, is
// harmless.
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

// handle is the future a submission returns. out is written exactly once (see embedJob)
// and done is closed by that same write, so a reader that has seen done closed sees out;
// started is closed by the worker that begins the request, so a caller that gives up can
// say whether its request had been sent.
type handle[T any] struct {
	bound   int // the queue's consumer count, for the message a caller reads when it gave up at the door
	out     outcome[T]
	done    chan struct{}
	started chan struct{}
}

func (h *handle[T]) deliver(o outcome[T]) {
	h.out = o
	close(h.done)
}

func (h *handle[T]) Done() <-chan struct{}    { return h.done }
func (h *handle[T]) Started() <-chan struct{} { return h.started }

// submit hands fn to the queue on behalf of ctx and returns the handle its outcome will
// arrive on. It returns once the owner has taken the job, which the owner does the moment
// it holds no other; while it does, this waits at the door with every other submitter, in
// arrival order. A caller whose context ends at the door, or whose embedder is closed,
// gets a handle already resolved to that error and nothing reaches the endpoint.
func submit[T any](q *embedQueue, ctx context.Context, fn func(context.Context) (T, error)) *handle[T] {
	h := &handle[T]{bound: q.consumers, done: make(chan struct{}), started: make(chan struct{})}
	job := &embedJob{ctx: ctx}
	job.exec = func() {
		// Dispatched, but the caller has gone: the request is not sent. This is the
		// same drop the owner makes on the request it holds, kept here because
		// dispatch and cancellation can be ready in the same instant and the owner
		// chooses one.
		if err := ctx.Err(); err != nil {
			h.deliver(outcome[T]{err: abandonedQueued(q.consumers, err)})
			return
		}
		close(h.started)
		v, err := fn(ctx)
		h.deliver(outcome[T]{v: v, err: err})
	}
	job.fail = func(err error) { h.deliver(outcome[T]{err: err}) }
	select {
	case q.submit <- job:
	case <-q.done:
		job.fail(errEmbedderClosed)
	case <-ctx.Done():
		job.fail(abandonedQueued(q.consumers, ctx.Err()))
	}
	return h
}

// Resolve waits for the outcome, or for the caller's own context, whichever is first.
// When the caller gives up, the error says whether the request was still queued or had
// been sent: the two are different intervals under different bounds (see
// LLMConfig.RequestTimeout and abandonedQueued), and a message that does not say which
// cannot be read.
//
// A request that had been sent is running on the same ctx, so the provider aborts it and
// the worker's slot frees itself; nothing here has to reclaim it.
func (h *handle[T]) Resolve(ctx context.Context) (T, error) {
	select {
	case <-h.done:
		return h.out.v, h.out.err
	case <-ctx.Done():
	}
	// The context ended. An outcome may have landed in the same instant; it is the
	// better answer, so it is preferred over composing one.
	select {
	case <-h.done:
		return h.out.v, h.out.err
	default:
	}
	var zero T
	select {
	case <-h.started:
		return zero, fmt.Errorf("embedding request abandoned by its caller while in flight: %w", ctx.Err())
	default:
		return zero, abandonedQueued(h.bound, ctx.Err())
	}
}

// abandonedQueued names the interval the caller's context ended in: the wait for a
// consumer, before anything was sent. The request ceiling (LLMConfig.RequestTimeout) does
// not cover this interval — it starts when a worker begins the request — so the only bound
// on a queued wait is the caller's own context, and this says so. bound is the number of
// consumers, so the reader also knows how many were ahead of it at most; a Resolved
// handle never composes this, having never been queued.
func abandonedQueued(bound int, err error) error {
	return fmt.Errorf("embedding request abandoned by its caller while queued, before it was sent (%d in flight is the bound): %w", bound, err)
}

// pendingSet is one Submit over a provider WITHOUT the array input: one request per
// text, presented as one handle. Its outcome is in when EVERY member's is — one joiner
// goroutine waits for each member in turn and then closes done, and Resolve waits on that
// rather than on the members, so that a caller that has Resolve's answer always finds Done
// closed (the pin that says so caught a first version that collected the members directly
// and could return before the joiner had closed done). Its Started is the first member's,
// since that is when the first of them left. A member's error is the set's, reported once
// every member is in; the others are not abandoned early, which is the one place this
// differs from EmbedBatch's fallback, which stopped at the first error because it sent the
// requests one after another.
type pendingSet struct {
	members []*handle[*vector.EvaluationVector]
	done    chan struct{}
}

func newPendingSet(members []*handle[*vector.EvaluationVector]) *pendingSet {
	ps := &pendingSet{members: members, done: make(chan struct{})}
	go func() {
		for _, m := range members {
			<-m.done
		}
		close(ps.done)
	}()
	return ps
}

func (ps *pendingSet) Resolve(ctx context.Context) ([]*vector.EvaluationVector, error) {
	select {
	case <-ps.done:
	case <-ctx.Done():
		// The same reading as handle.Resolve: an outcome that landed in the same
		// instant is preferred; otherwise the interval is named by the first member
		// that is not in, because its handle knows whether it was sent.
		select {
		case <-ps.done:
		default:
			for _, m := range ps.members {
				select {
				case <-m.done:
					continue
				default:
					_, err := m.Resolve(ctx)
					return nil, err
				}
			}
		}
	}
	out := make([]*vector.EvaluationVector, 0, len(ps.members))
	for _, m := range ps.members {
		v, err := m.Resolve(ctx)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

func (ps *pendingSet) Done() <-chan struct{}    { return ps.done }
func (ps *pendingSet) Started() <-chan struct{} { return ps.members[0].started }

// queuedEmbedder is what NewEmbedder returns: the provider's embedder behind the queue.
// Embed and EmbedBatch are submit-then-resolve, Submit is submit alone; nothing else is
// exported, and the inner embedder is reached by the workers alone.
type queuedEmbedder struct {
	inner Embedder
	q     *embedQueue
}

// queuedBatchEmbedder is the same over a provider that offers the array input. It is a
// separate type so that a provider WITHOUT batch support is not made to look as if it
// had it: callers type-assert for BatchEmbedder and fall back to Embed, and that choice
// stays theirs. One batch is one request and holds one slot — through EmbedBatch and
// through Submit alike.
type queuedBatchEmbedder struct {
	queuedEmbedder
	batch BatchEmbedder
}

// queued wraps a provider embedder in a queue of its own with the given number of
// consumers (a value below one is DefaultEmbedInFlight). Each embedder is one endpoint
// and one model, so the bound is per embedder: two embedders against two endpoints are
// two capacities, and a process-wide queue would bound the wrong thing.
func queued(inner Embedder, consumers int) Embedder {
	base := queuedEmbedder{inner: inner, q: newEmbedQueue(consumers)}
	if b, ok := inner.(BatchEmbedder); ok {
		return &queuedBatchEmbedder{queuedEmbedder: base, batch: b}
	}
	return &base
}

func (e *queuedEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	h := submit(e.q, ctx, func(ctx context.Context) (*vector.EvaluationVector, error) {
		return e.inner.Embed(ctx, text)
	})
	return h.Resolve(ctx)
}

// Submit over a provider without the array input is one request per text, each waiting
// its own turn at the door — what EmbedBatch's fallback sends, handed in rather than
// waited for.
func (e *queuedEmbedder) Submit(ctx context.Context, texts []string) Pending {
	if len(texts) == 0 {
		return Resolved(nil, nil)
	}
	members := make([]*handle[*vector.EvaluationVector], 0, len(texts))
	for _, text := range texts {
		members = append(members, submit(e.q, ctx, func(ctx context.Context) (*vector.EvaluationVector, error) {
			return e.inner.Embed(ctx, text)
		}))
	}
	return newPendingSet(members)
}

func (e *queuedBatchEmbedder) EmbedBatch(ctx context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	return e.Submit(ctx, texts).Resolve(ctx)
}

// Submit over a provider with the array input is one request, whatever the count.
func (e *queuedBatchEmbedder) Submit(ctx context.Context, texts []string) Pending {
	return submit(e.q, ctx, func(ctx context.Context) ([]*vector.EvaluationVector, error) {
		return e.batch.EmbedBatch(ctx, texts)
	})
}

// Close shuts the queue down; see embedQueue.close. It is the io.Closer an owner of the
// embedder calls when replacing or discarding it. An embedder that is never closed keeps
// its owner and workers parked for the life of the process, which is a leak of a few
// goroutines and nothing else — no request, no connection, no slot.
// StatedInputCapacity forwards to the provider embedder's own reading of its endpoint's
// metadata. A provider that offers none reports InputSourceNone, which is a statement
// about the endpoint and not a failure.
func (e *queuedEmbedder) StatedInputCapacity(ctx context.Context) InputCapacity {
	if s, ok := e.inner.(inputCapacityStater); ok {
		return s.statedInputCapacity(ctx)
	}
	return InputCapacity{Source: InputSourceNone}
}

// ProbeInputCapacity sends the probe THROUGH THIS QUEUE — e.Embed, not e.inner.Embed.
//
// A probe is a request to the endpoint and there is no reason for it to be the one request
// that walks past the door: it holds a slot like every other, so a probe issued while a
// sweep is running does not add to what is in flight. That it costs an extra turn at
// construction is the correct price.
func (e *queuedEmbedder) ProbeInputCapacity(ctx context.Context, probeBytes int) InputCapacity {
	return probeInputCapacity(ctx, e, probeBytes)
}

func (e *queuedEmbedder) Close() error {
	e.q.close()
	return nil
}
