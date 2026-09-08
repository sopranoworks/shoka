package llm

import (
	"context"
	"errors"
	"fmt"
	"time"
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
//   - served:   what a worker learned about the endpoint from the job it just ran. The
//     worker sends, the owner receives; it is how the outcome of a request
//     reaches the one goroutine entitled to decide anything from it. Before
//     2026-09-08 the worker discarded it and the pool knew nothing about any
//     endpoint at all.
//   - cadence:  how long to wait between probes while holding, from the role's
//     `request_timeout`. Configuration, like the consumer count, and sent from
//     the same place at the same time.
//   - ask:      a caller asking, before it submits, whether the endpoint is failing. The
//     asker sends a reply channel of its own; the owner answers on it.
//   - closeReq: shut the pool down. Tests and harnesses; never production.
//   - done:     closed by the owner alone when it returns.
//
// There is no mutex, no atomic and no semaphore in this file.
//
// # Holding: what the pool does with an endpoint that has stopped serving
//
// Decided in progress/2026-09-07-the-dispatcher-retries.md and built on 2026-09-08. Two
// mechanisms, and the first is what makes the second's condition observable:
//
//   - **The retry is the worker's**, inside job.exec: one further attempt of the SAME
//     request, on the same slot, for the same caller, when the role's reading of the
//     outcome says the endpoint did not serve it. Once — not a budget of tries, but the
//     number of observations that separate an event from a state.
//   - **The failing condition is the endpoint's last answers, and it is not a count**:
//     the request it most recently did not serve was sent again and was not served again,
//     and it has served nothing since. The first half is the worker's retry; the second is
//     any other job reporting that it WAS served, which clears the state.
//
// While holding, the owner dispatches nothing but the head of the queue, one at a time,
// as the probe — a real request a caller asked for, whose answer goes to that caller.
// Recovery is the probe being served. Queued jobs are not failed: their own contexts are
// the bound they always had, and a caller that gives up while held is told the request was
// HELD, not sent, and what the endpoint's last answer was.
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
//
// exec RETURNS what the attempt established about the endpoint, which the worker carries
// to the owner. It is the job's own reading of its own outcome, taken through the door's
// predicate, so nothing in this file has to know what an SDK error is.
type job struct {
	ctx      context.Context
	retired  <-chan struct{}
	admitted chan struct{}
	bound    int
	exec     func() report
	fail     func(error)
}

// report is what a worker tells the owner after running one job.
//
// It carries a verdict about the ENDPOINT and nothing about the request: not the value,
// not the caller, not which door it came through. The owner is entitled to decide from
// this and the queue, and to nothing else.
//
// measured false is a job that established nothing — its caller stopped, or it was never
// sent. It leaves the pool's belief exactly as it was; in particular it does not clear a
// hold, because a request nobody sent is not the endpoint serving something.
type report struct {
	measured bool
	served   bool
	// cause is the endpoint's last answer, kept only when the report says the endpoint
	// is not serving. It is what a held caller is told and what a caller asking the
	// pool reads.
	cause error
}

// pool is the bound. See the file comment for what each channel carries.
type pool struct {
	subject  string
	submit   chan *job
	withdraw chan withdrawal
	ready    chan *job
	served   chan report
	cadence  chan time.Duration
	ask      chan chan<- state
	resize   chan int
	retire   chan *door
	closeReq chan struct{}
	done     chan struct{}
}

// state is the owner's answer to a caller that asked whether the endpoint is failing.
type state struct {
	Failing
	holding bool
}

// Failing is what the dispatcher has measured about a role's endpoint: it has stopped
// serving, since when, and what its last answer was.
//
// It is a MEASUREMENT and not a status card. The card (health.go) is the operator's view
// of whether a configuration is usable; this is what one caller asks one pool before it
// decides whether to submit at all. Cause is the endpoint's own last error, unwrapped no
// further than the role wrapped it.
type Failing struct {
	Since time.Time
	Cause error
}

// Held is asked of a role's client — by type assertion, the way Dispatcher and
// BatchEmbedder are asked — before submitting.
//
// It exists for the caller with something better to do than wait: a search whose query
// embedding would be held can degrade to its term half AT ONCE, with the endpoint's own
// cause, instead of spending its whole ceiling to learn what the pool already knows. A
// caller with nothing better to do — an index build — does not ask, and waits, which
// against an endpoint that comes back is the right thing: its files are written when the
// endpoint returns.
//
// It is deliberately not a method on Client, Embedder or Ranker: those are the shapes a
// provider implements, and an endpoint's health is not a provider's business.
type Held interface {
	// Holding reports whether the role's pool is holding work because its endpoint has
	// stopped serving. The second return is false when it is dispatching normally, and
	// the Failing value is then zero.
	Holding() (Failing, bool)
}

// withdrawal is a withdraw message: the job and the reason its caller gave up.
type withdrawal struct {
	job   *job
	cause error
}

// door is one client's way onto a pool. Closing it retires that client's work; the pool
// and every other door are unaffected. A door is a value, not a goroutine, so a client
// that is never closed leaks nothing.
//
// reading is the role's predicate: what one attempt's outcome says about the endpoint,
// and the wait the endpoint stated. The ROLE supplies it, the same way the role supplies
// the closure a worker runs, so that the pool decides when to send and never what an SDK
// error is. All three roles supply the same function (serviceOf, service.go) — one
// endpoint's 503 means the same thing whichever role asked it — and the pool cannot tell.
type door struct {
	p       *pool
	retired chan struct{}
	reading func(error) (endpointReading, time.Duration)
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
		served:   make(chan report),
		cadence:  make(chan time.Duration),
		ask:      make(chan chan<- state),
		resize:   make(chan int),
		retire:   make(chan *door),
		closeReq: make(chan struct{}),
		done:     make(chan struct{}),
	}
	go p.own(consumers)
	return p
}

// door opens a new door onto the pool, with the role's reading of an outcome.
func (p *pool) door(reading func(error) (endpointReading, time.Duration)) *door {
	return &door{p: p, retired: make(chan struct{}), reading: reading}
}

// clientBuilt tells the owner that a client for this role has been built, and hands it the
// probe cadence to use while holding.
//
// # It forgets what the pool believed about the endpoint, and that is decided rather than
// convenient
//
// A pool outlives every client, and a client is rebuilt when the configuration is applied
// or reloaded — which is the one moment the ADDRESS its requests go to may have changed.
// A hold is a measurement OF AN ENDPOINT: carried across a rebuild that re-pointed the
// role, it would hold requests to an endpoint nothing has measured, which is the fault
// HealthCancelled exists to prevent, stated the other way round.
//
// Carried across a rebuild that did NOT re-point it, the cost of forgetting is exactly one
// probe: the first request becomes the head of the queue, is sent, and if the endpoint is
// still not serving the hold is back after that request's two attempts. One request's
// worth of information, bounded, against a belief that might be about somewhere else.
//
// The tree already reasons this way about a stored derivation whose conditions changed
// (internal/storage, storedBuildConditions.firstDiff discards a vector store when the
// model, provider or bound moves): what was measured under other conditions is not
// evidence about these.
//
// progress/2026-09-07-the-dispatcher-retries.md is SILENT on reconfiguration — it argues
// the state within one client's life — so this is a reading taken here and named, not one
// quoted from it.
//
// # Where the cadence comes from, and why there is no key for it
//
// It is the operator's `request_timeout` — the ceiling they already stated on one round
// trip — handed in beside the consumer count by the same constructor call. A probe
// against a refusing endpoint is sent, refused, and the next is sent one ceiling later; a
// probe against a hung one costs that interval by construction. So the failing state
// costs ONE request per ceiling whatever the endpoint does, and no second operator
// statement about how long an unanswered request may cost enters the configuration
// (progress/2026-09-07-the-dispatcher-retries.md §2.4, which considered a `retry_after`
// key beside the three `in_flight` keys and rejected it for exactly that reason).
//
// Zero is what a caller that set no ceiling gets, and it means no wait between probes —
// the same posture LLMConfig.RequestTimeout's own zero takes, and for the same reason:
// the offline tests in this package rely on it, and the SERVER always sets it. A zero
// cadence still holds: while failing, the pool dispatches ONE request at a time and only
// after the previous one's verdict is in, so what zero removes is the interval, not the
// hold.
func (p *pool) clientBuilt(d time.Duration) {
	select {
	case p.cadence <- d:
	case <-p.done:
	}
}

// holding asks the owner whether the endpoint has stopped serving. The reply channel is
// the asker's own and is buffered, so the owner's answer never blocks on a caller that
// went away between asking and reading.
func (p *pool) holding() (Failing, bool) {
	reply := make(chan state, 1)
	select {
	case p.ask <- (chan<- state)(reply):
	case <-p.done:
		return Failing{}, false
	}
	select {
	case st := <-reply:
		return st.Failing, st.holding
	case <-p.done:
		return Failing{}, false
	}
}

// holding is the same question asked through a door, which is what a role's client holds.
func (d *door) holding() (Failing, bool) { return d.p.holding() }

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

	// The endpoint's state, owned here and nowhere else. holding is the condition of
	// progress/2026-09-07-the-dispatcher-retries.md §2.3, and it is a BELIEF the owner
	// holds rather than anything it computes: a worker establishes it (job.exec's one
	// retry is the "sent again" half) and reports it, and any worker reporting that the
	// endpoint served something clears it — which is the condition's "and it has served
	// nothing since".
	//
	// There is no count here, no window and no rate. holding is a bool, since is when it
	// became true, and cause is the endpoint's last answer.
	holding := false
	var since time.Time
	var cause error

	// inFlight is how many jobs this owner has handed to workers and not yet had a
	// report for. It is the owner's own count of its own dispatches, not a measurement:
	// while holding it is what keeps the probe to ONE request at a time, and jobs that
	// were already in flight when the hold began are allowed to finish rather than being
	// cut short.
	inFlight := 0

	// cadence is the probe interval (clientBuilt); wait is non-nil while it has not
	// elapsed, and timer is what will close it. A fresh timer per interval, stopped when
	// the hold clears, so a Reset can never race a fire.
	cadence := time.Duration(0)
	var timer *time.Timer
	var wait <-chan time.Time
	stopWaiting := func() {
		if timer != nil {
			timer.Stop()
			timer = nil
		}
		wait = nil
	}
	waitOneCadence := func() {
		stopWaiting()
		if cadence <= 0 {
			return
		}
		timer = time.NewTimer(cadence)
		wait = timer.C
	}
	defer stopWaiting()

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
		// While holding, the head of the queue is the PROBE and it is the only thing
		// dispatched: one at a time (inFlight == 0), and not before the cadence has
		// elapsed (wait == nil). It is a real request a real caller asked for — a
		// synthetic probe would be a request nobody wanted, answered by a different
		// path than the one being watched — and when it is served its answer goes to
		// the caller who submitted it, like any other job.
		case len(queue) > 0 && (!holding || (inFlight == 0 && wait == nil)):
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
			inFlight++
			admit()
		case w := <-p.withdraw:
			for i, j := range queue {
				if j != w.job {
					continue
				}
				switch {
				// A caller that gave up while the pool was HOLDING did not
				// merely wait behind other work: it waited behind an endpoint
				// that had been measured not serving, and the measurement is
				// the probe's. So it is told that, and not that its request was
				// abandoned in a queue — the two are classified differently and
				// only one of them is a fact about the backend (health.go).
				case holding:
					drop(i, p.heldBack(since, cause, w.cause))
				case i < admitted:
					drop(i, p.abandonedQueued(consumers, w.cause))
				default:
					drop(i, p.abandonedAtTheDoor(consumers, i, w.cause))
				}
				admit()
				break
			}
		case r := <-p.served:
			inFlight--
			switch {
			case !r.measured:
				// The request established nothing about the endpoint.
			case r.served:
				// "and it has served nothing since" — it has, so the state
				// clears. Recovery is exactly this, and there is no half-open
				// count and no ramp: the consumer count is already the
				// operator's statement of what the endpoint takes.
				holding = false
				cause = nil
				stopWaiting()
			default:
				if !holding {
					holding = true
					since = time.Now()
				}
				cause = r.cause
				waitOneCadence()
			}
		case <-wait:
			// The cadence has elapsed; the next head may go as the probe.
			stopWaiting()
		case d := <-p.cadence:
			// A client for this role was built. See clientBuilt for why the
			// endpoint's state is forgotten here and not merely re-cadenced.
			cadence = d
			holding = false
			cause = nil
			since = time.Time{}
			stopWaiting()
		case reply := <-p.ask:
			if holding {
				reply <- state{Failing: Failing{Since: since, Cause: cause}, holding: true}
			} else {
				reply <- state{}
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
		// The outcome goes to the owner, which is the only goroutine entitled to
		// decide anything from it. The done arm is the shutdown case: the owner has
		// returned, so there is nobody to tell and nothing left to decide.
		select {
		case p.served <- j.exec():
		case <-p.done:
			return
		}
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
	j.exec = func() report {
		// Dispatched, but the caller or its client has gone: the request is not sent.
		// The owner makes the same decision on a withdraw or a retire; this is kept
		// because dispatch and either of those can be ready in the same instant and
		// the owner chooses one.
		if err := ctx.Err(); err != nil {
			h.deliver(outcome[T]{err: p.abandonedQueued(j.bound, err)})
			return report{}
		}
		select {
		case <-d.retired:
			h.deliver(outcome[T]{err: p.closed(errClientClosed)})
			return report{}
		default:
		}
		close(h.started)
		v, err := fn(ctx)
		read, stated := d.read(ctx, err)
		if read == endpointUnserved {
			// ONE further observation of the SAME request, on the same slot, for
			// the same caller. Not a budget of tries: one failure is an event, and
			// the difference between "that request was unlucky" and "the endpoint
			// is not serving" is exactly one further observation of the same
			// request. A third would ask HOW OFTEN, which manifest/never.md
			// forbids reading, and after the second the question is no longer this
			// request's — it is the pool's.
			//
			// The slot is HELD across it rather than re-queued: a retry that went
			// back into the queue has already paid its turn and would pay it again
			// under load, with its caller's context — the only bound on a queued
			// wait — ticking. A wait the endpoint STATED is spent here too, because
			// an endpoint that says "not for another n seconds" would not serve a
			// different request in that interval either.
			if !sleepUntil(ctx, stated) {
				h.deliver(outcome[T]{v: v, err: err})
				return report{}
			}
			v, err = fn(ctx)
			read, _ = d.read(ctx, err)
			if read == endpointUnserved {
				read = endpointNotServing
			}
		}
		h.deliver(outcome[T]{v: v, err: err})
		switch read {
		case endpointServed:
			return report{measured: true, served: true}
		case endpointNotServing:
			return report{measured: true, cause: err}
		}
		return report{}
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

// read takes the role's reading of one attempt's outcome, with one thing decided here
// that the role's predicate cannot see: WHOSE deadline ended the attempt.
//
// A context.DeadlineExceeded is the same error whether the caller's own deadline fired or
// the request ceiling did — the observation ceilingError was written for — and only this
// side holds the caller's context. If the caller's context is over, the attempt measured
// nothing about the endpoint: the caller stopped waiting, and what an endpoint does with a
// request its caller abandoned is not evidence that it has stopped serving.
func (d *door) read(ctx context.Context, err error) (endpointReading, time.Duration) {
	if ctx.Err() != nil {
		return nothingMeasured, 0
	}
	return d.reading(err)
}

// sleepUntil waits out the endpoint's stated wait, and reports whether the caller is still
// there afterwards. A zero wait returns at once — an endpoint that refused a connection is
// not made ready by a wait of a length this process can invent, so where it stated nothing
// the retry is immediate.
func sleepUntil(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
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

// held is a request the pool did NOT send because the endpoint had stopped serving, whose
// caller then stopped waiting for it.
//
// It is its own type, and it is deliberately not an unsent, because the two say opposite
// things about the evidence. An unsent measured nothing — a queue that was merely full, a
// client retired by a reload — and classifies as HealthCancelled. This one is the
// opposite: something WAS measured, by the probe, and the reason this caller's request
// never left is that measurement. So it classifies as HealthUnreachable carrying the
// probe's cause, is a backend verdict, and reaches the status card
// (progress/2026-09-07-the-dispatcher-retries.md §2.4). The caller is entitled to the
// probe's answer; it is why its request was held.
//
// It unwraps to the caller's OWN cause, so errors.Is still finds whichever context error
// ended its wait, and it names the endpoint's last answer in its text rather than
// wrapping it — a reader chasing errors.Is should not walk from one caller's deadline
// into another request's 503.
type held struct {
	subject string
	since   time.Time
	probe   error
	cause   error
}

func (h *held) Error() string {
	probe := "none"
	if h.probe != nil {
		probe = h.probe.Error()
	}
	return fmt.Sprintf("%s held, not sent: the endpoint has not served for %s (its last answer: %s): %s",
		h.subject, time.Since(h.since).Round(time.Second), probe, h.cause)
}

func (h *held) Unwrap() error { return h.cause }

// heldBack names a request that was held rather than queued behind other work.
func (p *pool) heldBack(since time.Time, probe, cause error) error {
	return &held{subject: p.subject, since: since, probe: probe, cause: cause}
}
