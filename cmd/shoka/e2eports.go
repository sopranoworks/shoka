package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"sync"
)

// e2ePortsFileEnv, when set, puts the server in E2E port-reporting mode: each
// runServer listener that binds reports its actual OS-assigned port, and the
// accumulated {name: port} map (plus any WebAuthn origins the server derived
// from the bound port) is written atomically to the named JSON file.
//
// This is the structural cure for the E2E port-allocation TOCTOU: the harness
// can set every listener to ":0" and learn the real ports the server ITSELF
// bound, instead of a Node-side probe binding a throwaway socket, releasing it,
// and the server rebinding the same number later (a gap in which a concurrent
// run could steal the port). The process that binds the port is the one that
// uses it — there is no separate reserve step, so there is no gap.
//
// WebAuthn note: a per-spec server that turns passkeys on (rp_id set) needs
// rp_origins to contain the exact bound origin, but ":0" means that origin is
// unknown until bind time. The server therefore derives the origins from the
// actual bound web port AFTER binding (see main.go's startup reorder) and
// reports them here too, so the harness can confirm what was used.
//
// No production effect: nothing sets this env outside the E2E harness, and when
// it is unset newPortReporter returns nil and every method is a no-op.
const e2ePortsFileEnv = "SHOKA_E2E_PORTS_FILE"

// portsFileContent is the on-disk schema the harness reads. Ports is the
// {runServer-name: bound-port} map; WebAuthnOrigins is the rp_origins the server
// derived from the bound web port (empty unless a per-spec server turned
// passkeys on with a ":0" config).
type portsFileContent struct {
	Ports           map[string]int `json:"ports"`
	WebAuthnOrigins []string       `json:"webauthn_origins,omitempty"`
}

type portReporter struct {
	file string
	log  *slog.Logger
	// lock-scope: item
	mu      sync.Mutex
	seen    map[string]int
	origins []string
}

// newPortReporter returns a reporter iff SHOKA_E2E_PORTS_FILE is set, else nil.
// A nil *portReporter's methods are safe no-ops, so callers need no guard.
func newPortReporter(logger *slog.Logger) *portReporter {
	file := os.Getenv(e2ePortsFileEnv)
	if file == "" {
		return nil
	}
	return &portReporter{file: file, log: logger, seen: make(map[string]int)}
}

// port returns the actual bound port for a listener (by its runServer name) and
// whether it has been recorded yet. Safe on nil (returns false), so production
// (no reporter) falls through to configured values.
func (r *portReporter) port(name string) (int, bool) {
	if r == nil {
		return 0, false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.seen[name]
	return p, ok
}

// deriveWebAuthnOrigins returns the loopback WebAuthn origins for a bound web
// address. It is the crux of the startup reorder: an E2E harness that starts the
// server with `http.listen: ":0"` cannot know the eventual port to bake into
// rp_origins before the server binds, so the server derives the origins itself,
// AFTER binding, from the actual port. Returns nil when not in E2E mode (nil
// receiver ⇒ production: rp_origins is used exactly as configured, never
// derived) or for a non-TCP address. The caller gates this on "rp_id set but
// rp_origins empty" so a configured value is never overridden.
func (r *portReporter) deriveWebAuthnOrigins(addr net.Addr) []string {
	if r == nil {
		return nil
	}
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return nil
	}
	return []string{
		fmt.Sprintf("http://localhost:%d", tcp.Port),
		fmt.Sprintf("http://127.0.0.1:%d", tcp.Port),
	}
}

// onBound records a listener's actual bound port (keyed by its runServer name),
// prints a parseable stdout line, and rewrites the ports file. Safe on nil.
func (r *portReporter) onBound(name string, addr net.Addr) {
	if r == nil {
		return
	}
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen[name] = tcp.Port
	fmt.Printf("E2E_PORT %s=%d\n", name, tcp.Port)
	r.writeLocked()
}

// setWebAuthnOrigins records the rp_origins the server derived from the bound
// web port and rewrites the ports file so the harness can confirm them. Safe on
// nil.
func (r *portReporter) setWebAuthnOrigins(origins []string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.origins = origins
	fmt.Printf("E2E_RP_ORIGINS %v\n", origins)
	r.writeLocked()
}

// writeLocked rewrites the ports file atomically (write-temp + rename) so a
// reader never observes a partial file. It MUST be called with r.mu held:
// listeners bind concurrently, so two writers must not race on the shared temp
// file (which would let a stale, fewer-keyed write win the rename and leave the
// file incomplete).
func (r *portReporter) writeLocked() {
	data, err := json.Marshal(portsFileContent{Ports: r.seen, WebAuthnOrigins: r.origins})
	if err != nil {
		return
	}
	tmp := r.file + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		if r.log != nil {
			r.log.Warn("e2e ports: write temp failed", "file", tmp, "err", err)
		}
		return
	}
	if err := os.Rename(tmp, r.file); err != nil && r.log != nil {
		r.log.Warn("e2e ports: rename failed", "file", r.file, "err", err)
	}
}
