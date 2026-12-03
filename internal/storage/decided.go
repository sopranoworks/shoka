package storage

import (
	"errors"
	"sync"
	"sync/atomic"
)

// A call that creates, deletes, moves, recovers or writes returns what it did, decided under the lock it
// acts under: lifecycleMu for projects and namespaces, the per-file lock for files. A caller that
// words an answer takes the word from that return, never from a read of its own before the call.

var (
	// ErrNoSuchProject is DeleteProject's refusal when there is nothing of the project to remove.
	ErrNoSuchProject = errors.New("project not found")
	// ErrNoSuchNamespace is DeleteNamespace's refusal when the namespace is neither managed nor there.
	ErrNoSuchNamespace = errors.New("namespace not found")
)

// WriteOutcome is what a write did.
type WriteOutcome struct {
	ETag      string
	Existed   bool // the path held a file
	Unchanged bool // and that file already held exactly these bytes
}

// lifecycle serialises the creates, deletes, moves, renames and recovery actions on projects and
// namespaces, and
// carries the test seam of the decisions taken under it and under the per-file locks.
type lifecycle struct {
	mu      sync.Mutex
	waiting atomic.Int64
	decided func(op, name string) // SetDecidedHook; nil in production
}

func (s *FSGitStorage) lockLifecycle() (unlock func()) {
	if !s.life.mu.TryLock() {
		s.life.waiting.Add(1)
		s.life.mu.Lock()
		s.life.waiting.Add(-1)
	}
	return s.life.mu.Unlock
}

// SetDecidedHook installs a function called by a create, delete, recovery action or write after it
// has decided what it is going to do and before it does it, with the operation ("create_project",
// "create_namespace", "delete_project", "delete_namespace", "move_project", "rename_project",
// "rename_namespace", "drop_missing", "clean_orphaned", "adopt", "write") and the name of its target. It is a test seam; production installs none.
// Install it before the calls it is to observe.
func (s *FSGitStorage) SetDecidedHook(h func(op, name string)) { s.life.decided = h }

func (s *FSGitStorage) decided(op, name string) {
	if s.life.decided != nil {
		s.life.decided(op, name)
	}
}

// BlockedDecisions is the number of calls waiting right now for one of those locks: what a test
// that holds one call waits on to know that a second has reached it.
func (s *FSGitStorage) BlockedDecisions() int64 { return s.life.waiting.Load() + s.locks.Waiting() }
