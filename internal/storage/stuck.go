package storage

// A project whose commits cannot land: its answered changes stay in the write-ahead log and are
// tried until they do. Nothing waits for them but a change that needs them landed, and the only
// thing that gives them up is the removal of the project they belong to.

import (
	"time"
)

// commitsRecovered looks again at a project that was marked dangerous when a commit of it, which
// had been failing, lands.
func (s *FSGitStorage) commitsRecovered(namespace, projectName string) {
	s.log().Info("walworker: commits landing again", "project", projectKey(namespace, projectName))
	if s.State(namespace, projectName) != StateDangerous {
		return
	}
	if _, err := s.DetectDrift(namespace, projectName); err != nil {
		s.log().Warn("project not looked at after its commits recovered",
			"project", projectKey(namespace, projectName), "error", err)
	}
}

// drained reports whether nothing is pending but changes of projects whose commits fail.
func (s *FSGitStorage) drained() bool {
	pending := s.wal.PendingCount()
	if pending == 0 {
		return true
	}
	next := s.wal.NextSeq()
	for _, key := range s.pool.FailingProjects() {
		namespace, projectName := splitProjectKeyLocal(key)
		pending -= s.wal.PendingInProject(namespace, projectName, next)
	}
	return pending <= 0
}

// drain waits, for a pass that reads git history, until the commits that can land have, or the
// bound passes. A project whose commits fail is not waited for.
func (s *FSGitStorage) drain(bound time.Duration) bool {
	deadline := time.Now().Add(bound)
	for {
		if s.drained() {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(walPollInterval)
	}
}

// settleForRemoval is settle for a project that is about to be removed: commits that fail are
// not waited for. giveUp, called once the project is gone, preserves what had not landed in
// lost+found and takes it from the log; resume must be called in every case.
func (s *FSGitStorage) settleForRemoval(namespace, projectName string) (giveUp func() int, resume func(), err error) {
	s.awaitLooks(namespace, projectName)
	barrier := s.wal.NextSeq()
	if err := s.waitCommitted(func() int {
		if _, bad := s.pool.Failing(namespace, projectName); bad {
			return 0
		}
		return s.wal.PendingInProject(namespace, projectName, barrier)
	}); err != nil {
		return nil, func() {}, err
	}
	resume = s.pool.Suspend(namespace, projectName)
	return func() int { return s.giveUp(namespace, projectName) }, resume, nil
}

// giveUp preserves a removed project's uncommitted changes in lost+found. The project must be
// suspended.
func (s *FSGitStorage) giveUp(namespace, projectName string) int {
	n, err := s.pool.Discard(namespace, projectName)
	if err != nil {
		s.log().Error("uncommitted changes of a removed project not all preserved; the rest stay in the log",
			"project", projectKey(namespace, projectName), "preserved", n, "error", err)
	}
	return n
}
