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
// accumulated {name: port} map is written atomically to the named JSON file.
//
// This is the structural cure for the E2E port-allocation TOCTOU: the harness
// can set every listener to ":0" and learn the real ports the server ITSELF
// bound, instead of a Node-side probe binding a throwaway socket, releasing it,
// and the server rebinding the same number later (a gap in which a concurrent
// run could steal the port). The process that binds the port is the one that
// uses it — there is no separate reserve step, so there is no gap.
//
// No production effect: nothing sets this env outside the E2E harness, and when
// it is unset newPortReporter returns nil and onBound is a no-op.
const e2ePortsFileEnv = "SHOKA_E2E_PORTS_FILE"

type portReporter struct {
	file string
	log  *slog.Logger
	mu   sync.Mutex
	seen map[string]int
}

// newPortReporter returns a reporter iff SHOKA_E2E_PORTS_FILE is set, else nil.
// A nil *portReporter's onBound is a safe no-op, so callers need no guard.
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

// onBound records a listener's actual bound port (keyed by its runServer name),
// prints a parseable stdout line, and rewrites the ports file atomically
// (write-temp + rename) so a reader never observes a partial file. Safe on nil.
func (r *portReporter) onBound(name string, addr net.Addr) {
	if r == nil {
		return
	}
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return
	}

	// Hold the lock across the whole update AND the file write: listeners bind
	// concurrently, so two onBound calls must not race on the shared temp file
	// (which would let a stale, fewer-keyed write win the rename and leave the
	// ports file incomplete). The write is atomic (temp + rename) so a reader
	// never sees a partial file.
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen[name] = tcp.Port

	// Human/backup announcement (lands in the captured server log).
	fmt.Printf("E2E_PORT %s=%d\n", name, tcp.Port)

	data, err := json.Marshal(r.seen)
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
