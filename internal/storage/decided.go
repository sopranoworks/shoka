package storage

import (
	"errors"
	"sync"
	"sync/atomic"
)

// A call that creates, deletes, moves, recovers or writes returns what it did, decided under the lock it
// acts under: the hold on its names (lockNames) for projects and namespaces, the per-file lock for
// files. A caller that words an answer takes the word from that return, never from a read of its
// own before the call.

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

// lifecycle orders the creates, deletes, moves, renames and recovery actions on projects and
// namespaces by the names they act on, and carries the test seam of the decisions taken under
// those holds and under the per-file locks.
//
// There is no lock over the store. A call holds the names it creates, takes away or looks for, and
// no other: one on a project holds that project and keeps its namespace from being changed as a
// whole; one on a namespace as a whole holds the namespace. Calls whose names do not meet do not
// wait for each other, however long either takes.
type lifecycle struct {
	mu      sync.Mutex
	freed   *sync.Cond // a hold was given up
	held    map[string]*namespaceHold
	waiting atomic.Int64
	decided func(op, name string) // SetDecidedHook; nil in production
}

type namespaceHold struct {
	whole    bool            // held as a whole
	wanted   int             // calls waiting to hold it as a whole: no new project of it is held meanwhile
	projects map[string]bool // its projects held
}

// lifecycleName is a project, or with no project a namespace as a whole.
type lifecycleName struct{ namespace, project string }

func aProject(namespace, project string) lifecycleName { return lifecycleName{namespace, project} }

func aNamespace(namespace string) lifecycleName { return lifecycleName{namespace: namespace} }

// lockNames holds every one of the names, all of them at once: a call waits holding nothing, so
// no two calls can each wait for what the other holds.
func (s *FSGitStorage) lockNames(names ...lifecycleName) (unlock func()) {
	l := &s.life
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.freed == nil {
		l.freed, l.held = sync.NewCond(&l.mu), map[string]*namespaceHold{}
	}
	if !l.free(names) {
		l.waiting.Add(1)
		l.want(names, 1)
		for !l.free(names) {
			l.freed.Wait()
		}
		l.want(names, -1)
		l.waiting.Add(-1)
	}
	for _, n := range names {
		h := l.hold(n.namespace)
		if n.project == "" {
			h.whole = true
		} else {
			h.projects[n.project] = true
		}
	}
	return func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, n := range names {
			h := l.hold(n.namespace)
			if n.project == "" {
				h.whole = false
			} else {
				delete(h.projects, n.project)
			}
			l.forget(n.namespace)
		}
		l.freed.Broadcast()
	}
}

// free says whether every name can be held now. A call that waits to hold a namespace as a whole
// is not waiting for itself.
func (l *lifecycle) free(names []lifecycleName) bool {
	for _, n := range names {
		h := l.held[n.namespace]
		switch {
		case h == nil:
		case h.whole:
			return false
		case n.project == "":
			if len(h.projects) > 0 {
				return false
			}
		case h.wanted > 0 || h.projects[n.project]:
			return false
		}
	}
	return true
}

func (l *lifecycle) want(names []lifecycleName, by int) {
	for _, n := range names {
		if n.project == "" {
			l.hold(n.namespace).wanted += by
			l.forget(n.namespace)
		}
	}
}

func (l *lifecycle) hold(namespace string) *namespaceHold {
	h := l.held[namespace]
	if h == nil {
		h = &namespaceHold{projects: map[string]bool{}}
		l.held[namespace] = h
	}
	return h
}

func (l *lifecycle) forget(namespace string) {
	if h := l.held[namespace]; h != nil && !h.whole && h.wanted == 0 && len(h.projects) == 0 {
		delete(l.held, namespace)
	}
}

// SetDecidedHook installs a function called by a create, delete, recovery action or write after it
// has decided what it is going to do and before it does it, with the operation ("create_project",
// "create_namespace", "delete_project", "delete_namespace", "move_project", "rename_project",
// "rename_namespace", "drop_missing", "clean_orphaned", "adopt", "write") and the name of its target. A
// write, move or delete of a file also calls it with "checked", after its project was found
// writable and before it takes the file's lock. It is a test seam; production installs none.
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
