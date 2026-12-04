package storage

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/doctime"
	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/recency"
)

// The index repair worker (the 2026-06-04 I1 directive): the fourth periodic
// single-goroutine sweep of the B-26 pattern, beside StartDriftScan and
// StartLostFoundSweep. It keeps each project's derivative index reconciled with
// the truth in the background, NEVER on a query's path.
//
// Detection is last_indexed_commit vs HEAD (decision 2): the index leads git HEAD
// on the write path (the incremental update fires before the async WAL→git
// commit), so the marker is advanced only here — after WaitForWAL has let HEAD
// catch up — to the HEAD the rebuilt index reflects. A missing, corrupt, or
// schema-mismatched store is treated as stale and rebuilt wholesale from
// working-tree bytes (decision 4). The repair runs off the request path; a query
// mid-repair (I2/I3) just sees IndexHealthy=false and uses the fallback.
//
// The HEAD read here uses go-git, which is fine in package storage. The
// internal/storage/index sub-package stays working-tree-bytes-only (go-git-free).

// StartIndexSweep runs an initial reconcile pass, then re-reconciles every project
// every interval, in a single goroutine (so passes never overlap). interval <= 0
// disables the worker. The goroutine stops when ctx is cancelled. Mirrors
// StartLostFoundSweep; the startup wiring runs it after StartupInit so catalogs
// and states are ready.
func (s *FSGitStorage) StartIndexSweep(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		return
	}
	s.idxSweepWG.Add(1)
	// pass: held at index.document, index.settle, index.removal, fixlinks.scan, fixlinks.referrer
	go func() {
		defer s.idxSweepWG.Done()
		s.reconcileAllIndexes()
		s.repairLinks(ctx) // what a move before the last stop still owes
		// CONFIGURED: `storage.index.interval`. The sweep is a safety net under a
		// path that already maintains the index synchronously, so how often the net is
		// checked is a deployment's call. A non-positive value disables it above; there
		// is no number in code to derive.
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				s.reconcileAllIndexes()
				s.repairLinks(ctx)
			case <-s.fixLinksKicks:
				// Post-move fix_links (I3): made by this same goroutine (no new
				// subsystem), delayed only while a reconcile pass above is mid-flight.
				// fixLinks finds referrers via the index when healthy, else
				// truth-scans; it never rewrites from a broken index.
				s.repairLinks(ctx)
			}
		}
	}()
}

// reconcileAllIndexes reconciles every project, each once its own commits have landed (so HEAD
// has caught up to its working tree before the marker is set).
func (s *FSGitStorage) reconcileAllIndexes() {
	// One sweep-run per pass (shoka_index_sweep_runs_total). Distinct from
	// rebuilds: a pass that finds every index current still counts as a run. The
	// fix_links kick drain is a separate select case and does not call this, so
	// kicks never inflate the sweep-run count.
	s.idxSweepRuns.Add(1)
	projects, _ := s.discoverProjects() // leftovers are relocated post-startup, not swept here
	s.whenCaughtUp(walDrainCeilingSweep, projects, func(p projectRef) {
		s.reconcileIndex(p.namespace, p.name)
	})
}

// reconcileIndex brings one project's index up to date with HEAD. It is the unit a
// future user-triggered "reindex this project" action would call. Cheap when the
// marker already equals HEAD (the common case); otherwise a wholesale rebuild from
// working-tree bytes.
func (s *FSGitStorage) reconcileIndex(namespace, projectName string) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return
	}
	head, ok := s.headCommit(namespace, projectName)
	if !ok {
		return // repo unopenable (dangerous): leave the index untouched
	}

	// Reuse the registry's single handle (a second bbolt open of the same file in
	// this process would deadlock on the file lock). nil means no usable handle —
	// the store is missing or corrupt and must be recreated.
	if ix := s.indexForRead(namespace, projectName); ix != nil {
		marker, merr := ix.LastIndexedCommit()
		if merr == nil && marker == head && !lexStatisticsMissing(ix) {
			return // up to date — the cheap no-op fast check
		}
		// A usable handle whose marker lags HEAD: a stale rebuild.
		s.rebuildIndexInto(namespace, projectName, projectPath, head, ix, rebuildStale)
		return
	}

	// Missing or corrupt: discard whatever is on disk, recreate empty, rebuild.
	// indexForRead returns nil for both missing and corrupt, so these collapse to
	// the single "recreated" reason — the index code cannot tell them apart today.
	s.removeIndexFile(namespace, projectName)
	ix, cerr := index.Create(s.indexPath(namespace, projectName), namespace, projectName, recency.KeyLen)
	if cerr != nil {
		s.log().Error("index reconcile: create failed",
			"project", projectKey(namespace, projectName), "error", cerr)
		return
	}
	s.registerIndex(namespace, projectName, ix)
	s.rebuildIndexInto(namespace, projectName, projectPath, head, ix, rebuildRecreated)
}

// lexStatisticsMissing reports an index that holds file records but no BM25 statistics —
// the state every index written before they existed is in, and the state a project is in
// if the statistics were somehow lost while the marker stayed at HEAD.
//
// It is the second staleness signal, beside marker-vs-HEAD, and it exists so that adding
// the statistics did not have to bump CurrentSchemaVersion. A bump would have discarded
// every project's bigram and outbound-link records as well, to re-derive data that was
// never wrong; this asks the question that is actually being asked. A search covers the
// window before the sweep runs by answering from the corpus walk (lexicalStatsFor), so
// the cost of being in this state is latency, not results.
//
// Two O(1)-ish reads, on the sweep's own goroutine, never on a query's path. It errs
// toward rebuilding: an unreadable count or corpus is reported as missing, and a rebuild
// of an index that did not need one is wasted work, not a wrong answer.
func lexStatisticsMissing(ix *index.Index) bool {
	corp, cerr := ix.LexCorpus()
	if cerr != nil {
		return true
	}
	if corp.N > 0 {
		return false
	}
	n, nerr := ix.Count()
	if nerr != nil {
		return true
	}
	// An empty project has no records and no statistics, and needs no rebuild to say so.
	return n > 0
}

// indexRebuildReason labels a repair-sweep rebuild for the
// shoka_index_rebuilds_total{reason} metric. It reflects the branch the rebuild
// was reached through, which is the only reason distinction the index code makes.
type indexRebuildReason int

const (
	rebuildStale     indexRebuildReason = iota // usable handle, marker lagged HEAD
	rebuildRecreated                           // nil handle (missing or corrupt), store recreated
)

// rebuildIndexInto brings the index to what the working tree holds and advances the marker
// to head. It is the repair, and it holds the index's write lock one document at a time.
//
// WHAT IT REPLACED. It used to read the whole tree into two maps and write them in ONE
// bbolt transaction (Index.ReplaceAll), which every writer to the project waited behind for
// as long as the project took to tokenise and write. On 2026-11-23 that was minutes, with a
// write that had already committed unanswered behind it. It also ran for EVERY project whose
// HEAD had moved since the last sweep, which is every project anyone writes to: the marker
// is advanced only here, so a project written once between two sweeps was torn down and
// rebuilt in full to learn that one file differed.
//
// WHAT IT DOES. It reads what the index holds for every document (one read transaction, no
// bigram or term list decoded), walks the working tree, and for each document, under that
// document's own file lock, compares the content etag and the ordering key and the presence
// of its statistics with what is stored. A document that matches is not touched. One that
// differs is put by the same call the write path makes (PutRecord: record and postings in
// one transaction), and a path the index holds that the tree no longer does is deleted by
// the same call a delete makes. Then Index.Settle recounts the corpus counters, a turn at
// a time with writes let in between, and its last transaction sets them, drops the dead
// bucket and records the marker.
//
// WHAT A READER SEES MEANWHILE. Each document is wholly its old self or wholly its new self:
// a put replaces its record and its postings together. A reader mid-repair sees a mix of
// repaired and not-yet-repaired documents, which is exactly what it sees of an index a write
// has just put to: the index is already allowed to lead or lag the tree by a document, and
// the marker, which says the index reflects HEAD, is not advanced until the last document is
// done, so IndexHealthy stays false and the fallback walk answers as it did during the old
// rebuild.
//
// WHAT IT DOES NOT DO. It does not clear a posting that belongs to no document at all (a
// posting with no lex_docs entry). Nothing in this package writes one; ReplaceAll's
// drop-everything would have cleared it, and a store that has one is damaged in a way the
// open path (ErrCorrupt) is what is for. A document whose etag and key match but whose
// stored terms were derived by older tokenising code is not re-derived either: a change to
// the tokeniser is a schema bump, and a bump recreates the store (reconcileIndex).
// pass: held at index.document, index.settle
func (s *FSGitStorage) rebuildIndexInto(namespace, projectName, projectPath, head string, ix *index.Index, reason indexRebuildReason) {
	key := projectKey(namespace, projectName)
	start := time.Now()
	s.log().Info("index reconcile: start", "project", key, "reason", reason.String(), "head", head)
	inv, ierr := ix.Inventory()
	if ierr != nil {
		s.log().Error("index reconcile: read inventory failed", "project", key, "error", ierr)
		return
	}
	var docs, put, deleted, failed int
	seen := make(map[string]struct{}, len(inv))
	werr := filepath.WalkDir(projectPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != projectPath && derivativeWalkSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if derivativeWalkSkipFile(d.Name()) {
			return nil
		}
		rel, relErr := filepath.Rel(projectPath, p)
		if relErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		seen[relSlash] = struct{}{}
		docs++
		s.step("index.document", namespace, projectName, relSlash)
		switch s.reconcileDocument(namespace, projectName, relSlash, p, ix, inv[relSlash]) {
		case reconciledPut:
			put++
			s.idxDocsRewritten.Add(1)
		case reconciledFailed:
			failed++
		}
		return nil
	})
	if werr != nil {
		s.log().Error("index reconcile: walk working tree failed", "project", key, "error", werr)
		return
	}
	for p := range inv {
		if _, ok := seen[p]; ok {
			continue
		}
		s.step("index.removal", namespace, projectName, p)
		full := filepath.Join(projectPath, filepath.FromSlash(p))
		_ = s.locks.WithLock(context.Background(), "", full, func() error {
			// Re-checked under the lock: a write that created the path after the walk
			// passed it has already put its record, and that record is not stale.
			if _, serr := os.Stat(full); serr == nil {
				return nil
			}
			if derr := ix.DeleteRecord(p); derr != nil {
				failed++
				return nil
			}
			deleted++
			return nil
		})
	}
	if failed > 0 {
		// The marker stays where it was, so the next pass looks again. Advancing it over a
		// document that was not repaired would be the one way this could make the index
		// wrong and say it was right.
		s.log().Error("index reconcile: documents not repaired, marker left",
			"project", key, "failed", failed, "documents", docs, "duration", time.Since(start))
		return
	}
	if serr := ix.Settle(head, func() { s.step("index.settle", namespace, projectName, "") }); serr != nil {
		s.log().Error("index reconcile: settle failed", "project", key, "error", serr)
		return
	}
	switch reason {
	case rebuildRecreated:
		s.idxRebuildsRecreated.Add(1)
	default:
		s.idxRebuildsStale.Add(1)
	}
	s.log().Info("index reconcile: done", "project", key, "reason", reason.String(),
		"documents", docs, "rewritten", put, "removed", deleted, "duration", time.Since(start))
}

// IndexDocsRewritten is the cumulative number of documents the repair sweep has had to
// re-derive because the index differed from the tree. A pass over a project whose only
// change is one file adds one.
func (s *FSGitStorage) IndexDocsRewritten() int64 { return s.idxDocsRewritten.Load() }

type reconcileOutcome int

const (
	reconciledSame reconcileOutcome = iota
	reconciledPut
	reconciledFailed
)

func (r indexRebuildReason) String() string {
	if r == rebuildRecreated {
		return "recreated"
	}
	return "stale"
}

// reconcileDocument compares one document with what the index holds for it and rewrites it
// if they differ, under the document's file lock — the lock a write holds across its own
// index update, so the bytes read here are not older than a put that lands after it.
//
// Where the record of landing instants is incomplete, answering for the document walks the
// whole history. That walk is made before the lock is taken; under it the record is only read,
// and what the walk answered stands where the record has nothing.
func (s *FSGitStorage) reconcileDocument(namespace, projectName, rel, full string, ix *index.Index, have index.Stored) reconcileOutcome {
	out := reconciledSame
	var walked time.Time
	var had bool
	s.resolve(document.NewFileRef(rel), doctime.FromTheName, func(p string) (time.Time, bool) {
		walked, had = s.landedAt(namespace, projectName, p)
		return walked, had
	})
	_ = s.locks.WithLock(context.Background(), "", full, func() error {
		data, rerr := os.ReadFile(full)
		if rerr != nil {
			return nil // gone since the walk: the deletion pass or the next sweep sees it
		}
		etag := sha256Hex(data)
		ord := s.resolve(document.NewFileRef(rel), doctime.FromTheName, func(p string) (time.Time, bool) {
			if t, ok := s.landedAsRecorded(namespace, projectName, p); ok {
				return t, true
			}
			return walked, had
		})
		if have.Etag == etag && have.HasLex && have.Order == ord.Key() {
			return nil
		}
		// The statistics come off the same read, by the same derivation the write path
		// uses, and the ordering key comes from the same record through the same module.
		perr := ix.PutRecord(rel, index.IndexRecord{
			Etag:          etag,
			Bigrams:       index.Bigrams(string(data)),
			OutboundLinks: derivedOutboundLinks(rel, data),
		}, lexicalDoc(rel, data, ord))
		if perr != nil {
			s.log().Warn("index reconcile: document not repaired",
				"project", projectKey(namespace, projectName), "path", rel, "error", perr)
			out = reconciledFailed
			return nil
		}
		out = reconciledPut
		return nil
	})
	return out
}

// REFERENCE, not the repair: rebuildIndexInto no longer builds from this. It is what ReplaceAll was
// fed, kept as the oracle the byte-identity pin compares the per-document repair against.
//
// workingTreeIndexRecords walks a project's working tree and derives the full
// index record for every managed file: the content etag (sha256) and the
// full-text bigram set (I2). It reads one file at a time (memory is bounded by the
// accumulating record map, not the whole corpus held at once) and shares the
// derivativeWalkSkip* predicates with SearchFiles and workingTreeContentHashes so
// the index corpus is identical to the fallback's scan corpus by construction.
// Unlike drift's workingTreeContentHashes (which keeps only the hash), this keeps
// the bytes long enough to derive bigrams, then drops them.
// pass: none, a whole record of a tree for the tests that compare an index with it
func workingTreeIndexRecords(projectPath string, orderOf func(rel string) recency.Order) (map[string]index.IndexRecord, map[string]index.LexDoc, error) {
	records := map[string]index.IndexRecord{}
	lex := map[string]index.LexDoc{}
	err := filepath.WalkDir(projectPath, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != projectPath && derivativeWalkSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if derivativeWalkSkipFile(d.Name()) {
			return nil
		}
		rel, relErr := filepath.Rel(projectPath, p)
		if relErr != nil {
			return nil
		}
		data, readErr := os.ReadFile(p)
		if readErr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		// The BM25 statistics come off the same read, by the same derivation the write
		// path uses, and the ordering key comes from the same record through the same
		// module. This is the repair for every way they can go stale: a failed
		// incremental update, a write that bypassed indexPut, a schema bump — and it
		// is what a schema-5 rebuild of a schema-4 store runs.
		doc := lexicalDoc(relSlash, data, orderOf(relSlash))
		records[relSlash] = index.IndexRecord{
			Etag:          sha256Hex(data),
			Bigrams:       index.Bigrams(string(data)),
			OutboundLinks: derivedOutboundLinks(relSlash, data),
		}
		lex[relSlash] = doc
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("index: walk working tree: %w", err)
	}
	return records, lex, nil
}

// headCommit returns the project's HEAD commit hash and whether the repo could be
// opened. An openable repo with no commits yet returns ("", true). An unopenable
// repo (no .git / dangerous) returns ("", false), signalling the caller to skip.
func (s *FSGitStorage) headCommit(namespace, projectName string) (string, bool) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return "", false
	}
	r, oerr := git.PlainOpen(projectPath)
	if oerr != nil {
		return "", false
	}
	ref, herr := r.Head()
	if herr != nil {
		if herr == plumbing.ErrReferenceNotFound {
			return "", true // openable, no commits yet
		}
		return "", false
	}
	return ref.Hash().String(), true
}
