package main

import (
	"sync"
	"time"

	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// callHealthDebounce is the minimum gap between snapshot updates driven by real
// tool calls. It exists so a burst of failing calls (an agent retrying, or several
// sessions hitting a dead backend at once) cannot thrash the status snapshot or
// its lock; one update per window is enough for a human-facing card.
const callHealthDebounce = 5 * time.Second

// callHealthReporter feeds the classification of REAL ask_the_librarian calls into
// the status checker, so the Settings card stops showing a stale "Ready" once calls
// start failing — and recovers once they succeed again. This is NOT a health poll:
// it never originates a request, it only records the outcome of traffic that was
// already happening (operator ruling: no periodic polling).
type callHealthReporter struct {
	checker *libstatus.Checker

	mu   sync.Mutex
	last time.Time
	now  func() time.Time // injectable for tests
}

func newCallHealthReporter(checker *libstatus.Checker) *callHealthReporter {
	return &callHealthReporter{checker: checker, now: time.Now}
}

// ReportCallHealth records the observed result unless the debounce window is still
// open. Safe for concurrent use.
func (r *callHealthReporter) ReportCallHealth(res llm.HealthResult) {
	if r == nil || r.checker == nil {
		return
	}
	r.mu.Lock()
	now := r.now()
	if !r.last.IsZero() && now.Sub(r.last) < callHealthDebounce {
		r.mu.Unlock()
		return
	}
	r.last = now
	r.mu.Unlock()
	r.checker.ApplyResult(res)
}
