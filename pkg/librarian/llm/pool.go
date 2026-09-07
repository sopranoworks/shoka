package llm

import (
	"context"
	"errors"
	"fmt"
)

// A pool is the bound on how many requests this process has at one endpoint at once, and
// it is the ONLY mechanism in the tree that decides that. Until 2026-09-07 it was
// `embedQueue`, built for the embedding role alone (b2c20aaa, ecbee8b5) and applied to no
// other: the chat client issued every request directly, and the cross-encoder held a
// process-wide semaphore of its own. This file is that queue with the role's names taken
// off, held by the PROCESS — three of them, one per role, package-level (embedding.go,
// chat.go, ranking.go) — so that a client rebuilt on every reload is a new door onto the
// same pool rather than a new pool beside the old one.
//
// # What a pool knows and what it does not
//
// A pool knows a number of consumers, a queue of jobs in arrival order, and the WORD its
// requests go by in a message ("embedding request", "chat request", "ranking"). It knows
// nothing about any endpoint, model, SDK or role: a job is a closure the submitter wrote,
// and what the closure does is the role's. There is no `any` value, no type switch and no
// reflection here; `[T any]` is the spelling of a constraint.
//
// # What owns each piece of state
//
// ONE goroutine (own) holds the queue and the consumer count and is the only thing that
// reads or writes either. Everything else is a message to it:
//
//   - submit:   a job to queue. The owner ALWAYS receives it, so a send completes as soon
//     as the owner's loop turns; the queue's depth is enforced by admission
//     (below), not by refusing to receive.
//   - withdraw: a job to remove, with the reason. Sent by a submitter whose context
//     ended while it waited, or by a handle whose Resolve gave up while queued.
//   - ready:    the owner sends, workers receive, the owner closes it at shutdown.
//     Unbuffered, so a send completes only when a worker is free: that is the
//     whole of the in-flight bound. A nil job on it tells the worker that
//     receives it to exit (see resize).
//   - resize:   a new consumer count. The owner alone starts the extra workers, or
//     hands workers a nil to make them exit.
//   - retire:   a door being closed. The owner closes the door's channel and fails
//     every queued job that came through it.
//   - closeReq: shut the pool down. Tests and harnesses; never production.
//   - done:     closed by the owner alone when it returns.
//
// There is no mutex, no atomic and no semaphore in this file.
//
// # The queue, and its depth
//
// The owner holds a slice of jobs in the order their submit messages arrived. The first
// ones — as many as there are consumers — are ADMITTED: their submitters have returned
// and hold handles, and a freed worker finds its next job already in hand. Beyond that
// depth a job is in the slice but its submitter is still inside submit, waiting on the
// job's admission channel, which the owner closes when a dispatch frees a place. That is
// the back-pressure: a submitter with a backlog cannot hand in more than one per slot
// ahead of anyone else, and what it holds while it waits is its own request and nothing
// of the pool's. It is the fairness ecbee8b5 bought by having the owner hold ONE, kept —
// and now the wait is the pool's rather than the runtime's channel queue: it is in the
// owner's slice, in order, visible, and a submitter that gives up there is told how many
// were ahead of it. Nothing is refused, because what a refused caller would do is wait.
//
// # Cancellation
//
// The owner watches no context. A submitter waiting for admission watches its own and
// sends withdraw when it ends; a handle whose Resolve is abandoned while queued does the
// same. The check at dispatch (the first lines of a job's exec) is the backstop for a
// handle nobody resolves: the worker fails it without sending. A request that had already
// left runs on the caller's context, so the provider aborts it and the slot frees itself.
//
// # Retirement
//
// A pool outlives every client. What a client can do when it is replaced is retire its
// DOOR: everything queued through it fails without being sent, nothing more is accepted
// through it, what is in flight finishes, and every other door onto the same pool is
// untouched. The pool itself is closed only by the tests that pin shutdown.

// job is what a submitter hands the owner: the caller's context and the door's retired
// channel, so a worker can decline a job whose caller or client has gone; exec, which a
// worker runs to issue the request and deliver the outcome; and fail, which delivers an
// error without running. admitted is closed by the owner when the job is within the
// queue's depth, and bound is written by the owner just before dispatch so the worker's
// own refusal can name it.
//
// Exactly one of exec and fail is ever called for a job, by exactly one goroutine: the
// submitter when the job could not be handed to the owner, the owner when the job is
// withdrawn, retired or the pool closes, or the worker that received it. Each delivers
// the outcome once, and the handle's done channel is closed by that delivery and nothing
// else.
type job struct {
	ctx      context.Context
	retired  <-chan struct{}
	admitted chan struct{}
	bound    int
	exec     func()
	fail     func(error)
}

// pool is the bound. See the file comment for what each channel carries.
type pool struct {
	subject  string
	submit   chan *job
	withdraw chan withdrawal
	ready    chan *job
	resize   chan int
	retire   chan *door
	closeReq chan struct{}
	done     chan struct{}
}

// withdrawal is a withdraw message: the job and the reason its caller gave up.
type withdrawal struct {
	job   *job
	cause error
}

// door is one client's way onto a pool. Closing it retires that client's work; the pool
// and every other door are unaffected. A door is a value, not a goroutine, so a client
// that is never closed leaks nothing.
type door struct {
	p       *pool
	retired chan struct{}
}

// newPool starts a pool whose requests are called subject in messages, with consumers
// workers. A count below one is one: a pool with no consumer would queue forever.
func newPool(subject string, consumers int) *pool {
	if consumers < 1 {
		consumers = 1
	}
	p := &pool{
		subject:  subject,
		submit:   make(chan *job),
		withdraw: make(chan withdrawal),
		ready:    make(chan *job),
		resize:   make(chan int),
		retire:   make(chan *door),
		closeReq: make(chan struct{}),
		done:     make(chan struct{}),
	}
	go p.own(consumers)
	return p
}

// door opens a new door onto the pool.
func (p *pool) door() *door {
	return &door{p: p, retired: make(chan struct{})}
}

// setConsumers hands the owner a new consumer count. It returns once the owner has taken
// the message, so a submission made after it is bounded by the new count. A count below
// one is ignored: the role's constructor resolves its default before calling this.
func (p *pool) setConsumers(n int) {
	if n < 1 {
		return
	}
	select {
	case p.resize <- n:
	case <-p.done:
	}
}

// close retires the door. It returns once the owner has done so: everything queued
// through this door has failed, and a submission through it after this fails at once.
// Closing twice, or from two goroutines, is harmless — the owner closes the channel
// once and answers every message.
func (d *door) close() {
	select {
	case d.p.retire <- d:
	case <-d.p.done:
	}
}

// own is the pool's single owner.
func (p *pool) own(consumers int) {
	defer close(p.done)
	for i := 0; i < consumers; i++ {
		go p.work()
	}
	var queue []*job
	admitted := 0 // the queue's admitted prefix: submitters returned, handles held
	shrink := 0   // workers still to be told to exit after a resize downward

	// admit closes the admission channel of every job now within the depth.
	admit := func() {
		for admitted < consumers && admitted < len(queue) {
			close(queue[admitted].admitted)
			admitted++
		}
	}
	// drop removes queue[i] and fails it. A job that was not yet admitted is admitted
	// on its way out, so its submitter stops waiting and finds the handle resolved.
	drop := func(i int, err error) {
		j := queue[i]
		if i < admitted {
			admitted--
		}
		queue = append(queue[:i], queue[i+1:]...)
		p.fail(j, err)
	}

	for {
		// A nil channel is never ready in a select. With nothing to dispatch the
		// ready half of the select does not exist this round. A pending shrink is
		// served before the queue's head, so a worker that frees exits promptly.
		var ready chan<- *job
		var item *job
		switch {
		case shrink > 0:
			ready = p.ready
		case len(queue) > 0:
			ready = p.ready
			item = queue[0]
			item.bound = consumers
		}
		select {
		case j := <-p.submit:
			queue = append(queue, j)
			admit()
		case ready <- item:
			if item == nil {
				shrink--
				continue
			}
			queue = queue[1:]
			admitted--
			admit()
		case w := <-p.withdraw:
			for i, j := range queue {
				if j != w.job {
					continue
				}
				if i < admitted {
					drop(i, p.abandonedQueued(consumers, w.cause))
				} else {
					drop(i, p.abandonedAtTheDoor(consumers, i, w.cause))
				}
				admit()
				break
			}
		case n := <-p.resize:
			switch {
			case n > consumers:
				grow := n - consumers
				// A pending shrink is workers that are still running: the growth is
				// served from them first, and only the remainder is started.
				if shrink >= grow {
					shrink -= grow
				} else {
					for i := 0; i < grow-shrink; i++ {
						go p.work()
					}
					shrink = 0
				}
			case n < consumers:
				shrink += consumers - n
			}
			consumers = n
			admit()
		case d := <-p.retire:
			select {
			case <-d.retired:
			default:
				close(d.retired)
			}
			for i := 0; i < len(queue); {
				if queue[i].retired == d.retired {
					drop(i, p.closed(errClientClosed))
					continue
				}
				i++
			}
			admit()
		case <-p.closeReq:
			for _, j := range queue {
				p.fail(j, p.closed(errPoolClosed))
			}
			close(p.ready)
			return
		}
	}
}

// fail delivers err to a job the owner is discarding. A job still waiting for admission
// is admitted on its way out, so its submitter returns and finds the handle resolved.
func (p *pool) fail(j *job, err error) {
	select {
	case <-j.admitted:
	default:
		close(j.admitted)
	}
	j.fail(err)
}

// work is one in-flight slot. It runs one job at a time, from receipt to outcome, and
// exits when the owner closes ready or hands it a nil. A job in progress when either
// happens runs to its own end.
func (p *pool) work() {
	for j := range p.ready {
		if j == nil {
			return
		}
		j.exec()
	}
}

// close shuts the pool down: every queued job resolves to errPoolClosed, no further
// submission is accepted, and the workers exit after the job each is holding, if any. It
// returns once the owner has done that. It does NOT wait for in-flight requests: each is
// bounded by its own caller's context and the provider's request ceiling. Calling it
// twice, or from two goroutines, is harmless. Production never calls it — the three
// pools live as long as the process — so it exists for the tests that pin shutdown.
func (p *pool) close() {
	select {
	case p.closeReq <- struct{}{}:
	case <-p.done:
	}
	<-p.done
}

// outcome is what a handle carries: the value or the error, once.
type outcome[T any] struct {
	v   T
	err error
}

// handle is the future a submission returns. out is written exactly once (see job) and
// done is closed by that same write, so a reader that has seen done closed sees out;
// started is closed by the worker that begins the request, so a caller that gives up can
// say whether its request had been sent.
type handle[T any] struct {
	p       *pool
	job     *job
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

// submit hands fn to the pool on behalf of ctx, through door d, and returns the handle
// its outcome will arrive on. It returns once the job is within the queue's depth; while
// the depth is full it waits, in the pool, in arrival order. A caller whose context ends
// while it waits, or whose door is retired, gets a handle already resolved to that error
// and nothing reaches the endpoint.
func submit[T any](d *door, ctx context.Context, fn func(context.Context) (T, error)) *handle[T] {
	p := d.p
	h := &handle[T]{p: p, done: make(chan struct{}), started: make(chan struct{})}
	j := &job{ctx: ctx, retired: d.retired, admitted: make(chan struct{})}
	h.job = j
	j.exec = func() {
		// Dispatched, but the caller or its client has gone: the request is not sent.
		// The owner makes the same decision on a withdraw or a retire; this is kept
		// because dispatch and either of those can be ready in the same instant and
		// the owner chooses one.
		if err := ctx.Err(); err != nil {
			h.deliver(outcome[T]{err: p.abandonedQueued(j.bound, err)})
			return
		}
		select {
		case <-d.retired:
			h.deliver(outcome[T]{err: p.closed(errClientClosed)})
			return
		default:
		}
		close(h.started)
		v, err := fn(ctx)
		h.deliver(outcome[T]{v: v, err: err})
	}
	j.fail = func(err error) { h.deliver(outcome[T]{err: err}) }

	select {
	case <-d.retired:
		j.fail(p.closed(errClientClosed))
		return h
	default:
	}
	select {
	case p.submit <- j:
	case <-p.done:
		j.fail(p.closed(errPoolClosed))
		return h
	case <-ctx.Done():
		j.fail(p.abandonedBeforeQueued(ctx.Err()))
		return h
	}
	select {
	case <-j.admitted:
	case <-ctx.Done():
		h.withdraw(ctx.Err())
	case <-p.done:
		<-h.done
	}
	return h
}

// withdraw asks the owner to remove the job and waits for the result: the owner fails
// it, or — if a worker took it in the same instant — the worker's own check fails it
// without sending, or the request had already left and started is closed.
func (h *handle[T]) withdraw(cause error) {
	select {
	case h.p.withdraw <- withdrawal{job: h.job, cause: cause}:
	case <-h.p.done:
	}
	select {
	case <-h.done:
	case <-h.started:
	}
}

// Resolve waits for the outcome, or for the caller's own context, whichever is first.
// When the caller gives up, the error says whether the request was still queued or had
// been sent: the two are different intervals under different bounds (see
// LLMConfig.RequestTimeout and abandonedQueued), and a message that does not say which
// cannot be read. A request still queued is withdrawn, so a handle that was given up on
// does not go on to occupy a slot.
//
// A request that had been sent is running on the submitter's ctx, so the provider aborts
// it when that ends and the worker's slot frees itself; nothing here has to reclaim it.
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
		return zero, h.p.abandonedInFlight(ctx.Err())
	default:
	}
	h.withdraw(ctx.Err())
	select {
	case <-h.done:
		return h.out.v, h.out.err
	default:
		return zero, h.p.abandonedInFlight(ctx.Err())
	}
}

// errClientClosed and errPoolClosed are the causes an unsent request carries when the
// door it came through was retired, or the pool it was queued on was closed. The second
// is only ever seen by a test.
var (
	errClientClosed = errors.New("client closed")
	errPoolClosed   = errors.New("pool closed")
)

// unsent is an error the pool composes for a request that never reached the endpoint.
// It is its own type so that a classifier can tell it from a backend's verdict without
// reading its text (health.go, classifyError): a deadline that ended at the door measured
// nothing about the backend. It unwraps to its cause, so errors.Is finds the context
// error or the closed sentinel however the role wraps it.
type unsent struct {
	text  string
	cause error
}

func (u *unsent) Error() string { return u.text + ": " + u.cause.Error() }
func (u *unsent) Unwrap() error { return u.cause }

// closed names a request that will not be sent because its client, or the pool, is gone.
func (p *pool) closed(cause error) error {
	return &unsent{text: p.subject + " will not be sent", cause: cause}
}

// abandonedQueued names the interval the caller's context ended in: the wait for a
// consumer, before anything was sent. The request ceiling (LLMConfig.RequestTimeout) does
// not cover this interval — it starts when a worker begins the request — so the only bound
// on a queued wait is the caller's own context, and this says so. bound is the number of
// consumers, so the reader also knows how many were ahead of it at most.
func (p *pool) abandonedQueued(bound int, cause error) error {
	return &unsent{
		text:  fmt.Sprintf("%s abandoned by its caller while queued, before it was sent (%d in flight is the bound)", p.subject, bound),
		cause: cause,
	}
}

// abandonedAtTheDoor is the same for a caller that gave up while its request was beyond
// the queue's depth: it says how many requests were ahead of it.
func (p *pool) abandonedAtTheDoor(bound, ahead int, cause error) error {
	return &unsent{
		text: fmt.Sprintf("%s abandoned by its caller while waiting at the door, before it was queued (%d in flight is the bound; %d ahead of it)",
			p.subject, bound, ahead),
		cause: cause,
	}
}

// abandonedBeforeQueued is the narrowest case: the context ended before the owner had
// even received the job. It is the same interval as far as a caller is concerned —
// queued, not sent — so it says so in the same words, with no bound to name.
func (p *pool) abandonedBeforeQueued(cause error) error {
	return &unsent{text: p.subject + " abandoned by its caller while queued, before it was sent (before the pool had received it)", cause: cause}
}

// abandonedInFlight is NOT an unsent: the request had left, and what the endpoint does
// with an abandoned request is a fact about the endpoint.
func (p *pool) abandonedInFlight(cause error) error {
	return fmt.Errorf("%s abandoned by its caller while in flight: %w", p.subject, cause)
}
