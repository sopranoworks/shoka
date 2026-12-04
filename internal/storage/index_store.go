package storage

import (
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/filelock"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/recency"
)

// The storage-side accessors for the per-project derivative index (the
// 2026-06-04 I1 directive). They mirror catalog_store.go exactly: a lazily-opened
// per-project handle registry, and best-effort indexPut/indexDelete hooks that
// ride the existing per-file lock at the catalog sites and NEVER fail the write.
// A failed index update just leaves the index stale; StartIndexSweep reconciles
// it from the working tree. The index update is strictly additive AFTER the
// authoritative catalog op (the catalog stays first and authoritative).
//
// This file (package storage) may read git for the marker — the go-git-free
// boundary is the internal/storage/index sub-package, not package storage.

// indexPath returns a project's index DB path:
// <base_dir>/<namespace>/@<project>.index.db (the sibling of the catalog's
// @<project>.project.db).
func (s *FSGitStorage) indexPath(namespace, projectName string) string {
	if namespace == "" {
		namespace = "default"
	}
	return filepath.Join(s.baseDir, namespace, "@"+projectName+".index.db")
}

// SetIndexBusyBound sets how long a write to a project's index waits for its turn at the
// index's write transaction before it gives up and leaves the index for the repair sweep.
// Zero or negative waits as long as it takes. The server passes the request timeout it
// applies to a call (librarian.request_timeout), which is the longest the server already
// lets any one call take; the index is derived data, so a write that would outlast it
// answers, with the index stale, rather than not answering.
func (s *FSGitStorage) SetIndexBusyBound(d time.Duration) {
	s.idxBusyBound.Store(int64(d))
	s.idxMu.Lock()
	for _, ix := range s.indexes {
		if ix != nil {
			ix.SetBusyBound(d)
		}
	}
	s.idxMu.Unlock()
}

func (s *FSGitStorage) adoptIndex(ix *index.Index) {
	ix.SetBusyBound(time.Duration(s.idxBusyBound.Load()))
}

// IndexWriteHold is one open index write transaction: whose, doing what, since when.
type IndexWriteHold struct {
	Project string
	Label   string
	Since   time.Time
}

// IndexWriteHolds lists the index write transactions open right now.
func (s *FSGitStorage) IndexWriteHolds() []IndexWriteHold {
	s.idxMu.Lock()
	defer s.idxMu.Unlock()
	var out []IndexWriteHold
	for k, ix := range s.indexes {
		if ix == nil {
			continue
		}
		if h, ok := ix.WriteHeld(); ok {
			out = append(out, IndexWriteHold{Project: k, Label: h.Label, Since: h.Since})
		}
	}
	return out
}

// FileLeases lists the file locks held right now.
func (s *FSGitStorage) FileLeases() []filelock.LeaseInfo { return s.locks.ActiveLeases() }

// A project's index is opened, replaced and closed under that project's own opening lock
// (idxOpen), as its catalog is: idxMu guards only the map and is never held across any of the
// three. An open can wait on a file lock, and a close on the transactions still reading.

func (s *FSGitStorage) cachedIndex(key string) *index.Index {
	s.idxMu.Lock()
	defer s.idxMu.Unlock()
	return s.indexes[key]
}

func (s *FSGitStorage) cacheIndex(key string, ix *index.Index) {
	s.idxMu.Lock()
	defer s.idxMu.Unlock()
	s.adoptIndex(ix)
	s.indexes[key] = ix
}

// takeIndex removes a project's index from the map and returns it, to be closed by the caller,
// which holds the project's opening lock.
func (s *FSGitStorage) takeIndex(key string) *index.Index {
	s.idxMu.Lock()
	defer s.idxMu.Unlock()
	ix := s.indexes[key]
	delete(s.indexes, key)
	return ix
}

// closeIndex closes a project's index, if one is open.
func (s *FSGitStorage) closeIndex(namespace, projectName string) {
	key := projectKey(namespace, projectName)
	unlock := s.idxOpen.lock(key)
	defer unlock()
	if ix := s.takeIndex(key); ix != nil {
		s.step("index.close", namespace, projectName, key)
		if err := ix.Close(); err != nil {
			s.log().Warn("index close failed", "project", key, "err", err)
		}
	}
}

// registerIndex records an already-open index handle, closing any prior handle
// for the key. Used by the repair sweep after a rebuild.
func (s *FSGitStorage) registerIndex(namespace, projectName string, ix *index.Index) {
	key := projectKey(namespace, projectName)
	unlock := s.idxOpen.lock(key)
	defer unlock()
	if old := s.takeIndex(key); old != nil && old != ix {
		_ = old.Close()
	}
	s.cacheIndex(key, ix)
}

// openedIndex returns a project's index, opening the one on disk if none is open. Where that
// open fails, otherwise says what to do instead.
func (s *FSGitStorage) openedIndex(namespace, projectName string, otherwise func(path string, err error) (*index.Index, error)) (*index.Index, error) {
	key := projectKey(namespace, projectName)
	if ix := s.cachedIndex(key); ix != nil {
		return ix, nil
	}
	unlock := s.idxOpen.lock(key)
	defer unlock()
	if ix := s.cachedIndex(key); ix != nil {
		return ix, nil
	}
	p := s.indexPath(namespace, projectName)
	s.step("index.open", namespace, projectName, p)
	ix, err := index.Open(p, recency.KeyLen)
	if err != nil {
		if ix, err = otherwise(p, err); err != nil {
			return nil, err
		}
	}
	s.cacheIndex(key, ix)
	return ix, nil
}

// indexFor returns the open index for a project, opening it (or creating an empty
// one if the DB file does not yet exist) on demand. It is the mutating path's
// accessor, mirroring catalogFor. A corrupt/schema-mismatched DB is an error here
// (the repair sweep rebuilds); the write-path caller treats any error as
// best-effort and never fails the operation on it.
func (s *FSGitStorage) indexFor(namespace, projectName string) (*index.Index, error) {
	return s.openedIndex(namespace, projectName, func(p string, err error) (*index.Index, error) {
		if errors.Is(err, index.ErrNotFound) {
			return index.Create(p, namespace, projectName, recency.KeyLen)
		}
		return nil, err
	})
}

// indexForRead returns the open index for a project without ever creating one.
// Used by IndexHealthy so a health check never writes a .index.db. Returns nil if
// no index is registered and none can be opened.
func (s *FSGitStorage) indexForRead(namespace, projectName string) *index.Index {
	ix, err := s.openedIndex(namespace, projectName, func(_ string, err error) (*index.Index, error) { return nil, err })
	if err != nil {
		return nil
	}
	return ix
}

// indexPut records a write/move-destination in the index. Best-effort: a failure
// is logged + counted but never fails the operation (the working tree, WAL, and
// catalog have already succeeded; the repair sweep reconciles). content is the
// new bytes already in scope at the call site — I2 derives the file's full-text
// bigram set from it here (in addition to the etag), with no change to the three
// call sites (the signature already carried content from I1, decision 5).
//
// The BM25 statistics are derived from the same bytes in the same breath and stored in
// the same transaction, which is the point of putting them here: the document is already
// in memory, already tokenised nowhere else, and a search must not have to read it again.
// A failure here therefore costs the same thing a bigram failure costs — a stale index
// until the sweep — with one difference worth naming: a stale bigram record makes
// SearchFiles scan a file it could have skipped, while stale statistics make BM25 miss
// it. Both are counted in idxUpdateFailedWrite.
func (s *FSGitStorage) indexPut(namespace, projectName, rel string, content []byte, etag string) {
	ix, err := s.indexFor(namespace, projectName)
	if err != nil {
		s.log().Warn("index unavailable for write",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		s.idxUpdateFailedWrite.Add(1)
		return
	}
	// The ordering key the postings are written under is the RECORD's value as it
	// stands — the instant of the document's last landed commit, or unlanded for one
	// that has never landed. It cannot be this write's instant: the commit has not
	// landed yet (the WAL entry was appended a few lines ago and the walworker commits
	// it asynchronously), and inventing an instant beside the record is exactly the
	// second spelling the record exists to prevent. The land funnel re-keys from the
	// record's new value once it has one — see indexOrderApply, which is the second of
	// the two writes.
	//
	// An identical rewrite lands no commit, so the record does not move, so this write
	// puts the postings back exactly where they were and nothing moves either.
	lex := lexicalDoc(rel, content, s.resolveAsRecorded(namespace, projectName, rel))
	if perr := ix.PutRecord(rel, index.IndexRecord{
		Etag:          etag,
		Bigrams:       index.Bigrams(string(content)),
		OutboundLinks: derivedOutboundLinks(rel, content),
	}, lex); perr != nil {
		s.log().Warn("index update failed for write",
			"namespace", namespace, "project", projectName, "path", rel, "err", perr)
		s.idxUpdateFailedWrite.Add(1)
	}
}

// indexDelete removes a path (delete / move-source) from the index. Best-effort,
// mirroring catalogDelete.
func (s *FSGitStorage) indexDelete(namespace, projectName, rel string) {
	ix, err := s.indexFor(namespace, projectName)
	if err != nil {
		s.log().Warn("index unavailable for delete",
			"namespace", namespace, "project", projectName, "path", rel, "err", err)
		s.idxUpdateFailedDelete.Add(1)
		return
	}
	if derr := ix.DeleteRecord(rel); derr != nil {
		s.log().Warn("index delete failed",
			"namespace", namespace, "project", projectName, "path", rel, "err", derr)
		s.idxUpdateFailedDelete.Add(1)
	}
}

// IndexHealthy reports whether a project's derivative index is openable AND
// current with HEAD — the cheap, non-blocking gate I2/I3 will use to choose the
// index fast path over the truth-scan fallback. It is O(1)-ish: a single meta read
// plus a HEAD ref read, never a full scan, and it never blocks on a repair (a
// missing/corrupt/stale/mid-repair index simply returns false, so the caller takes
// the slower-but-correct path).
//
// It errs safe (decision 2): the only inaccuracy is a false NEGATIVE during the
// window after a git commit advances HEAD until the next sweep re-advances the
// marker — the incremental index is in fact current then, but reporting "not
// healthy" only costs a fallback to the correct slow path. It is never
// false-healthy. NO caller uses this in I1; I2 wires the first use.
func (s *FSGitStorage) IndexHealthy(namespace, projectName string) bool {
	ix := s.indexForRead(namespace, projectName)
	if ix == nil {
		return false // missing or corrupt store → not healthy
	}
	marker, err := ix.LastIndexedCommit()
	if err != nil {
		return false
	}
	head, ok := s.headCommit(namespace, projectName)
	if !ok {
		return false // repo unopenable (dangerous)
	}
	return marker == head
}

// IndexCounters returns the index observability counters. updateFailedWrite /
// updateFailedDelete feed shoka_index_update_failed_total{operation}; rebuilds is
// the aggregate repair-sweep rebuild total (the sum of the reason-split counts —
// see IndexRebuildCounters for the per-reason values the metric exports).
func (s *FSGitStorage) IndexCounters() (updateFailedWrite, updateFailedDelete, rebuilds int64) {
	return s.idxUpdateFailedWrite.Load(),
		s.idxUpdateFailedDelete.Load(),
		s.idxRebuildsStale.Load() + s.idxRebuildsRecreated.Load()
}

// IndexRebuildCounters returns the repair-sweep rebuild counts split by reason,
// for shoka_index_rebuilds_total{reason}. "stale" is a marker-mismatch rebuild
// of a still-usable index handle; "recreated" is a rebuild after the handle was
// nil (the store was missing or corrupt and had to be discarded and recreated) —
// the index code does not distinguish missing from corrupt, so the two collapse
// to a single "recreated" reason here.
func (s *FSGitStorage) IndexRebuildCounters() (stale, recreated int64) {
	return s.idxRebuildsStale.Load(), s.idxRebuildsRecreated.Load()
}

// IndexSweepRuns returns the cumulative number of index reconcile passes the
// repair sweep has run, for shoka_index_sweep_runs_total. It is distinct from the
// rebuild counts: a pass that finds every project's index already current still
// counts as a run (the metric shows the worker is alive and how often it reconciles).
func (s *FSGitStorage) IndexSweepRuns() int64 { return s.idxSweepRuns.Load() }

// IndexHealthStates returns each tracked project ("namespace/project") mapped to
// whether its derivative index is currently healthy (open and marker == HEAD), for
// the per-project shoka_index_healthy gauge. Projects are enumerated from AllStates
// (the same source ProjectStates uses); health is read at scrape time via
// IndexHealthy — a bbolt meta read plus a HEAD ref read per project, never a full
// scan, never blocking on a repair. No state is stored.
func (s *FSGitStorage) IndexHealthStates() map[string]bool {
	states := s.AllStates()
	out := make(map[string]bool, len(states))
	for key := range states {
		ns, project := splitProjectKeyLocal(key)
		out[key] = s.IndexHealthy(ns, project)
	}
	return out
}

// removeIndexFile deletes a project's on-disk index DB and drops any registered
// handle. Used by the repair sweep to discard a corrupt store before recreating
// it. Best-effort; a missing file is not an error.
func (s *FSGitStorage) removeIndexFile(namespace, projectName string) {
	s.closeIndex(namespace, projectName)
	if err := os.Remove(s.indexPath(namespace, projectName)); err != nil && !os.IsNotExist(err) {
		s.log().Warn("index file remove failed",
			"namespace", namespace, "project", projectName, "err", err)
	}
}
