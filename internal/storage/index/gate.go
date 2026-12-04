package index

import (
	"errors"
	"sync"
	"time"

	bolt "go.etcd.io/bbolt"
)

// ErrBusy is returned by a write that did not get its turn at the index within the bound
// the owner set (SetBusyBound). The index is derived data: a write that gives up here
// leaves it stale, and the repair sweep re-derives whatever differs. It is never returned
// when no bound is set.
var ErrBusy = errors.New("index: the index's write transaction is held by another writer")

// WriteHold describes the write transaction currently open on an index, for a watchdog
// that wants to say who holds it and since when.
type WriteHold struct {
	Label string    // the operation: "index.put_record", "index.reconcile_batch", ...
	Since time.Time // when it got its turn
}

// gate is bbolt's single writer lock made visible and made waitable with a bound.
//
// bbolt allows one write transaction per database and a second Update waits on a plain
// mutex, with no way to give up. Every writer in this package comes through update, so
// putting the turn in front of bbolt's changes nothing about who may write and adds the
// two things the mutex cannot say: who has it, and since when (Held), and a wait that ends
// (the bound). A writer that holds the turn holds bbolt's lock too, so the gate's wait is
// exactly the wait on the transaction it does not own.
type gate struct {
	once sync.Once
	turn chan struct{}
	// lock-scope: project
	mu    sync.Mutex // guards hold and bound
	hold  WriteHold
	held  bool
	bound time.Duration
}

func (g *gate) init() { g.once.Do(func() { g.turn = make(chan struct{}, 1) }) }

// SetBusyBound sets how long a writer waits for its turn before giving up with ErrBusy.
// Zero or negative waits as long as it takes (the behaviour before the bound existed).
func (idx *Index) SetBusyBound(d time.Duration) {
	idx.gate.mu.Lock()
	idx.gate.bound = d
	idx.gate.mu.Unlock()
}

// WriteHeld reports the write transaction open right now, if any.
func (idx *Index) WriteHeld() (WriteHold, bool) {
	idx.gate.mu.Lock()
	defer idx.gate.mu.Unlock()
	return idx.gate.hold, idx.gate.held
}

func newIndex(db *bolt.DB, path string, orderLen int) *Index {
	return &Index{db: db, path: path, orderLen: orderLen}
}

// update runs fn in a write transaction once this writer has its turn.
func (idx *Index) update(label string, fn func(tx *bolt.Tx) error) error {
	return idx.updateThen(label, fn, nil)
}

// updateThen is update, with then run once fn's transaction has committed and before the turn
// is given up.
func (idx *Index) updateThen(label string, fn func(tx *bolt.Tx) error, then func()) error {
	release, err := idx.take(label)
	if err != nil {
		return err
	}
	defer release()
	if err := idx.db.Update(fn); err != nil {
		return err
	}
	if then != nil {
		then()
	}
	return nil
}

// take waits for the single writer's turn at this index.
//
// waits: own, the one project's index writer.
func (idx *Index) take(label string) (release func(), err error) {
	g := &idx.gate
	g.init()
	g.mu.Lock()
	bound := g.bound
	g.mu.Unlock()
	if bound > 0 {
		select {
		case g.turn <- struct{}{}:
		default:
			// CONFIGURED: the bound is the owner's (storage passes librarian.request_timeout,
			// 90s by default, argued at config.defaultLibrarianRequestTimeout); zero waits.
			t := time.NewTimer(bound)
			select {
			case g.turn <- struct{}{}:
				t.Stop()
			case <-t.C:
				return nil, ErrBusy
			}
		}
	} else {
		g.turn <- struct{}{}
	}
	g.mu.Lock()
	g.hold, g.held = WriteHold{Label: label, Since: time.Now()}, true
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		g.held = false
		g.mu.Unlock()
		<-g.turn
	}, nil
}

// UpdateForTest holds the write transaction open for as long as fn runs. It is how a test
// (here or in the storage package's watchdog pin) makes a transaction outlast a bound
// without needing a project big enough to take that long.
func (idx *Index) UpdateForTest(label string, fn func() error) error {
	return idx.update(label, func(*bolt.Tx) error { return fn() })
}
