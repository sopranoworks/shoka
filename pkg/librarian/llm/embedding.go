package llm

import (
	"context"

	"github.com/sopranoworks/shoka/pkg/vector"
)

// The embedding role's surface over the pool (pool.go): what NewEmbedder returns, and
// the handle a caller with several requests holds. Nothing here decides concurrency;
// the pool does, and this file is what makes an embedding request a job on it.

// DefaultEmbedInFlight is how many embedding requests this process has at the embedding
// endpoint at once when the configuration does not say. The setting is
// `librarian.embedding.in_flight` (internal/config), resolved by the librarian's
// configuration owner (internal/libconfig) into LLMConfig.InFlight, which NewEmbedder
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
// around the pool. And since 2026-09-07 the pool is the PROCESS's, not the embedder's:
// every embedder NewEmbedder builds — the embedding role's, the health probe's, a bench's —
// is a door onto the one embedding pool, so a reload that builds a new embedder while the
// old one's requests are still in flight does not double what is at the endpoint.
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
// Two is argued, not measured — and since 2026-09-10 it is what an operator ALLOWS rather
// than what the pool runs at. The pool starts at one and rises within this number only when
// the endpoint has served a request the level itself was holding work back from (pool.go),
// so the "always at two against a one-slot runner" case the argument below never addressed
// no longer arises. The default therefore stands as a ceiling and the argument is kept.
//
// It is the smallest number at which the endpoint is never
// left idle between two of our requests — while one is being answered the next is already
// there, so the endpoint's own throughput is the only limit — and the smallest at which a
// second caller's one request (a question) can be at the endpoint beside a build's. One
// would serialise everything behind whatever is in flight; anything above two is a claim
// about the endpoint's capacity that this package has no basis for, and that
// `manifest/never.md` forbids writing from a measurement. The operator has the basis,
// and the key.
const DefaultEmbedInFlight = 2

// embedPool is the embedding role's pool: one per process, as wide as the last embedder
// NewEmbedder built asked for.
var embedPool = newPool("embedding request", DefaultEmbedInFlight)

// Pending is the handle Dispatcher.Submit returns: a request the pool has taken and the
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
// Submit returns once the pool has QUEUED the request; it does not wait for a consumer to
// answer it. But it does not return before the queue has room, either. The queue holds
// one request per consumer in flight and as many waiting as there are consumers, and a
// Submit that arrives when all of those places are taken WAITS — in the pool, in arrival
// order — until a consumer frees. That is the whole of the back-pressure, and it is the
// pool's rather than the caller's because what a caller would do with a refusal is wait:
// the index build's only other work is to chunk the next file, microseconds against a
// request of seconds, and a question has nothing else to do at all. A caller that waits
// holds its own request, so the pool's memory is bounded by its depth whatever a caller's
// backlog, callers are admitted in the order they arrived, and a caller that gives up
// while waiting is dropped by its own context before anything was sent.
//
// A caller never learns how many consumers there are. It submits as fast as the pool
// admits and resolves in whatever order suits its write; how many requests are at the
// endpoint at once is the pool's alone.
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
	// pass: none, waits for one batch of one caller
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

// queuedEmbedder is what NewEmbedder returns: the provider's embedder behind a door onto
// the embedding pool. Embed and EmbedBatch are submit-then-resolve, Submit is submit
// alone; nothing else is exported, and the inner embedder is reached by the pool's
// workers alone.
type queuedEmbedder struct {
	inner Embedder
	door  *door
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

// queued puts a provider embedder behind door d. The interface assertion is the
// embedding role's own: whether the provider takes an array is a fact about embedding
// endpoints, and the pool never learns it.
func queued(inner Embedder, d *door) Embedder {
	base := queuedEmbedder{inner: inner, door: d}
	if b, ok := inner.(BatchEmbedder); ok {
		return &queuedBatchEmbedder{queuedEmbedder: base, batch: b}
	}
	return &base
}

// Holding implements Held: whether the embedding endpoint has been measured to have
// stopped serving. This is the role the question is asked of most — a search whose query
// embedding would wait behind that measurement has its term half to fall back on, and can
// degrade at once with the endpoint's own cause instead of spending a ceiling for it.
func (e *queuedEmbedder) Holding() (Failing, bool) { return e.door.holding() }

func (e *queuedEmbedder) Embed(ctx context.Context, text string) (*vector.EvaluationVector, error) {
	h := submit(e.door, ctx, func(ctx context.Context) (*vector.EvaluationVector, error) {
		return e.inner.Embed(ctx, text)
	})
	return h.Resolve(ctx)
}

// Submit over a provider without the array input is one request per text, each waiting
// its own turn in the pool — what EmbedBatch's fallback sends, handed in rather than
// waited for.
func (e *queuedEmbedder) Submit(ctx context.Context, texts []string) Pending {
	if len(texts) == 0 {
		return Resolved(nil, nil)
	}
	members := make([]*handle[*vector.EvaluationVector], 0, len(texts))
	for _, text := range texts {
		members = append(members, submit(e.door, ctx, func(ctx context.Context) (*vector.EvaluationVector, error) {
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
	return submit(e.door, ctx, func(ctx context.Context) ([]*vector.EvaluationVector, error) {
		return e.batch.EmbedBatch(ctx, texts)
	})
}

// StatedInputCapacity forwards to the provider embedder's own reading of its endpoint's
// metadata. A provider that offers none reports InputSourceNone, which is a statement
// about the endpoint and not a failure. It is a metadata read, not an inference, so it
// does not go through the pool.
func (e *queuedEmbedder) StatedInputCapacity(ctx context.Context) InputCapacity {
	if s, ok := e.inner.(inputCapacityStater); ok {
		return s.statedInputCapacity(ctx)
	}
	return InputCapacity{Source: InputSourceNone}
}

// ProbeInputCapacity sends the probe THROUGH THE POOL — e.Embed, not e.inner.Embed.
//
// A probe is a request to the endpoint and there is no reason for it to be the one request
// that walks past the door: it holds a slot like every other, so a probe issued while a
// sweep is running does not add to what is in flight. That it costs a turn at construction
// is the correct price, and the turn is bounded: the embedder being replaced is retired
// before the new one probes (internal/libconfig, installEmbedding), so what is ahead of
// the probe is at most one request per slot — the retired embedder's queued requests are
// failed, not sent.
func (e *queuedEmbedder) ProbeInputCapacity(ctx context.Context, probeBytes int) InputCapacity {
	return probeInputCapacity(ctx, e, probeBytes)
}

// Close retires this embedder's door: whatever it had queued fails without being sent,
// nothing more is accepted through it, and what was in flight finishes. It is the
// io.Closer an owner of the embedder calls when replacing or discarding it. The pool and
// every other embedder are unaffected; an embedder that is never closed leaks nothing,
// since a door is a value and not a goroutine.
func (e *queuedEmbedder) Close() error {
	e.door.close()
	return nil
}
