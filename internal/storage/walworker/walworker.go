// Package walworker drains the write-ahead log into git in the background. A
// single dispatcher goroutine reads pending WAL entries and hands them to a
// variable-sized pool of stateless workers. The dispatcher preserves per-project
// commit order — at most one entry per project is in flight at a time — while
// letting different projects commit concurrently. Workers grow the pool up to
// MaxWorkers under load and retire down to MinWorkers when idle.
package walworker

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
)

// CommitFunc persists one WAL entry to git. It returns nil on success, or an error: the pool
// keeps the entry and tries it again, with exponential backoff, for as long as it takes. An
// entry is an answered change; what keeps it from landing is a fault in the repository or under
// it, which the operator can clear, so there is no number of attempts after which it is given up.
type CommitFunc func(ctx context.Context, e wal.Entry) error

// QuarantineFunc preserves an entry that is being given up because its project is being
// removed (Discard): it deposits the entry's content to lost+found (the storage-side
// write-bytes deposit, which works even with the project's git repo absent). It returns an
// error only if the deposit fails, in which case the pool keeps the entry. Injected from the
// storage side like CommitFunc so the walworker imports no go-git and no storage internals.
type QuarantineFunc func(e wal.Entry) error

// Failure is a project whose oldest pending entry does not commit. Entries after it wait: one
// project's entries land in order.
type Failure struct {
	Attempts int
	Cause    string
	Since    time.Time
}

type failing struct {
	Failure
	retryAt time.Time
	backoff time.Duration
}

// Config controls the pool. Zero values take the documented defaults.
type Config struct {
	MinWorkers     int           // default 1
	MaxWorkers     int           // default 8
	IdleTimeout    time.Duration // default 30s
	ScanInterval   time.Duration // default 100ms (fallback wake)
	BackoffInitial time.Duration // default 100ms
	BackoffMax     time.Duration // default 30s

	// Recovered, if set, is called by the worker that committed an entry of a project whose
	// commits had been failing.
	Recovered func(namespace, project string)
}

func (c *Config) applyDefaults() {
	if c.MinWorkers <= 0 {
		c.MinWorkers = 1
	}
	if c.MaxWorkers <= 0 {
		c.MaxWorkers = 8
	}
	if c.MaxWorkers < c.MinWorkers {
		c.MaxWorkers = c.MinWorkers
	}
	if c.IdleTimeout <= 0 {
		c.IdleTimeout = 30 * time.Second
	}
	if c.ScanInterval <= 0 {
		c.ScanInterval = 100 * time.Millisecond
	}
	if c.BackoffInitial <= 0 {
		c.BackoffInitial = 100 * time.Millisecond
	}
	if c.BackoffMax <= 0 {
		c.BackoffMax = 30 * time.Second
	}
}

// Stats reports current pool state for metrics.
type Stats struct {
	ActiveWorkers    int
	IdleWorkers      int
	InFlightProjects int
	CommitsTotal     int64
	CommitsFailed    int64
	QuarantinedTotal int64 // entries given up (Discard): deposited to lost+found and removed from the WAL
	QuarantineFailed int64 // deposits that failed (entry kept)
	FailingProjects  int   // projects whose oldest entry does not commit
}

// Pool is the background commit worker pool.
type Pool struct {
	log        *wal.Log
	commit     CommitFunc
	quarantine QuarantineFunc
	cfg        Config

	notifyCh chan struct{}      // coalesced wake signal (cap 1)
	doneCh   chan string        // project key, sent by a worker when it finishes an entry
	workCh   chan wal.EntryHead // dispatcher -> idle worker (unbuffered)

	stopCtx    context.Context
	stopCancel context.CancelFunc
	stopOnce   sync.Once
	wg         sync.WaitGroup

	// inFlight is owned exclusively by the dispatcher goroutine (no mutex).
	inFlight map[string]bool

	// mu guards the three maps by project. It is never held across a commit or any I/O.
	// lock-scope: store, memory
	mu         sync.Mutex
	ended      *sync.Cond // a commit attempt ended
	committing map[string]bool
	suspended  map[string]int
	failing    map[string]*failing

	activeWorkers    atomic.Int64
	idleWorkers      atomic.Int64
	inFlightCount    atomic.Int64
	commitsTotal     atomic.Int64
	commitsFailed    atomic.Int64
	quarantinedTotal atomic.Int64

	// quarantineGap is a test-only seam, nil when serving: runQuarantine calls it between the two
	// statements whose order matters (the count and the WAL removal), whichever order they stand in.
	quarantineGap    atomic.Pointer[func()]
	quarantineFailed atomic.Int64
}

// NewPool creates the worker pool and starts the dispatcher and MinWorkers
// workers. commit is invoked by workers to persist each entry to git; quarantine
// is invoked to preserve an entry that can never commit (it may be nil, in which
// case a permanent/backstop failure still returns — freeing the slot — but leaves
// the entry in the WAL). Both are injected from the storage side.
func NewPool(log *wal.Log, commit CommitFunc, quarantine QuarantineFunc, cfg Config) *Pool {
	cfg.applyDefaults()
	ctx, cancel := context.WithCancel(context.Background())
	p := &Pool{
		log:        log,
		commit:     commit,
		quarantine: quarantine,
		cfg:        cfg,
		notifyCh:   make(chan struct{}, 1),
		doneCh:     make(chan string),
		workCh:     make(chan wal.EntryHead),
		stopCtx:    ctx,
		stopCancel: cancel,
		inFlight:   make(map[string]bool),
		committing: make(map[string]bool),
		suspended:  make(map[string]int),
		failing:    make(map[string]*failing),
	}
	p.ended = sync.NewCond(&p.mu)
	p.wg.Add(1)
	// pass: held at wal.commit
	go p.dispatcher()
	for i := 0; i < cfg.MinWorkers; i++ {
		p.spawnWorker()
	}
	// Pick up anything already in the WAL from a previous run.
	p.Notify()
	return p
}

// Notify wakes the dispatcher to scan the WAL immediately (used by the write
// path after Append). Non-blocking and coalesced.
func (p *Pool) Notify() {
	select {
	case p.notifyCh <- struct{}{}:
	default:
	}
}

// Shutdown stops accepting new work and waits for in-flight commits to finish,
// up to timeout. After Shutdown, Notify is a no-op.
//
// The timeout is the CALLER'S, and every caller states where its number came from — there is
// no default here, because a pool embedded in a test that commits three files and a pool
// draining a deployment's queue are not waiting for the same thing.
//
// waits: wide, every commit under way in the pool; because the pool is ending and what its
// workers hold must not be cut off.
func (p *Pool) Shutdown(timeout time.Duration) error {
	p.stopOnce.Do(func() { p.stopCancel() })
	done := make(chan struct{})
	// pass: none, waits for the workers to end
	go func() { p.wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	// DERIVED, by the caller — see the doc comment above: every caller states where its
	// number came from, and there is no default here to argue.
	case <-time.After(timeout):
		return fmt.Errorf("walworker: shutdown timed out after %s", timeout)
	}
}

// Stopped reports whether Shutdown has begun: no further entry will be committed.
func (p *Pool) Stopped() bool { return p.stopCtx.Err() != nil }

// Stats reports current pool state.
func (p *Pool) Stats() Stats {
	p.mu.Lock()
	stuck := len(p.failing)
	p.mu.Unlock()
	return Stats{
		FailingProjects:  stuck,
		ActiveWorkers:    int(p.activeWorkers.Load()),
		IdleWorkers:      int(p.idleWorkers.Load()),
		InFlightProjects: int(p.inFlightCount.Load()),
		CommitsTotal:     p.commitsTotal.Load(),
		CommitsFailed:    p.commitsFailed.Load(),
		QuarantinedTotal: p.quarantinedTotal.Load(),
		QuarantineFailed: p.quarantineFailed.Load(),
	}
}

// --- projects whose commits fail, and projects held back ---

// Failing returns the failure of a project whose oldest entry does not commit.
func (p *Pool) Failing(namespace, project string) (Failure, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	f, ok := p.failing[namespace+"/"+project]
	if !ok {
		return Failure{}, false
	}
	return f.Failure, true
}

// FailingProjects returns the keys (namespace/project) of the projects whose commits fail.
func (p *Pool) FailingProjects() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.failing))
	for k := range p.failing {
		out = append(out, k)
	}
	return out
}

// Suspend stops commits of a project: it waits for an attempt under way to end, and none begins
// until resume is called.
//
// waits: own, the attempt under way for the one project.
func (p *Pool) Suspend(namespace, project string) (resume func()) {
	key := namespace + "/" + project
	p.mu.Lock()
	defer p.mu.Unlock()
	p.suspended[key]++
	for p.committing[key] {
		p.ended.Wait()
	}
	return func() {
		p.mu.Lock()
		if p.suspended[key]--; p.suspended[key] == 0 {
			delete(p.suspended, key)
		}
		p.mu.Unlock()
		p.Notify()
	}
}

// Discard gives up a suspended project's pending entries, because the project they belong to
// has been removed: each is preserved through the QuarantineFunc and then leaves the WAL. It
// returns how many were given up. An entry that cannot be preserved is kept, with its
// successors, and is the error.
func (p *Pool) Discard(namespace, project string) (int, error) {
	heads, err := p.log.ListPending()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, h := range heads {
		if h.Namespace != namespace || h.Project != project {
			continue
		}
		entry, err := p.log.ReadByID(uint64(h.Seq))
		if err != nil {
			continue // unreadable: the log has set it aside itself
		}
		if err := p.runQuarantine(h, entry); err != nil {
			return n, err
		}
		n++
	}
	p.mu.Lock()
	delete(p.failing, namespace+"/"+project)
	p.mu.Unlock()
	return n, nil
}

// due says whether a project's oldest entry may be tried now.
func (p *Pool) due(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.suspended[key] > 0 {
		return false
	}
	f := p.failing[key]
	return f == nil || !time.Now().Before(f.retryAt)
}

func (p *Pool) begin(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.suspended[key] > 0 {
		return false
	}
	p.committing[key] = true
	return true
}

func (p *Pool) end(key string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.committing, key)
	p.ended.Broadcast()
}

// succeeded forgets a project's failure, and says whether there was one.
func (p *Pool) succeeded(key string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	_, was := p.failing[key]
	delete(p.failing, key)
	return was
}

// failed records an attempt that failed and returns how long until the next.
func (p *Pool) failed(key string, cause error) time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	f := p.failing[key]
	if f == nil {
		f = &failing{Failure: Failure{Since: now}, backoff: p.cfg.BackoffInitial}
		p.failing[key] = f
	} else if f.backoff < p.cfg.BackoffMax {
		f.backoff = min(2*f.backoff, p.cfg.BackoffMax)
	}
	f.Attempts++
	f.Cause = cause.Error()
	f.retryAt = now.Add(f.backoff)
	return f.backoff
}

// --- dispatcher ---

func (p *Pool) dispatcher() {
	defer p.wg.Done()
	// CONFIGURED: `wal_worker.scan_interval`, resolved to 100 ms by internal/config's
	// applyDefaults. The ticker is the FALLBACK path and not the normal one — Append calls
	// Notify and the dispatcher wakes on notifyCh immediately — so the interval bounds only
	// the case where a notify was coalesced away or lost, and it is the worst-case latency
	// of that case.
	ticker := time.NewTicker(p.cfg.ScanInterval)
	defer ticker.Stop()
	for {
		select {
		case <-p.stopCtx.Done():
			return
		case <-p.notifyCh:
			p.dispatch()
		case <-ticker.C:
			p.dispatch()
		case key := <-p.doneCh:
			p.unmarkInFlight(key)
			p.dispatch()
		}
	}
}

// dispatch assigns pending entries to workers in seq order, one per project.
func (p *Pool) dispatch() {
	heads, err := p.log.ListPending()
	if err != nil {
		return
	}
	seen := make(map[string]bool)
	for _, h := range heads {
		key := h.Namespace + "/" + h.Project
		if seen[key] {
			continue // only a project's oldest entry is ever tried
		}
		seen[key] = true
		if p.inFlight[key] || !p.due(key) {
			continue
		}
		p.markInFlight(key)
		if !p.tryAssign(h) {
			// No spare capacity right now; release the mark and stop — the next
			// completion or scan tick will retry.
			p.unmarkInFlight(key)
			return
		}
	}
}

// tryAssign hands h to an idle worker, spawning one if none is idle and the pool
// is below MaxWorkers. Returns false if the pool is saturated. Never holds a
// lock while sending on workCh.
func (p *Pool) tryAssign(h wal.EntryHead) bool {
	select {
	case p.workCh <- h:
		return true
	default:
	}
	if p.activeWorkers.Load() < int64(p.cfg.MaxWorkers) {
		p.spawnWorker()
		select {
		case p.workCh <- h:
			return true
		case <-p.stopCtx.Done():
			return false
		}
	}
	return false
}

func (p *Pool) markInFlight(key string) {
	p.inFlight[key] = true
	p.inFlightCount.Add(1)
}

func (p *Pool) unmarkInFlight(key string) {
	if p.inFlight[key] {
		delete(p.inFlight, key)
		p.inFlightCount.Add(-1)
	}
}

// --- workers ---

func (p *Pool) spawnWorker() {
	p.activeWorkers.Add(1)
	p.wg.Add(1)
	// pass: held at wal.commit
	go p.worker()
}

func (p *Pool) worker() {
	defer p.wg.Done()
	for {
		p.idleWorkers.Add(1)
		// CONFIGURED: `wal_worker.idle_timeout`, resolved to 30 s by internal/config's
		// applyDefaults. It is how long a worker above the minimum waits for work before
		// retiring, so it trades a goroutine against the cost of starting one, and neither
		// side of that trade is something this package can measure for a deployment.
		timer := time.NewTimer(p.cfg.IdleTimeout)
		select {
		case <-p.stopCtx.Done():
			p.idleWorkers.Add(-1)
			timer.Stop()
			p.activeWorkers.Add(-1)
			return
		case head := <-p.workCh:
			p.idleWorkers.Add(-1)
			timer.Stop()
			p.process(head)
		case <-timer.C:
			p.idleWorkers.Add(-1)
			// Retire if above MinWorkers; otherwise stay as a core worker.
			for {
				cur := p.activeWorkers.Load()
				if cur <= int64(p.cfg.MinWorkers) {
					break
				}
				if p.activeWorkers.CompareAndSwap(cur, cur-1) {
					return
				}
			}
		}
	}
}

// process makes one attempt to commit one entry. A failure leaves the entry pending and the
// project due again after its backoff; the worker is free in between, so projects that cannot
// commit take no worker from those that can.
func (p *Pool) process(head wal.EntryHead) {
	key := head.Namespace + "/" + head.Project
	defer func() {
		select {
		case p.doneCh <- key:
		case <-p.stopCtx.Done():
		}
	}()
	if p.stopCtx.Err() != nil || !p.begin(key) {
		return
	}
	recovered := false
	func() {
		defer p.end(key)
		entry, err := p.log.ReadByID(uint64(head.Seq))
		if err != nil {
			// Entry is unreadable (e.g. set aside as corrupt). It is no longer
			// pending, so there is nothing to retry; count one failure and move on.
			p.commitsFailed.Add(1)
			return
		}
		if cerr := p.commit(p.stopCtx, entry); cerr != nil {
			if p.stopCtx.Err() != nil {
				return
			}
			p.commitsFailed.Add(1)
			// CONFIGURED: the backoff starts at `wal_worker.backoff_initial` (100 ms) and
			// doubles to `wal_worker.backoff_max` (30 s); both defaults are resolved in
			// internal/config's applyDefaults. The dispatcher's scan finds a project due
			// too; this wake only spares it the rest of a scan interval.
			time.AfterFunc(p.failed(key, cerr), p.Notify)
			return
		}
		_ = p.log.Remove(uint64(head.Seq))
		p.commitsTotal.Add(1)
		recovered = p.succeeded(key)
	}()
	if recovered && p.cfg.Recovered != nil {
		p.cfg.Recovered(head.Namespace, head.Project)
	}
}

// runQuarantine preserves an entry being given up and removes it from the WAL. Ordering is
// load-bearing: the deposit happens BEFORE Remove, and on a deposit failure the entry is NOT
// removed (its content must not be lost before it is safely preserved).
func (p *Pool) runQuarantine(head wal.EntryHead, entry wal.Entry) error {
	if p.quarantine == nil {
		return errors.New("walworker: nowhere to preserve the entry")
	}
	if qerr := p.quarantine(entry); qerr != nil {
		p.quarantineFailed.Add(1)
		return qerr
	}
	// Counted BEFORE the removal, and that order is load-bearing too (2026-08-09): the
	// deposit above is what makes the entry quarantined, and counting after the removal
	// opened a window in which the WAL was drained and the counter still read zero.
	p.quarantinedTotal.Add(1)
	if gap := p.quarantineGap.Load(); gap != nil {
		(*gap)()
	}
	_ = p.log.Remove(uint64(head.Seq))
	return nil
}
