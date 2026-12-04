package uiws

import "sync"

// Hub is the set of live /ws/ui connections a web backend fans server-push frames
// out to: the shared client registry + broadcast primitive that GitCote and
// Rohrpost each re-implemented as a map[*Client]struct{} + sync.RWMutex + a
// Broadcast loop (and that a third caller, Rohrpost's future authenticated build,
// would copy again). The registry, the lifecycle (Add on connect, Remove on
// disconnect), and both broadcast forms live here once.
//
// Scoping is the DEFAULT, by construction. BroadcastToAuthorized delivers a frame
// only to connections whose session scope may read the target namespace
// (Client.CanRead) — the SAME authz.Authorize check a request-time read gate
// applies, so an unsolicited push can never reach a connection a matching pull
// request would refuse. This is the primary API on purpose: GitCote's
// PR_STATE_CHANGED shipped as an unscoped Broadcast and leaked cross-namespace PR
// metadata to every connected browser before it was retrofitted with exactly this
// CanRead filter (2026-07-20 scope-pr-state-broadcast-authorization). Baking the
// scoped path in as the obvious one stops the next caller from rediscovering that
// bug. Unscoped Broadcast remains for the genuinely-global frame that has NO
// namespace to authorize against (e.g. a server-wide integrity alert) — reach for
// it only when there is deliberately nothing to scope on.
//
// A Hub is safe for concurrent use: its lock covers the set of clients and nothing
// else. A broadcast sends, with the lock released, to the clients that were in the
// set when it looked. Each per-client send goes through Client.SendResponse, which
// serializes writes under the client's own write mutex, so a broadcast never races
// a request reply on the same connection, and which ends a connection that does not
// take a frame (Client, sendWait).
type Hub struct {
	// lock-scope: store, held by TestHub_AClientJoinsWhileAnotherHasStoppedReading
	mu      sync.RWMutex
	clients map[*Client]struct{}
}

// NewHub returns an empty Hub ready to accept connections.
func NewHub() *Hub {
	return &Hub{clients: make(map[*Client]struct{})}
}

// Add registers a connected client so it receives subsequent broadcasts. Call it
// immediately after NewClient, and pair it with a deferred Remove for the
// connection's lifetime.
func (h *Hub) Add(c *Client) {
	h.mu.Lock()
	h.clients[c] = struct{}{}
	h.mu.Unlock()
}

// Remove deregisters a client on disconnect. It is a no-op for a client that was
// never added, so a deferred Remove is always safe.
func (h *Hub) Remove(c *Client) {
	h.mu.Lock()
	delete(h.clients, c)
	h.mu.Unlock()
}

// BroadcastToAuthorized sends one {type,payload} frame to every connected client
// whose scope may read ns (Client.CanRead). This is the default broadcast for any
// namespace-bound event: a server push must not reach a connection that a matching
// read request would be refused, so a low-scope session never observes another
// namespace's activity. Marshalling is per-client (SendResponse) so one client's
// failure does not stop delivery to the rest.
func (h *Hub) BroadcastToAuthorized(ns string, msgType MessageType, payload interface{}) {
	for _, c := range h.connected() {
		if !c.CanRead(ns) {
			continue
		}
		c.SendResponse(msgType, payload)
	}
}

// Broadcast sends one {type,payload} frame to EVERY connected client, unscoped.
// It is the exceptional path: use it only for a genuinely global frame with no
// namespace to authorize against (e.g. a server-wide alert). For anything
// namespace-bound use BroadcastToAuthorized, or a low-scope connection could
// observe activity in a namespace it cannot read.
func (h *Hub) Broadcast(msgType MessageType, payload interface{}) {
	for _, c := range h.connected() {
		c.SendResponse(msgType, payload)
	}
}

// connected is the set of clients as it is now.
func (h *Hub) connected() []*Client {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]*Client, 0, len(h.clients))
	for c := range h.clients {
		out = append(out, c)
	}
	return out
}

// Len reports the number of currently-registered clients (observability / tests).
func (h *Hub) Len() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.clients)
}
