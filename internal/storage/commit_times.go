package storage

import (
	"fmt"
	"io"
	"path/filepath"
	"sync"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/sopranoworks/shoka/internal/storage/catalog"
	"github.com/sopranoworks/shoka/internal/storage/wal"
)

// The commit-times record (the 2026-08-15 record-the-commit-time directive).
//
// The librarian's recency signal is "the committer time of the last landed
// commit that changed this path". That instant exists exactly once, in
// commitEntry's hand at commit-land — and used to be discarded from every
// store the read path consults, so LastCommitTimes re-derived it with a git
// history walk once per search, running to EOF whenever any wanted path had
// no commit yet. It is now recorded per live path in the catalog's
// _commit_times bucket at the same funnel that already records the deletion
// instant in the deleted-log, and LastCommitTimes answers with point reads.
//
// Trust model, deliberately the deleted-log's (asymmetry included): the
// record is rebuilt from git when the completeness marker is absent (one
// bounded backfill walk, once per project) and trusted as-is when present.
// It can trail the git objects in two ways — a failed best-effort put
// (counted in ctUpdateFailed) and a commit made outside Shoka's two commit
// funnels (commitEntry, the recovery commit), which is already the drift
// condition the store classifies as corrupted. The remedy is the catalog's
// own: the db is disposable, and a rebuild loses the marker, which forces a
// fresh backfill.

// gitPersistedInstant maps the in-memory commit instant to the value the git
// OBJECT actually carries: git serialises signature times as unix SECONDS, so
// a decoded Committer.When has no sub-second component. The record is a copy
// of the persisted signature, truncated the same way — a nanosecond record
// would order two same-second commits that the git objects tie, and record
// and walk would disagree, which is exactly the second spelling §4 of the
// directive forbids. (The ordering test caught this: it is measured, not
// theoretical.)
func gitPersistedInstant(ts time.Time) time.Time {
	return ts.Truncate(time.Second)
}

// commitTimesApply records one landed commit's effect on the per-path record,
// at the commit-land funnel (beside deletedLogApply). Best-effort exactly like
// the catalog/index/deleted-log hooks: a failure is logged and counted, never
// fails the commit; the path's record stays at its previous value until the
// next landed commit stamps it or a catalog rebuild forces a backfill.
func (s *FSGitStorage) commitTimesApply(e wal.Entry, ts time.Time) {
	ts = gitPersistedInstant(ts)
	cat, err := s.catalogFor(e.Namespace, e.Project)
	if err != nil {
		s.log().Warn("commit-times record unavailable at commit-land",
			"namespace", e.Namespace, "project", e.Project, "op", e.Op, "err", err)
		s.ctUpdateFailed.Add(1)
		return
	}
	var applyErr error
	switch e.Op {
	case "delete":
		applyErr = cat.DropCommitTime(e.Path)
	case "move":
		if derr := cat.DropCommitTime(e.MoveFrom); derr != nil {
			applyErr = derr
		}
		if perr := cat.PutCommitTime(e.Path, ts); perr != nil && applyErr == nil {
			applyErr = perr
		}
	default: // "write"
		applyErr = cat.PutCommitTime(e.Path, ts)
	}
	if applyErr != nil {
		s.log().Warn("commit-times record update failed at commit-land",
			"namespace", e.Namespace, "project", e.Project, "op", e.Op, "path", e.Path, "err", applyErr)
		s.ctUpdateFailed.Add(1)
	}
}

// indexOrderApply moves a landed document's postings to the ordering key its record now
// carries. It is the second of the two writes of that key, and it runs at commit-land
// strictly after commitTimesApply, because what it writes is what commitTimesApply just
// recorded — read back through the one hand-off (orderOf -> LastCommitTimes), so the key
// in the postings is the record's value and not a value computed beside it.
//
// Per op: a WRITE re-keys the path; a MOVE re-keys the DESTINATION (the source's postings
// were deleted outright by indexDelete, and its record was dropped a moment ago); a
// DELETE has no postings left to move. An identical rewrite never reaches here at all —
// commitEntry returns early when the tree does not change — which is exactly why its
// postings do not move.
//
// Best-effort, like every other hook at this funnel: a failure is logged and counted, and
// leaves the document at the key indexPut wrote (its previous landed instant, or
// unlanded) until the next landed commit or a repair sweep. It never fails the commit.
func (s *FSGitStorage) indexOrderApply(e wal.Entry) {
	if e.Op == "delete" {
		return
	}
	ix, err := s.indexFor(e.Namespace, e.Project)
	if err != nil {
		s.log().Warn("index unavailable for ordering key at commit-land",
			"namespace", e.Namespace, "project", e.Project, "path", e.Path, "err", err)
		s.idxUpdateFailedWrite.Add(1)
		return
	}
	// The rule, at the depth a KEY needs: a document whose name carries a date got its
	// key from the name and this changes nothing for it — LexSetOrder sees the same key
	// and moves nothing. Only a document the name cannot place is re-keyed here, from
	// the record commitTimesApply stamped a moment ago.
	ord := s.resolveAsRecorded(e.Namespace, e.Project, e.Path)
	if oerr := ix.LexSetOrder(e.Path, ord.Key()); oerr != nil {
		s.log().Warn("ordering key update failed at commit-land",
			"namespace", e.Namespace, "project", e.Project, "path", e.Path, "err", oerr)
		s.idxUpdateFailedWrite.Add(1)
	}
}

// The recovery commit — the second of the two commit funnels — needs no hook
// of its own: finishRecovery rebuilds the catalog, which drops the
// _commit_times bucket and its completeness marker, so the next
// LastCommitTimes backfills from git and derives the recovery commit's
// instant along with everything else. One mechanism, the deleted-log's
// "rebuilt when absent" shape. (An explicit stamp was tried first and was
// destroyed by that same rebuild moments later — TestRecoveryCommitIsCovered
// pins the mechanism that actually holds.)

// keyedMutex serialises the once-per-project backfill: concurrent first
// searches on one project wait rather than both paying the history walk.
// Entries are never removed — one mutex per project for the process lifetime.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*sync.Mutex
}

func (k *keyedMutex) lock(key string) (unlock func()) {
	k.mu.Lock()
	if k.m == nil {
		k.m = make(map[string]*sync.Mutex)
	}
	l, ok := k.m[key]
	if !ok {
		l = &sync.Mutex{}
		k.m[key] = l
	}
	k.mu.Unlock()
	l.Lock()
	return l.Unlock
}

// backfillCommitTimes derives the whole record set from git — one full-history
// walk, newest-first, first sighting per path — and commits it together with
// the completeness marker in one catalog transaction. It classifies each
// commit's changes with commitTreeChanges (the deleted-log repair's shared
// classifier) so a path whose NEWEST touching commit removed it is decided but
// not recorded: the record covers live paths, mirroring what the land hook
// maintains (a delete drops). Puts are if-absent (catalog.BackfillCommitTimes)
// so a commit landing during the walk keeps its newer stamp.
//
// Cost: what one of today's worst-case searches (any wanted path with no
// commit) already paid — once per project instead of per search. A repo with
// no HEAD yet backfills the empty set and marks complete: every future commit
// stamps its own record.
func (s *FSGitStorage) backfillCommitTimes(namespace, projectName, projectPath string, cat *catalog.Catalog) error {
	unlock := s.ctBackfillMu.lock(projectKey(namespace, projectName))
	defer unlock()
	// A concurrent caller may have finished while this one waited on the lock.
	if done, err := cat.CommitTimesComplete(); err != nil {
		return err
	} else if done {
		return nil
	}
	r, err := git.PlainOpen(projectPath)
	if err != nil {
		return fmt.Errorf("commit-times backfill: open repo: %w", err)
	}
	times := make(map[string]time.Time)
	if _, herr := r.Head(); herr == nil {
		cIter, lerr := r.Log(&git.LogOptions{Order: git.LogOrderCommitterTime})
		if lerr != nil {
			return fmt.Errorf("commit-times backfill: log: %w", lerr)
		}
		defer cIter.Close()
		decided := make(map[string]bool)
		werr := cIter.ForEach(func(c *object.Commit) error {
			s.step("committimes.commit", namespace, projectName, c.Hash.String())
			added, removed, modified, derr := commitTreeChanges(r, c)
			if derr != nil {
				return nil // a commit we cannot diff is skipped, not fatal — the walk's own rule
			}
			when := c.Committer.When
			decide := func(path string, present bool) {
				if path == "" || decided[path] {
					return
				}
				decided[path] = true
				if present {
					times[path] = when // newest-first walk ⇒ first sighting is the latest
				}
			}
			for _, p := range added {
				decide(p, true)
			}
			for _, p := range modified {
				decide(p, true)
			}
			for _, p := range removed {
				decide(p, false) // last touch removed it: not a live path, no record
			}
			return nil
		})
		if werr != nil {
			return fmt.Errorf("commit-times backfill: walk: %w", werr)
		}
	}
	return cat.BackfillCommitTimes(times)
}

// LastCommitTimes returns, for each requested path, the committer time of the
// most recent commit that CHANGED that path — i.e. its last-modified time,
// the librarian's recency signal for prefix-less documents (those without a
// YYYY-MM-DD filename prefix; the librarian prefers the filename date when
// present). Paths with no landed commit (e.g. a write still pending in the
// WAL) are simply absent from the result.
//
// The answer comes from the catalog's per-path commit-times record: one point
// read per path, no git access. When the record's completeness marker is
// absent (a project committed before the record existed, or a rebuilt
// catalog), the record is first backfilled from git — one bounded walk, once
// per project. When the catalog cannot be opened at all, or the backfill or
// record read fails, the answer falls back to the original history walk
// (walkLastCommitTimes): correct and slow, never fast and empty. The read
// path never CREATES a catalog — that is the mutating path's job — so a
// search never writes an @<project>.project.db.
func (s *FSGitStorage) LastCommitTimes(namespace, projectName string, paths []string) (map[string]time.Time, error) {
	if len(paths) == 0 {
		return map[string]time.Time{}, nil
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}
	if cat := s.catalogForRead(namespace, projectName); cat != nil {
		complete, cerr := cat.CommitTimesComplete()
		if cerr == nil && !complete {
			if berr := s.backfillCommitTimes(namespace, projectName, projectPath, cat); berr != nil {
				s.log().Warn("commit-times backfill failed; answering from the history walk",
					"namespace", namespace, "project", projectName, "err", berr)
			} else {
				complete = true
			}
		}
		if complete {
			times, terr := cat.CommitTimes(paths)
			if terr == nil {
				return times, nil
			}
			s.log().Warn("commit-times record read failed; answering from the history walk",
				"namespace", namespace, "project", projectName, "err", terr)
		}
	}
	return walkLastCommitTimes(projectPath, paths)
}

// walkLastCommitTimes is the per-search derivation the record replaces, kept
// as the fallback (and as the independent source the record is asserted
// against in tests): walk the history once in committer-time order (newest
// first) and record the first commit touching each wanted path, stopping
// early once all are found. A wanted path with no commit drives the walk to
// EOF — the cost the record exists to stop paying.
//
// The walk classifies each commit's changes with commitTreeChanges — the SAME
// classifier the backfill and the deleted-log repair use — not with
// c.Stats(). Stats renders a rename as one combined "old => new" name, which
// matches neither path, so the Stats-based walk silently lost a moved
// document's recency until its next edit (measured by
// TestLastCommitTimesMatchesTheWalkOnLivePaths's move fixture; the
// what-a-date-is report's §2 claim that the walk "sees the destination in
// the move commit's stats" was wrong). One classifier, two routes: the
// record and the walk cannot disagree about what a commit changed.
func walkLastCommitTimes(projectPath string, paths []string) (map[string]time.Time, error) {
	out := make(map[string]time.Time, len(paths))
	r, err := git.PlainOpen(projectPath)
	if err != nil {
		return nil, fmt.Errorf("failed to open git repository: %w", err)
	}
	if _, err := r.Head(); err != nil {
		return out, nil // no commits yet — not an error
	}
	want := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		want[filepath.ToSlash(p)] = struct{}{}
	}
	cIter, err := r.Log(&git.LogOptions{Order: git.LogOrderCommitterTime})
	if err != nil {
		return nil, fmt.Errorf("failed to get git log: %w", err)
	}
	defer cIter.Close()
	for len(out) < len(want) {
		c, err := cIter.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to get next commit: %w", err)
		}
		added, removed, modified, derr := commitTreeChanges(r, c)
		if derr != nil {
			continue // a commit we cannot diff is skipped, not fatal
		}
		sight := func(name string) {
			p := filepath.ToSlash(name)
			if _, ok := want[p]; !ok {
				return
			}
			if _, seen := out[p]; !seen {
				out[p] = c.Committer.When // newest-first walk ⇒ first sighting is the latest
			}
		}
		for _, n := range added {
			sight(n)
		}
		for _, n := range modified {
			sight(n)
		}
		// A removal is a change too: asked about a deleted path, the walk
		// answers its deletion commit — the Stats-based walk's behaviour,
		// preserved. (The record instead DROPS deleted paths; search hits are
		// live files, so no consumer asks. The divergence is deliberate and
		// covers only paths that no longer exist.)
		for _, n := range removed {
			sight(n)
		}
	}
	return out, nil
}
