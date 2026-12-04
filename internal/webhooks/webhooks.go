// Package webhooks delivers best-effort, asynchronous HTTP notifications when
// Shoka writes occur. Delivery never blocks or fails the originating operation.
package webhooks

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"
)

// Config describes one webhook subscription.
type Config struct {
	Name   string
	URL    string
	Events []string
	Secret string
}

// Event is the JSON payload POSTed to subscribed webhooks.
//
// # OldNamespace / OldProject, and what their absence means
//
// Three of the events this carries are RELOCATIONS — project_moved, project_renamed and
// namespace_renamed — and for those, Namespace/Project name where the thing is NOW. Where
// it was before is the one question such an event exists to answer, and without these
// fields the delivered body could not: a subscriber saw a project appear at a new address
// and had no way to learn which project it had been.
//
// Absent means the event carries no origin, and that is the whole of it. Five of the eight
// events are not relocations and never set them, so their bodies are unchanged. The sixth
// case is namespace_renamed, which relocates a NAMESPACE: it sets OldNamespace and leaves
// OldProject absent, because no project changed name and naming one would be an origin
// nothing moved from.
//
// Both are omitempty, so this is an added field under the contract's stability rules
// (docs/contracts/mcp-v1.md#clause-stability) — non-breaking — and nothing is renamed. A body that
// gains a field signs to a different HMAC than the same event would have signed to before,
// which is correct: the signature covers the exact bytes delivered (§ 6's recipe), so a
// verifier that recomputes over what it received is unaffected, and one that had cached a
// signature for a body it no longer receives was never doing verification.
type Event struct {
	Event        string    `json:"event"`
	Namespace    string    `json:"namespace"`
	Project      string    `json:"project"`
	Path         string    `json:"path,omitempty"`
	CommitHash   string    `json:"commit_hash,omitempty"`
	Timestamp    time.Time `json:"timestamp"`
	OldNamespace string    `json:"old_namespace,omitempty"`
	OldProject   string    `json:"old_project,omitempty"`
}

type hook struct {
	name   string
	url    string
	events map[string]bool
	secret string
}

// Notifier fans out events to configured webhooks.
type Notifier struct {
	hooks  []hook
	client *http.Client
	wg     sync.WaitGroup
	logger *slog.Logger
}

// New builds a Notifier from the given subscriptions.
func New(configs []Config) *Notifier {
	hooks := make([]hook, 0, len(configs))
	for _, c := range configs {
		ev := make(map[string]bool, len(c.Events))
		for _, e := range c.Events {
			ev[e] = true
		}
		hooks = append(hooks, hook{name: c.Name, url: c.URL, events: ev, secret: c.Secret})
	}
	return &Notifier{hooks: hooks, client: &http.Client{Timeout: 10 * time.Second}}
}

// SetLogger attaches a structured logger. A nil logger (default) discards output.
func (n *Notifier) SetLogger(l *slog.Logger) { n.logger = l }

func (n *Notifier) log() *slog.Logger {
	if n.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return n.logger
}

// Emit asynchronously delivers ev to every hook subscribed to ev.Event. It
// returns immediately; delivery failures are logged, never propagated.
func (n *Notifier) Emit(ev Event) {
	if len(n.hooks) == 0 {
		return
	}
	body, err := json.Marshal(ev)
	if err != nil {
		n.log().Error("webhook: failed to marshal event", "error", err)
		return
	}
	for _, h := range n.hooks {
		if !h.events[ev.Event] {
			continue
		}
		n.wg.Add(1)
		// pass: none, one delivery of one event to one hook, holding nothing
		go func(h hook) {
			defer n.wg.Done()
			n.deliver(h, body)
		}(h)
	}
}

// Wait blocks until all in-flight deliveries finish (for tests and graceful
// shutdown).
//
// waits: own, the deliveries this notifier started.
func (n *Notifier) Wait() {
	n.wg.Wait()
}

// waits: own, the pause between the attempts of its own delivery.
func (n *Notifier) deliver(h hook, body []byte) {
	const attempts = 2
	backoff := 200 * time.Millisecond
	for attempt := 1; attempt <= attempts; attempt++ {
		req, err := http.NewRequest(http.MethodPost, h.url, bytes.NewReader(body))
		if err != nil {
			n.log().Error("webhook build request failed", "webhook", h.name, "error", err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		if h.secret != "" {
			mac := hmac.New(sha256.New, []byte(h.secret))
			mac.Write(body)
			req.Header.Set("X-Shoka-Signature", hex.EncodeToString(mac.Sum(nil)))
		}

		resp, err := n.client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 400 {
				n.log().Info("webhook delivered", "webhook", h.name, "status", resp.StatusCode, "attempt", attempt)
				return
			}
			n.log().Warn("webhook delivery failed", "webhook", h.name, "status", resp.StatusCode, "attempt", attempt, "max_attempts", attempts)
		} else {
			n.log().Warn("webhook delivery error", "webhook", h.name, "error", err, "attempt", attempt, "max_attempts", attempts)
		}

		if attempt < attempts {
			// DERIVED. The first wait is 200ms and it doubles, and both ends come from the
			// same place: the delivery whose failure is being retried is bounded by this
			// notifier's own http.Client.Timeout of 10s (see New). A first retry sooner
			// than a fiftieth of that would re-ask an endpoint that has had no time to
			// recover from whatever refused it; doubling means the whole retry sequence
			// stays inside the same order of magnitude as one attempt's own ceiling rather
			// than becoming a second, longer wait behind it.
			time.Sleep(backoff)
			backoff *= 2
		}
	}
}
