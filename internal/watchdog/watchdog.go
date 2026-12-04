// Package watchdog is how the server says so when something outlives the bound it is
// supposed to stay inside: a tool call that has been in flight, a write transaction on an
// index, or a file lock, held longer than the request timeout the server applies to a call.
//
// It exists because of 2026-11-23: a write that had committed never answered, later writes
// neither answered nor landed, and nothing in the server's log said why. The reason was
// found only because the operator sent SIGQUIT and read the stacks. The watchdog writes
// that evidence itself, once per holder, at WARN: who holds what and since when, every tool
// call in flight, and the stacks of every goroutine. The process keeps running; nothing is
// cancelled or released.
package watchdog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"runtime/pprof"
	"sort"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sopranoworks/shoka/pkg/reqtrace"
)

// Holder is something that holds a resource and has since a time.
type Holder struct {
	Kind    string // "tool_call", "index_write", "file_lock"
	Project string // "namespace/project" when known
	Detail  string // the tool, the operation, the path
	Request string // the request id, for a tool call
	Session string // the MCP session id, or the lock's session
	Since   time.Time
}

func (h Holder) key() string {
	return fmt.Sprintf("%s|%s|%s|%s|%d", h.Kind, h.Project, h.Detail, h.Request, h.Since.UnixNano())
}

// Source lists the holders of one kind of resource right now.
type Source func() []Holder

// Registry tracks the tool calls in flight.
type Registry struct {
	// lock-scope: store, memory
	mu    sync.Mutex
	next  uint64
	calls map[uint64]Holder
}

func NewRegistry() *Registry { return &Registry{calls: map[uint64]Holder{}} }

// Begin records a tool call as in flight and returns the function that records its end.
func (r *Registry) Begin(h Holder) func() {
	if h.Since.IsZero() {
		h.Since = time.Now()
	}
	h.Kind = "tool_call"
	r.mu.Lock()
	r.next++
	id := r.next
	r.calls[id] = h
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.calls, id)
		r.mu.Unlock()
	}
}

// InFlight lists the tool calls in flight, oldest first.
func (r *Registry) InFlight() []Holder {
	r.mu.Lock()
	out := make([]Holder, 0, len(r.calls))
	for _, h := range r.calls {
		out = append(out, h)
	}
	r.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Since.Before(out[j].Since) })
	return out
}

// Source adapts the registry's in-flight calls as a Source.
func (r *Registry) Source() Source { return r.InFlight }

// Middleware records every tools/call the MCP server dispatches as in flight for as long
// as its handler runs. Install it so that it wraps the dispatch (the SDK runs the last
// registered receiving middleware first). Other methods are not tracked: only a tool call
// carries a write, and the transport's own streams are meant to be long.
func Middleware(r *Registry) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			if method != "tools/call" || r == nil {
				return next(ctx, method, req)
			}
			h := Holder{Request: reqtrace.ID(ctx)}
			if s := req.GetSession(); s != nil {
				h.Session = s.ID()
			}
			if p, ok := req.GetParams().(*mcp.CallToolParamsRaw); ok && p != nil {
				h.Detail = p.Name
				var a struct {
					Namespace string `json:"namespace"`
					Project   string `json:"project_name"`
				}
				if json.Unmarshal(p.Arguments, &a) == nil && (a.Namespace != "" || a.Project != "") {
					h.Project = a.Namespace + "/" + a.Project
				}
			}
			end := r.Begin(h)
			defer end()
			return next(ctx, method, req)
		}
	}
}

// Config configures Run.
type Config struct {
	// Bound is how long a holder may hold before it is reported. The server passes the
	// request timeout it applies to a call (librarian.request_timeout); the watchdog has no
	// number of its own, and looks every Bound, so a holder is reported between Bound and
	// twice Bound after it took what it holds.
	Bound   time.Duration
	Logger  *slog.Logger
	Calls   *Registry
	Sources []Source
	Now     func() time.Time // tests; time.Now when nil
}

// Run checks until ctx is done. A non-positive Bound disables it.
func Run(ctx context.Context, c Config) {
	if c.Bound <= 0 || c.Logger == nil {
		return
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	reported := map[string]struct{}{}
	// CONFIGURED: the tick is the Bound itself, which the server takes from
	// librarian.request_timeout (default argued at config.defaultLibrarianRequestTimeout).
	t := time.NewTicker(c.Bound)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			Check(c, reported)
		}
	}
}

// Check is one pass of Run: it reports each holder past the bound that it has not reported
// before, and forgets the ones that have let go. Exported for the tests, which call it
// without waiting a Bound.
func Check(c Config, reported map[string]struct{}) {
	if c.Now == nil {
		c.Now = time.Now
	}
	now := c.Now()
	var all []Holder
	if c.Calls != nil {
		all = append(all, c.Calls.InFlight()...)
	}
	for _, src := range c.Sources {
		all = append(all, src()...)
	}
	live := make(map[string]struct{}, len(all))
	var overdue []Holder
	for _, h := range all {
		k := h.key()
		live[k] = struct{}{}
		if now.Sub(h.Since) > c.Bound {
			if _, done := reported[k]; !done {
				overdue = append(overdue, h)
				reported[k] = struct{}{}
			}
		}
	}
	for k := range reported {
		if _, still := live[k]; !still {
			delete(reported, k)
		}
	}
	if len(overdue) == 0 {
		return
	}
	var stacks bytes.Buffer
	_ = pprof.Lookup("goroutine").WriteTo(&stacks, 2)
	var inflight []Holder
	if c.Calls != nil {
		inflight = c.Calls.InFlight()
	}
	for _, h := range overdue {
		c.Logger.Warn("held longer than the request timeout",
			"kind", h.Kind, "project", h.Project, "holder", h.Detail,
			"request_id", h.Request, "session_id", h.Session,
			"started", h.Since.UTC().Format(time.RFC3339Nano),
			"held_for", now.Sub(h.Since).Round(time.Millisecond).String(),
			"bound", c.Bound.String(),
			"in_flight", describe(inflight, now),
			"goroutines", stacks.String())
	}
}

func describe(hs []Holder, now time.Time) []string {
	out := make([]string, 0, len(hs))
	for _, h := range hs {
		out = append(out, fmt.Sprintf("tool=%s project=%s request_id=%s session_id=%s started=%s for=%s",
			h.Detail, h.Project, h.Request, h.Session, h.Since.UTC().Format(time.RFC3339Nano), now.Sub(h.Since).Round(time.Millisecond)))
	}
	return out
}
