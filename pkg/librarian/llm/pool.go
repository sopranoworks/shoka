package llm

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// # What a queue in front of an inference server is for
//
// Everything in this file follows from four sentences, and where a decision below is
// argued it is argued from these and not from what the code used to do:
//
//   - **It bounds how many requests this process has at one endpoint at once**, so that a
//     caller's wait is Shoka's — visible, ordered, withdrawable — rather than the server's,
//     where it is none of those.
//   - **It preserves arrival order.**
//   - **It lets a caller withdraw**, and frees the slot when one does.
//   - **It tells a caller which of those happened to it**: queued and never sent, sent and
//     abandoned, or held behind an endpoint that had been measured not serving.
//
// And what it is NOT for: deciding an endpoint is unwell and stopping on that account,
// making the next caller pay for the last one's failure, or inventing a duration. The
// three things this file did wrong until 2026-09-10 were one of each
// (reports/2026-09-10-inside-the-pool.md).
//
// # What a pool knows and what it does not
//
// A pool knows a number of consumers, a queue of jobs in arrival order, the WORD its
// requests go by in a message ("embedding request", "chat request", "ranking"), and what
// its endpoint's last answers were. It knows nothing about any model, SDK or role: a job
// is a closure the submitter wrote, and what the closure does is the role's. There is no
// `any` value, no type switch and no reflection here; `[T any]` is the spelling of a
// constraint.
//
// # What owns each piece of state
//
// ONE goroutine (own) holds the queue, the consumer count and the endpoint's state, and is
// the only thing that reads or writes any of them. Everything else is a message to it:
//
//   - submit:   a job to queue. The owner ALWAYS receives it, so a send completes as soon
//     as the owner's loop turns; the queue's depth is enforced by admission
//     (below), not by refusing to receive.
//   - withdraw: a job to remove, with the reason. Sent by a submitter whose context
//     ended while it waited, or by a handle whose Resolve gave up while queued.
//   - ready:    the owner sends, workers receive, the owner closes it at shutdown.
//     Unbuffered, so a send completes only when a worker is free — but a free
//     worker is NOT what decides a dispatch. The level is (see below).
//   - resize:   a new consumer count. The owner alone starts the extra workers, or
//     hands workers a nil to make them exit.
//   - retire:   a door being closed. The owner closes the door's channel and fails
//     every queued job that came through it.
//   - served:   what a worker learned about the endpoint from the job it just ran. The
//     worker sends, the owner receives; it is how the outcome of a request
//     reaches the one goroutine entitled to decide anything from it, and it
//     is the ONLY event that frees a place.
//   - built:    a client for this role was built, and the endpoint identity it was built
//     for. See builtFor: a construction does not erase what the pool has
//     measured, and a re-pointing does.
//   - ask:      a caller asking whether the endpoint is failing, and a pin asking what
//     the level is. The asker sends a reply channel of its own.
//   - closeReq: shut the pool down. Tests and harnesses; never production.
//   - done:     closed by the owner alone when it returns.
//
// There is no mutex, no atomic and no semaphore in this file.
//
// # Nothing waits for a clock
//
// **The next request goes when the previous one comes back.** A worker returning with a
// report is what frees a place, and it is the only event that releases work. There is no
// cadence, no backoff, no cool-down, no probe interval and no "try again in n" anywhere in
// this file, and `time` appears in it for three things only: the instant a failing state
// began (a fact, reported to a caller), the wait an ENDPOINT stated in a Retry-After
// (sleepUntil — the one duration in the pool that Shoka did not invent), and the ceiling
// the OPERATOR stated (below, which is configuration).
//
// Until 2026-09-10 there was a fourth: a hold armed a timer for one `request_timeout` and
// refused to dispatch anything to anybody until it fired. The cadence was that constant
// because that constant was to hand — nothing about an endpoint says a recovery takes as
// long as a request may — and the caller who paid it was the NEXT one, with no ceiling of
// its own and no way to know what it was waiting for. Four of the seven questions in one
// run paid ninety seconds each for an endpoint that was answering throughout.
//
// # The ceiling is the caller's whole wait, and it is applied once
//
// `request_timeout` is applied HERE, at submission, to the door, the queue and every
// attempt together — not inside the provider call, where it bounded one HTTP round trip
// and left everything before it unbounded.
//
// The operator's number is a statement about what one request may cost a CALLER, and a
// caller's cost is the wait. Under the old placement the only bound on a queued wait was
// the caller's own context, which for an MCP client that set no deadline is no bound
// (progress/2026-09-07-one-request-pool.md §4.5 said so and nothing was done), and a
// retried request took the ceiling twice, so an operator's 1m30s was a caller's 3m0s.
// Both follow from applying it in the wrong place, and both go with the move.
//
// It is applied with context.WithTimeout, so it remains a ceiling and never a floor: a
// caller whose own deadline is sooner keeps it. Zero is no ceiling, which is what a caller
// that sets none gets and what the offline tests in this package rely on; the SERVER
// always sets it.
//
// # The level: what the endpoint has shown it sustains
//
// The configured count is a CEILING, not a target. An operator who writes 4 is saying
// never more than four; a pool that always runs at four against a server that serves one
// has merely moved the queue to the server, where it is invisible, unordered and cannot be
// withdrawn from — which is the first of the four sentences above, broken.
//
// So the owner keeps a LEVEL: how many it may dispatch at once, at most the configured
// count and never below one. **It starts at one, rises by one when a request is served and
// the level itself was what held work back, and falls by one when the endpoint did not
// serve one.** That is the whole rule, it is arithmetic in ones and the configured bound,
// and it needs no timer and no threshold — `served`, `endpointUnserved` and
// `endpointNotServing` are what the pool already classifies.
//
// **A free worker is not evidence of room.** Four consumers with three idle means one
// request at a time is what is being served, so the level is one and one is dispatched.
// Handing work to the three because they are free is a stampede arranged by arithmetic.
// The surplus workers simply receive nothing: they are retired rather than used, and the
// ones above the level wind down as their jobs finish.
//
// # Holding: what the pool does with an endpoint that has stopped serving
//
// Two mechanisms, and only the first is unchanged since 2026-09-08:
//
//   - **The retry is the worker's**, inside job.exec: one further attempt of the SAME
//     request, on the same slot, for the same caller, when the role's reading of the
//     outcome says the endpoint did not serve it. Once — not a budget of tries, but the
//     number of observations that separate an event from a state. Both attempts are inside
//     the one ceiling the caller was promised.
//   - **The failing condition is the endpoint's last answers, and it is not a count**:
//     the request it most recently did not serve was sent again and was not served again,
//     and it has served nothing since. The first half is the worker's retry; the second is
//     any other job reporting that it WAS served, which clears the state. Decided in
//     progress/2026-09-07-the-dispatcher-retries.md and NOT reopened.
//
// **What the state does NOT do any more is stop dispatch.** It used to refuse to hand any
// job to any worker for a whole cadence. What replaced it is the level, which is at its
// floor after exactly the outcome that used to set the hold: one request at a time, the
// head of the queue, which is the probe the old mechanism dispatched anyway. Recovery is
// that request being served — and then the level rises by one, which is why recovery is
// not a stampede and needs no separate rule.
//
// What the state still does is be a MEASUREMENT a caller can read (Held, below) and a
// reason a caller can be given: a caller that gives up while queued behind an endpoint
// measured not-serving is told THAT, with the endpoint's own last answer, rather than that
// its request was abandoned in a queue. The vector sweep asks it before handing in a
// thousand documents (internal/storage), and a search whose query embedding would wait
// degrades to its term half at once — those callers are why the measurement is kept, and
// they are served by reading it rather than by the pool stopping.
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
// and the wait is the pool's rather than the runtime's channel queue: it is in the owner's
// slice, in order, visible, and a submitter that gives up there is told how many were
// ahead of it. Nothing is refused, because what a refused caller would do is wait.
//
// The depth follows the CONFIGURED count and not the level. It is about how much one
// submitter may hand in ahead of another, which is fairness at the door; the level is
// about how much reaches the endpoint. The two answer different questions.
//
// # Cancellation
//
// The owner watches no context. A submitter waiting for admission watches the job's bound
// — its own context under the ceiling — and sends withdraw when it ends; a handle whose
// Resolve is abandoned while queued does the same. The check at dispatch (the first lines
// of a job's exec) is the backstop for a handle nobody resolves: the worker fails it
// without sending. A request that had already left runs on that same bound, so the
// provider aborts it and the slot frees itself.
//
// # Retirement
//
// A pool outlives every client. What a client can do when it is replaced is retire its
// DOOR: everything queued through it fails without being sent, nothing more is accepted
// through it, what is in flight finishes, and every other door onto the same pool is
// untouched. The pool itself is closed only by the tests that pin shutdown.

// job is what a submitter hands the owner: the BOUND context (the caller's, under the
// role's ceiling) and the door's retired channel, so a worker can decline a job whose
// caller or client has gone; exec, which a worker runs to issue the request and deliver
// the outcome; and fail, which delivers an error without running. admitted is closed by
// the owner when the job is within the queue's depth, and bound is written by the owner
// just before dispatch so the worker's own refusal can name it.
//
// Exactly one of exec and fail is ever called for a job, by exactly one goroutine: the
// submitter when the job could not be handed to the owner, the owner when the job is
// withdrawn, retired or the pool closes, or the worker that received it. Each delivers
// the outcome once, and the handle's done channel is closed by that delivery and nothing
// else.
//
// exec RETURNS what the attempt established about the endpoint, which the worker carries
// to the owner, and a closure that delivers the outcome to the caller. It is the job's own
// reading of its own outcome, taken through the door's predicate, so nothing in this file
// has to know what an SDK error is.
//
// The two are returned rather than the second being run inline, and the worker runs them in
// that order — report to the owner, then deliver to the caller — so that a caller a report
// unblocks can ask the pool a question and be answered from state the report already moved.
// See GN/DV in open.md: run in the other order, a caller told it was held could ask Holding
// before the owner had told itself.
type job struct {
	ctx      context.Context
	retired  <-chan struct{}
	admitted chan struct{}
	bound    int
	exec     func() (report, func())
	fail     func(error)
}

// report is what a worker tells the owner after running one job.
//
// It carries a verdict about the ENDPOINT and nothing about the request: not the value,
// not the caller, not which door it came through. The owner is entitled to decide from
// this and the queue, and to nothing else.
//
// measured false is a job that established nothing — its caller stopped, or it was never
// sent. It leaves the pool's belief exactly as it was, and it moves the level neither way;
// in particular it does not clear a failing state, because a request nobody sent is not
// the endpoint serving something.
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
	built    chan string
	ask      chan chan<- state
	resize   chan int
	retire   chan *door
	closeReq chan struct{}
	done     chan struct{}
}

// state is the owner's answer to a caller that asked about the endpoint.
//
// failing and the Failing value are what a caller reads (Held). level and bound are the
// owner's own arithmetic, readable so that a pin can say what the level did; no caller
// outside this package can reach them, and the pins that matter count what arrives at a
// stand-in rather than reading a number back out of the mechanism.
//
// DECIDED, 2026-09-12 (open.md item EV): level stays unexported and unreadable from
// outside this package. It is the owner's own dispatch arithmetic, not a fact a caller
// needs to act on — the one caller-facing question, "is the endpoint failing", is Held's
// — and a reader of it would be a second consumer of a number that exists only to bound
// dispatch. No live run can therefore report what the level did over the network; what a
// run with one sequential caller can still say is DERIVED, not observed: with inFlight
// never exceeding 1 and the queue never non-empty, the rise condition is never satisfied
// and the level stays at 1 throughout.
type state struct {
	Failing
	failing bool
	level   int
	bound   int
	// received is how many submissions the owner has taken off its submit channel since
	// the pool began. The owner holds it like everything else it holds; it is read only
	// by a test that must know a caller's request has ARRIVED before it starts the next
	// caller, which a sleep could only guess at.
	received int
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
// embedding would go to an endpoint that has stopped serving can degrade to its term half
// AT ONCE, with the endpoint's own cause, instead of spending its whole ceiling to learn
// what the pool already knows. A caller with nothing better to do — an index build — does
// not ask, and waits, which against an endpoint that comes back is the right thing: its
// files are written when the endpoint returns.
//
// It is deliberately not a method on Client, Embedder or Ranker: those are the shapes a
// provider implements, and an endpoint's health is not a provider's business.
type Held interface {
	// Holding reports whether the role's pool has MEASURED that its endpoint stopped
	// serving: the last request it did not serve was sent again and was not served
	// again, and it has served nothing since. The second return is false when the
	// endpoint is answering, and the Failing value is then zero.
	//
	// Since 2026-09-10 this is a reading and not a gate. A true does not mean work is
	// stopped — the pool dispatches one request at a time in that state, which is the
	// probe it always dispatched — it means the endpoint's last two answers on one
	// request were both failures. A caller that has something better to do reads it and
	// does that thing; a caller that has not submits and waits, bounded.
	//
	// A caller's own answer and the pool's belief update are not atomic (open.md item
	// ET): a failed request is delivered from inside job.exec, and the worker's report
	// to the owner is sent afterwards, so a caller that reads Holding immediately after
	// its own failure can still see the belief as it was. DECIDED, 2026-09-12: the
	// window is accepted rather than closed. Closing it would have the worker report to
	// the owner BEFORE delivering the caller's outcome — a channel hop on every request,
	// paid so that a caller which asks Holding in the instant after its own failure
	// reads the updated belief instead of the stale one. Nothing in this tree does that
	// today; the window is real but unexploited, and the price is not argued by a caller
	// that does not exist.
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
//
// ceiling is that client's `request_timeout`, and it is the door's rather than the pool's
// because it is the CLIENT's configuration: two clients on one role may have been built
// from different configurations, and each caller is entitled to the ceiling its own client
// was built with. The bound on how many are in flight is shared; the bound on how long one
// caller waits is not.
type door struct {
	p       *pool
	retired chan struct{}
	reading func(error) (endpointReading, time.Duration)
	ceiling time.Duration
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
		built:    make(chan string),
		ask:      make(chan chan<- state),
		resize:   make(chan int),
		retire:   make(chan *door),
		closeReq: make(chan struct{}),
		done:     make(chan struct{}),
	}
	// pass: none, the request pool and its workers: each request is a caller's, holding nothing of the store
	go p.own(consumers)
	return p
}

// door opens a new door onto the pool, with the role's reading of an outcome and the
// client's own request ceiling.
func (p *pool) door(reading func(error) (endpointReading, time.Duration), ceiling time.Duration) *door {
	return &door{p: p, retired: make(chan struct{}), reading: reading, ceiling: ceiling}
}

// builtFor tells the owner that a client for this role has been built, and WHERE that
// client's requests go (endpointID: the wire and the address, which are the two things
// that decide who answers).
//
// # Constructing a client does not erase what the pool has measured
//
// It used to. `clientBuilt` cleared the failing state on every construction, on the
// argument that a rebuild is the one moment the address may have changed. The argument
// proves something narrower than what it was used for: what a rebuild MAY have changed is
// the address, so the address is what to look at. A hold is a measurement OF AN ENDPOINT,
// and it does not stop being true because a caller made another client against the same
// configuration.
//
// reports/2026-09-10-inside-the-pool.md §4.6 measured what the wide version cost:
// `livegate.ToolsUsable` (since removed) built a client of its own before every chat ladder
// row, and an instrument built a second, so the pool's belief about the endpoint was wiped by two
// unrelated constructions and every figure in that report was taken under a state
// something else had reset.
//
// So the ONE case that legitimately discards it is a rebuild that re-points the role at a
// DIFFERENT endpoint, where what was measured is about somewhere else — the reasoning
// internal/storage already applies to a stored derivation whose conditions moved
// (storedBuildConditions.firstDiff discards a vector store when the model, provider or
// bound changes). It is decidable from the resolved address rather than from the fact of
// construction, and endpointID is that decision. A rebuild at the same endpoint keeps the
// state and the level, because both are facts about that endpoint.
//
// There is no cadence to hand in any more, so this hands in nothing else. The duration
// this used to carry was `request_timeout`, and it is now the door's (see door.ceiling).
func (p *pool) builtFor(endpoint string) {
	select {
	case p.built <- endpoint:
	case <-p.done:
	}
}

// inspect asks the owner for its state. The reply channel is the asker's own and is
// buffered, so the owner's answer never blocks on a caller that went away between asking
// and reading.
func (p *pool) inspect() state {
	reply := make(chan state, 1)
	select {
	case p.ask <- (chan<- state)(reply):
	case <-p.done:
		return state{}
	}
	select {
	case st := <-reply:
		return st
	case <-p.done:
		return state{}
	}
}

// holding asks whether the endpoint has stopped serving.
func (p *pool) holding() (Failing, bool) {
	st := p.inspect()
	return st.Failing, st.failing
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
		// pass: none, a worker of the request pool
		go p.work()
	}
	var queue []*job
	admitted := 0 // the queue's admitted prefix: submitters returned, handles held
	shrink := 0   // workers still to be told to exit after a resize downward
	received := 0 // submissions taken off p.submit, answered to inspect()

	// The endpoint's state, owned here and nowhere else. failing is the condition of
	// progress/2026-09-07-the-dispatcher-retries.md §2.3, and it is a BELIEF the owner
	// holds rather than anything it computes: a worker establishes it (job.exec's one
	// retry is the "sent again" half) and reports it, and any worker reporting that the
	// endpoint served something clears it — which is the condition's "and it has served
	// nothing since".
	//
	// There is no count here, no window and no rate. failing is a bool, since is when it
	// became true, and cause is the endpoint's last answer. endpoint is WHERE the belief
	// is about, so that a client rebuilt against the same address keeps it (builtFor).
	failing := false
	var since time.Time
	var cause error
	endpoint := ""

	// inFlight is how many jobs this owner has handed to workers and not yet had a
	// report for. It is the owner's own count of its own dispatches, not a measurement.
	inFlight := 0

	// level is how many may be in flight AT ONCE, which is at most consumers and never
	// below one. It starts at one because nothing has yet been shown about the endpoint,
	// and the configured count is a ceiling rather than a statement that the endpoint
	// serves that many. See the file comment; the whole rule is in the served arm below.
	level := 1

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
		// THE LEVEL is what decides a dispatch, and a free worker is not. While
		// the level is at its floor this dispatches the head of the queue and
		// nothing else — one at a time, a real request a real caller asked for,
		// which is exactly the probe the hold used to dispatch and to whom its
		// answer goes.
		case len(queue) > 0 && inFlight < level:
			ready = p.ready
			item = queue[0]
			item.bound = consumers
		}
		select {
		case j := <-p.submit:
			received++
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
				// A caller that gave up while the endpoint was measured
				// not serving did not merely wait behind other work: it
				// waited behind an endpoint whose last two answers on one
				// request were failures, and it is entitled to that
				// measurement. So it is told that, and not that its
				// request was abandoned in a queue — the two are
				// classified differently and only one of them is a fact
				// about the backend (health.go).
				case failing:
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
			// Whether the LEVEL was the constraint is read before the place
			// this report frees is counted: every dispatchable place taken
			// (inFlight at the level) and work still queued is the one state in
			// which raising the level would let something out that the level
			// alone was holding back. Anything else — a level with room to
			// spare, or an empty queue — says nothing about whether the
			// endpoint would take more, and a rise on it would be a guess.
			constrained := inFlight >= level && len(queue) > 0
			inFlight--
			switch {
			case !r.measured:
				// The request established nothing about the endpoint. The
				// level does not move on it either: a caller that stopped
				// waiting is not evidence about a backend.
			case r.served:
				// "and it has served nothing since" — it has, so the state
				// clears. Recovery is exactly this, and the level's rise is
				// the whole of the resumption rule: one more, once one has
				// come back, up to what the operator allowed.
				failing = false
				cause = nil
				since = time.Time{}
				if constrained && level < consumers {
					level++
				}
			default:
				if !failing {
					failing = true
					since = time.Now()
				}
				cause = r.cause
				// Down when they are not being served, to a floor of one. A
				// pool that reached zero would serve nobody, and there is no
				// state in which stopping entirely is the right answer: the
				// endpoint is asked one request at a time, by the caller who
				// wanted it, and its answer is what decides the next.
				if level > 1 {
					level--
				}
			}
		case e := <-p.built:
			// A client for this role was built. See builtFor: what the pool has
			// measured survives a construction, and only a rebuild that
			// re-points the role at a different endpoint discards it.
			if e != endpoint {
				endpoint = e
				failing = false
				cause = nil
				since = time.Time{}
				level = 1
			}
		case reply := <-p.ask:
			st := state{level: level, bound: consumers, received: received}
			if failing {
				st.failing = true
				st.Failing = Failing{Since: since, Cause: cause}
			}
			reply <- st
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
						// pass: none, a worker of the request pool
						go p.work()
					}
					shrink = 0
				}
			case n < consumers:
				shrink += consumers - n
			}
			consumers = n
			// The level is bounded by the configured count, so a count
			// lowered below it lowers it. A count raised above it does NOT
			// raise it: the new ceiling is permission, and what the endpoint
			// sustains is still what it has shown.
			if level > consumers {
				level = consumers
			}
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
		rep, deliver := j.exec()
		// The report goes to the owner, which is the only goroutine entitled to
		// decide anything from it, BEFORE deliver tells the caller — never the
		// other order. p.served is unbuffered and the owner's case for it (own,
		// above) makes no further channel call until it has finished reading the
		// report, so a caller deliver wakes cannot reach the owner (p.ask) ahead of
		// the state this same report moved. The done arm is the shutdown case: the
		// owner has returned, so there is nobody left to tell, and deliver still
		// runs because the caller is owed its outcome regardless.
		select {
		case p.served <- rep:
		case <-p.done:
		}
		deliver()
	}
}

// close shuts the pool down: every queued job resolves to errPoolClosed, no further
// submission is accepted, and the workers exit after the job each is holding, if any. It
// returns once the owner has done that. It does NOT wait for in-flight requests: each is
// bounded by its own caller's context and the role's request ceiling. Calling it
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
//
// caller, ceiling and bound are what make the ceiling readable: bound is the caller's
// context under the ceiling (the context every wait in this file watches), caller is the
// caller's own, and holding both is what lets why() say WHICH of the two ended a wait —
// the observation ceilingError was written for, taken here now for all three roles
// instead of separately in two of them.
type handle[T any] struct {
	p       *pool
	job     *job
	caller  context.Context
	bound   context.Context
	ceiling time.Duration
	release context.CancelFunc
	out     outcome[T]
	done    chan struct{}
	started chan struct{}
}

// deliver writes the outcome once and releases the ceiling's context with it. Every path
// that resolves a handle goes through here, so the derived context outlives no outcome.
func (h *handle[T]) deliver(o outcome[T]) {
	h.out = o
	if h.release != nil {
		h.release()
	}
	close(h.done)
}

func (h *handle[T]) Done() <-chan struct{}    { return h.done }
func (h *handle[T]) Started() <-chan struct{} { return h.started }

// why names the bound that ended a wait or a request: the role's ceiling when that is what
// fired, and the error unchanged when it was the caller's own deadline or anything else.
//
// It is ceilingError, called from the one place that holds both contexts. Until 2026-09-10
// the embedding and ranking roles called it and the chat role did not, so an identical
// expiry read as endpointNotServing for two roles and endpointUnserved for the third —
// which meant chat retried a ceiling expiry and paid a second full ceiling for it, and the
// other two did not. One rule now, and it is here.
func (h *handle[T]) why(err error) error {
	if h.caller == nil || h.ceiling <= 0 {
		return err
	}
	return ceilingError(h.caller, h.ceiling, err)
}

// ended is the bound's own error, preferring the caller's when the caller is what stopped.
func (h *handle[T]) ended(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.bound != nil {
		return h.bound.Err()
	}
	return context.Canceled
}

// bounded is the job's bound, as a channel to select on; nil — never ready — for a handle
// that was resolved without a submission (Resolved).
func (h *handle[T]) bounded() <-chan struct{} {
	if h.bound == nil {
		return nil
	}
	return h.bound.Done()
}

// submit hands fn to the pool on behalf of ctx, through door d, and returns the handle
// its outcome will arrive on. It returns once the job is within the queue's depth; while
// the depth is full it waits, in the pool, in arrival order. A caller whose context ends
// while it waits, or whose door is retired, gets a handle already resolved to that error
// and nothing reaches the endpoint.
//
// **The role's ceiling is applied here and nowhere else**, to everything that follows: the
// wait at the door, the wait in the queue, the request, the wait the endpoint stated, and
// the retry. See the file comment for why it moved; the short of it is that the operator's
// number is about what a request costs a CALLER, and a caller's cost is the wait.
func submit[T any](d *door, ctx context.Context, fn func(context.Context) (T, error)) *handle[T] {
	p := d.p
	bound, release := requestBound(ctx, d.ceiling)
	h := &handle[T]{
		p: p, caller: ctx, bound: bound, ceiling: d.ceiling, release: release,
		done: make(chan struct{}), started: make(chan struct{}),
	}
	j := &job{ctx: bound, retired: d.retired, admitted: make(chan struct{})}
	h.job = j
	j.exec = func() (report, func()) {
		// Dispatched, but the caller has gone or the ceiling is spent: the request
		// is not sent. The owner makes the same decision on a withdraw or a retire;
		// this is kept because dispatch and either of those can be ready in the same
		// instant and the owner chooses one.
		if err := bound.Err(); err != nil {
			return report{}, func() { h.deliver(outcome[T]{err: p.abandonedQueued(j.bound, h.why(err))}) }
		}
		select {
		case <-d.retired:
			return report{}, func() { h.deliver(outcome[T]{err: p.closed(errClientClosed)}) }
		default:
		}
		close(h.started)
		v, err := fn(bound)
		err = h.why(err)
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
			// It costs the caller nothing beyond what it was promised: both
			// attempts are inside the one ceiling, so an operator's 1m30s is a
			// caller's 1m30s. Until 2026-09-10 the ceiling was armed afresh inside
			// each attempt and a retried request took it twice.
			//
			// The slot is HELD across it rather than re-queued: a retry that went
			// back into the queue has already paid its turn and would pay it again
			// under load, with the caller's ceiling ticking. A wait the endpoint
			// STATED is spent here too, because an endpoint that says "not for
			// another n seconds" would not serve a different request in that
			// interval either — and at a level of one that means the pool sends
			// nothing for that interval, which is the endpoint's instruction and
			// not a duration this process chose.
			if !sleepUntil(bound, stated) {
				return report{}, func() { h.deliver(outcome[T]{v: v, err: err}) }
			}
			v, err = fn(bound)
			err = h.why(err)
			read, _ = d.read(ctx, err)
			if read == endpointUnserved {
				read = endpointNotServing
			}
		}
		deliver := func() { h.deliver(outcome[T]{v: v, err: err}) }
		switch read {
		case endpointServed:
			return report{measured: true, served: true}, deliver
		case endpointNotServing:
			return report{measured: true, cause: err}, deliver
		}
		return report{}, deliver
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
	case <-bound.Done():
		j.fail(p.abandonedBeforeQueued(h.why(bound.Err())))
		return h
	}
	select {
	case <-j.admitted:
	case <-bound.Done():
		h.withdraw(h.why(bound.Err()))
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

// Resolve waits for the outcome, or for the caller's own context, or for the ceiling the
// role was configured with, whichever is first. When the wait ends without an outcome, the
// error says WHICH bound ended it — the caller's deadline or `request_timeout` — and
// whether the request was still queued or had been sent: those are different intervals
// under different bounds, and a message that does not say which cannot be read. A request
// still queued is withdrawn, so a handle that was given up on does not go on to occupy a
// slot.
//
// A request that had been sent is running on the same bound, so the provider aborts it
// when that ends and the worker's slot frees itself; nothing here has to reclaim it.
func (h *handle[T]) Resolve(ctx context.Context) (T, error) {
	select {
	case <-h.done:
		return h.out.v, h.out.err
	case <-ctx.Done():
	case <-h.bounded():
	}
	// The wait ended. An outcome may have landed in the same instant; it is the
	// better answer, so it is preferred over composing one.
	select {
	case <-h.done:
		return h.out.v, h.out.err
	default:
	}
	var zero T
	cause := h.why(h.ended(ctx))
	select {
	case <-h.started:
		// The request had left. If what ended this wait is the job's OWN bound —
		// the caller's context under the role's ceiling — then the request is
		// running on that same bound, so the provider is already returning and the
		// job's own outcome is the better answer: it names what the endpoint did,
		// where a composed one could only say the wait ended. Waiting for it is
		// bounded by the thing that has already fired.
		//
		// The other case is a caller that gave up on a request whose bound is still
		// alive — a Resolve with a shorter deadline of its own — and there the job
		// may run for a long time yet, so the composed answer is the only one.
		if h.bound != nil && h.bound.Err() != nil {
			<-h.done
			return h.out.v, h.out.err
		}
		return zero, h.p.abandonedInFlight(cause)
	default:
	}
	h.withdraw(cause)
	select {
	case <-h.done:
		return h.out.v, h.out.err
	default:
		return zero, h.p.abandonedInFlight(cause)
	}
}

// read takes the role's reading of one attempt's outcome, with one thing decided here
// that the role's predicate cannot see: WHOSE deadline ended the attempt.
//
// A context.DeadlineExceeded is the same error whether the caller's own deadline fired or
// the request ceiling did — the observation ceilingError was written for — and only this
// side holds the caller's context. If the CALLER's context is over, the attempt measured
// nothing about the endpoint: the caller stopped waiting, and what an endpoint does with a
// request its caller abandoned is not evidence that it has stopped serving. The ceiling
// running out is the other case, and it IS a measurement — the endpoint took the request
// and did not finish it in the time the operator gave it — which is why the ctx this is
// given is the caller's own and not the job's bound.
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
//
// This is the ONE duration in the pool that Shoka did not choose, which is why it is the
// one that survived 2026-09-10's rebuild: the endpoint named it in a Retry-After.
//
// DERIVED, by the endpoint. There is no number in this file to argue: d is the wait the
// server stated, and the 2026-09-11 directive that classified every wait in this tree says
// explicitly that an endpoint's own stated wait stays what it is. A ceiling written here
// instead would be Shoka overriding a server that said how long it needed.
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

// abandonedQueued names the interval the wait ended in: the wait for a place, before
// anything was sent. bound is the number of consumers, so the reader also knows how many
// were ahead of it at most.
//
// Since 2026-09-10 the ceiling covers this interval, so the text no longer says "by its
// caller": the caller's own deadline is one of two bounds that can end this wait and the
// role's `request_timeout` is the other, and which it was is what the CAUSE says
// (ceilingError names the ceiling when the ceiling fired). It used to be true that the
// ceiling did not cover the queue, and that was the defect.
func (p *pool) abandonedQueued(bound int, cause error) error {
	return &unsent{
		text:  fmt.Sprintf("%s abandoned while queued, before it was sent (%d in flight is the bound)", p.subject, bound),
		cause: cause,
	}
}

// abandonedAtTheDoor is the same for a wait that ended while the request was beyond the
// queue's depth: it says how many requests were ahead of it.
func (p *pool) abandonedAtTheDoor(bound, ahead int, cause error) error {
	return &unsent{
		text: fmt.Sprintf("%s abandoned while waiting at the door, before it was queued (%d in flight is the bound; %d ahead of it)",
			p.subject, bound, ahead),
		cause: cause,
	}
}

// abandonedBeforeQueued is the narrowest case: the wait ended before the owner had even
// received the job. It is the same interval as far as a caller is concerned — queued, not
// sent — so it says so in the same words, with no bound to name.
func (p *pool) abandonedBeforeQueued(cause error) error {
	return &unsent{text: p.subject + " abandoned while queued, before it was sent (before the pool had received it)", cause: cause}
}

// abandonedInFlight is NOT an unsent: the request had left, and what the endpoint does
// with an abandoned request is a fact about the endpoint.
func (p *pool) abandonedInFlight(cause error) error {
	return fmt.Errorf("%s abandoned while in flight: %w", p.subject, cause)
}

// held is a request the pool had not sent while the endpoint was measured not serving,
// whose caller then stopped waiting for it.
//
// It is its own type, and it is deliberately not an unsent, because the two say opposite
// things about the evidence. An unsent measured nothing — a queue that was merely full, a
// client retired by a reload — and classifies as HealthCancelled. This one is the
// opposite: something WAS measured, by the request whose two attempts both failed, and the
// reason this caller's request had not left is that measurement. So it classifies as
// HealthUnreachable carrying that cause, is a backend verdict, and reaches the status card
// (progress/2026-09-07-the-dispatcher-retries.md §2.4). The caller is entitled to the
// measurement; it is why its request was behind one.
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

// heldBack names a request that was still waiting when its caller gave up, behind an
// endpoint the pool had measured not serving.
func (p *pool) heldBack(since time.Time, probe, cause error) error {
	return &held{subject: p.subject, since: since, probe: probe, cause: cause}
}
