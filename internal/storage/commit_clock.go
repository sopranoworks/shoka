package storage

import "time"

// SetCommitClock installs the clock the commit funnel stamps commits with, or restores
// the real one when f is nil.
//
// It is the ONE seam by which a harness can determine its fixture's document times (the
// 2026-08-21 "zero or one hundred" directive, § 1). Production never calls it, so the
// funnel reads time.Now exactly as it always has; what changes is that a bench building
// the same corpus twice can now make the two builds agree about which of its documents
// is newer than which, instead of leaving that to where a second boundary fell during
// the write burst.
//
// It is deliberately narrow. It does not move the clock for the deleted-log's timestamps,
// the lost+found area's directory names, the change-event stream or the snapshot fanout —
// none of those reaches a ranking, and a clock that displaced all of them would be a
// second, wider thing to reason about.
func (s *FSGitStorage) SetCommitClock(f func() time.Time) {
	s.clockMu.Lock()
	s.commitClock = f
	s.clockMu.Unlock()
}

// commitNow is the instant a landing commit is stamped with.
func (s *FSGitStorage) commitNow() time.Time {
	s.clockMu.RLock()
	f := s.commitClock
	s.clockMu.RUnlock()
	if f != nil {
		return f()
	}
	return time.Now()
}
