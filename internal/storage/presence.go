package storage

// A change to a project itself (delete, move, rename, rename of its namespace) and the work on
// what is inside it exclude each other by name, under movingMu:
//
//   - a write, a move or a delete of a file enters the project once it holds its file's lock, and
//     stays until its record is made; a recovery from the admin surface is inside it from its
//     first look to its last. A change to the project is refused while one is inside.
//   - once a change has marked the project, nothing new enters: the call is refused. What enters
//     after the change is done finds no project under the old name.
//   - a look at a file by the drift check or a catalog rebuild is admitted the same way, but does
//     not refuse the change: the change waits for the looks already admitted, each one file long.
//
// The change then waits for the commits already acknowledged for the project to land, so that no
// answered write is left to be committed to a repository that has gone or moved.
//
// A write lease does not serve for this: it is taken before the project is looked at, and a
// session that ends releases its records while the work under them still runs.

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
)

var errWriteInProgress = errors.New("a write is in progress")

// enterWrite admits a change to a file of a project, and says whether the project is still there.
func (s *FSGitStorage) enterWrite(namespace, projectName string) (leave func(), err error) {
	return s.enter(namespace, projectName, func(dir string) bool { return hasGitRepo(dir) })
}

// enterRecovery admits a recovery of a project, which is a change to its files and may be what
// gives it a repository again.
func (s *FSGitStorage) enterRecovery(namespace, projectName string) (leave func(), err error) {
	return s.enter(namespace, projectName, func(string) bool { return s.ProjectExists(namespace, projectName) })
}

func (s *FSGitStorage) enter(namespace, projectName string, there func(dir string) bool) (leave func(), err error) {
	key := projectKey(namespace, projectName)
	s.movingMu.Lock()
	if s.moving[key] || s.movingNs[namespace] {
		s.movingMu.Unlock()
		return nil, ErrProjectMoving
	}
	s.writing[key]++
	s.movingMu.Unlock()
	leave = func() {
		s.movingMu.Lock()
		defer s.movingMu.Unlock()
		if s.writing[key]--; s.writing[key] == 0 {
			delete(s.writing, key)
		}
	}
	dir, err := s.getProjectPath(namespace, projectName)
	if err == nil && !there(dir) {
		err = ErrProjectNotFound
	}
	if err != nil {
		leave()
		return nil, err
	}
	return leave, nil
}

// examine admits a look at a project's files or a record of what a look found.
func (s *FSGitStorage) examine(namespace, projectName string) (done func(), err error) {
	dir, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}
	done, err = s.admitLook(namespace, projectName)
	if err != nil {
		return nil, err
	}
	// Asked once the look is admitted: a change that would take the project away waits for it,
	// so the answer holds for as long as the look does, and no lock is held while the disk
	// gives it.
	if _, serr := os.Stat(dir); serr != nil {
		done()
		return nil, ErrProjectNotFound
	}
	return done, nil
}

func (s *FSGitStorage) admitLook(namespace, projectName string) (done func(), err error) {
	key := projectKey(namespace, projectName)
	s.movingMu.Lock()
	defer s.movingMu.Unlock()
	if s.moving[key] || s.movingNs[namespace] {
		return nil, ErrProjectMoving
	}
	looks := s.looks[key]
	if looks == nil {
		looks = &sync.WaitGroup{}
		s.looks[key] = looks
	}
	looks.Add(1)
	return looks.Done, nil
}

// markUnwritten marks a project as changing, unless a write is inside it.
func (s *FSGitStorage) markUnwritten(namespace, projectName string) error {
	key := projectKey(namespace, projectName)
	s.movingMu.Lock()
	defer s.movingMu.Unlock()
	if s.writing[key] > 0 {
		return errWriteInProgress
	}
	s.moving[key] = true
	return nil
}

// markUnwrittenNs marks a namespace as changing, unless a write is inside one of its projects.
func (s *FSGitStorage) markUnwrittenNs(namespace string) error {
	prefix := projectKey(namespace, "")
	s.movingMu.Lock()
	defer s.movingMu.Unlock()
	for key := range s.writing {
		if strings.HasPrefix(key, prefix) {
			return errWriteInProgress
		}
	}
	s.movingNs[namespace] = true
	return nil
}

// settle waits, for a project that has been marked, until the looks admitted before the mark are
// over and the commits acknowledged for it have landed.
func (s *FSGitStorage) settle(namespace string, projects ...string) error {
	s.awaitLooks(namespace, projects...)
	return s.committed(namespace, projects...)
}

// committed returns once the changes of those projects acknowledged before the call have been
// committed. It is a barrier at the log's position now: what is appended afterwards, and what
// any other project has pending, is not waited for.
func (s *FSGitStorage) committed(namespace string, projects ...string) error {
	barrier := s.wal.NextSeq()
	// A project whose commits are failing is refused at once: what it waits for is not coming
	// while the fault lasts, and the names held meanwhile are other calls' to use.
	var stuck error
	err := s.waitCommitted(func() int {
		n := 0
		for _, p := range projects {
			pending := s.wal.PendingInProject(namespace, p, barrier)
			if pending == 0 {
				continue
			}
			if f, bad := s.pool.Failing(namespace, p); bad {
				stuck = fmt.Errorf("%d change(s) of %s are not committed and its commits are failing: %s",
					pending, projectKey(namespace, p), f.Cause)
				return 0
			}
			n += pending
		}
		return n
	})
	if stuck != nil {
		return stuck
	}
	return err
}

// waits: own, the looks at the projects named.
func (s *FSGitStorage) awaitLooks(namespace string, projects ...string) {
	for _, p := range projects {
		s.movingMu.Lock()
		looks := s.looks[projectKey(namespace, p)]
		s.movingMu.Unlock()
		if looks != nil {
			looks.Wait()
		}
	}
}
