package llm

import (
	"context"
	"time"
)

// The chat role's surface over the pool (pool.go): what NewClient returns. The chat role has
// one consumer left, the writer of a chat-wire ranking judge, and its requests are bounded
// by the pool like every other role's (progress/2026-09-07-one-request-pool.md §3.1).

// DefaultChatInFlight is how many chat requests this process has at the chat endpoint at
// once when the configuration does not say. The setting is `librarian.in_flight`
// (internal/config), resolved by the configuration owner (internal/libconfig) into
// LLMConfig.InFlight, which NewClient reads; an absent, zero or negative value resolves
// to this.
//
// Two, argued from what a chat endpoint is and not measured — and since 2026-09-10 it is
// what an operator ALLOWS rather than what the pool runs at. The pool starts at one and
// rises within this number only when the endpoint has served a request that the level
// itself was holding work back from (pool.go). That is what settles the tension the two
// sentences below used to carry: the concession — "a one-slot server queues the second
// request itself, at the cost of request_timeout ticking while it waits" — was the stronger
// half, and a queue Shoka owns is visible, ordered and withdrawable where the server's is
// none of those. Lowering the default to one would have answered it by giving up the
// ability to use a server with parallel slots without configuration; the level answers it
// without giving up anything, so the default stands as a ceiling.
//
// Two is the smallest count at which a SECOND search's judge write is at the endpoint beside
// a running one. At one the pool serialises searches behind whichever write is running; at
// three and above the number is a claim about the endpoint's slots that this package has no
// basis for. A one-slot server queues the second request itself, at the cost of
// request_timeout ticking while it waits, which is the price the embedding role already
// pays. The operator has the basis, and the key.
const DefaultChatInFlight = 2

// chatPool is the chat role's pool: one per process, as wide as the last client NewClient
// built asked for.
var chatPool = newPool("chat request", DefaultChatInFlight)

// pooledClient is what NewClient returns: the provider's client behind a door onto the
// chat pool. CreateMessage is submit-then-resolve; nothing else is exported, and the
// inner client is reached by the pool's workers alone.
//
// The unit of work is ONE round trip, not a whole conversation: a caller that runs tools
// between round trips (the agent trial's loop) would hold the endpoint idle with a slot held
// across them. Each round trip is submitted and resolved on its own, so a call occupies a
// slot only while a request is out.
type pooledClient struct {
	inner Client
	door  *door
}

// pooled puts a provider client behind a door onto the chat pool, with that client's own
// request ceiling.
func pooled(inner Client, ceiling time.Duration) Client {
	return &pooledClient{inner: inner, door: chatPool.door(serviceOf, ceiling)}
}

func (c *pooledClient) CreateMessage(ctx context.Context, params CreateMessageParams) (Message, error) {
	h := submit(c.door, ctx, func(ctx context.Context) (Message, error) {
		return c.inner.CreateMessage(ctx, params)
	})
	return h.Resolve(ctx)
}

// Holding implements Held: whether the chat endpoint has been measured to have stopped
// serving. A caller that asks before submitting can answer now instead of spending a
// ceiling to learn what the pool already measured.
func (c *pooledClient) Holding() (Failing, bool) { return c.door.holding() }

// Close retires this client's door: a step still queued through it fails without being
// sent, nothing more is accepted through it, and what was in flight finishes. It is the
// io.Closer the configuration owner calls when a reload replaces the client. The pool and
// every other client are unaffected.
func (c *pooledClient) Close() error {
	c.door.close()
	return nil
}
