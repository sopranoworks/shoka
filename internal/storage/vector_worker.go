package storage

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

const (
	vectorQueueSize            = 256
	vectorSweepConsecFailLimit = 3
)

// vectorWorkItem is a file queued for background vectorization.
type vectorWorkItem struct {
	namespace string
	project   string
	path      string
	content   []byte
}

// StartVectorWorker starts the background vectorization goroutine. It processes
// enqueued items (from the write path) and runs periodic reconciliation sweeps.
// interval <= 0 disables the periodic sweep (items are still processed from the
// queue). The goroutine stops when ctx is cancelled. Safe to call multiple times;
// only the first call starts the worker.
func (s *FSGitStorage) StartVectorWorker(ctx context.Context, interval time.Duration) {
	if !s.VectorConfigured() {
		return
	}
	if !s.vecWorkerStarted.CompareAndSwap(false, true) {
		return
	}
	s.vecWorkerWG.Add(1)
	go func() {
		defer s.vecWorkerWG.Done()
		s.vectorWorkerLoop(ctx, interval)
	}()
}

func (s *FSGitStorage) vectorWorkerLoop(ctx context.Context, interval time.Duration) {
	// Initial reconcile: vectorize all pre-existing project files that have no
	// vector entry yet (mirrors StartIndexSweep's immediate reconcileAllIndexes).
	s.reconcileAllVectors(ctx)
	// Drain items that arrived during the initial reconcile.
	s.drainVectorQueue(ctx)

	var ticker *time.Ticker
	var tickC <-chan time.Time
	if interval > 0 {
		ticker = time.NewTicker(interval)
		defer ticker.Stop()
		tickC = ticker.C
	}

	for {
		select {
		case <-ctx.Done():
			return
		case item := <-s.vecQueue:
			s.processVectorItem(ctx, item)
		case <-tickC:
			s.reconcileAllVectors(ctx)
		}
	}
}

func (s *FSGitStorage) drainVectorQueue(ctx context.Context) {
	for {
		select {
		case item := <-s.vecQueue:
			s.processVectorItem(ctx, item)
		default:
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
}

func (s *FSGitStorage) processVectorItem(ctx context.Context, item vectorWorkItem) {
	if ctx.Err() != nil {
		return
	}
	_, err := s.vectorEmbed(ctx, item.namespace, item.project, item.path, item.content)
	if err != nil {
		if errors.Is(err, vectorindex.ErrModelMismatch) {
			s.removeVectorFile(item.namespace, item.project)
			s.vecRebuilds.Add(1)
			// Broadcast AFTER the discard + counter bump so a waiter woken here
			// observes the completed state. vectorEmbed's deferred notify already
			// fired (on its error return) BEFORE this discard ran, so without this
			// second signal a waitVecProgress waiter watching the rebuilds counter
			// could never wake on the discard — the reason the discard test had to
			// poll a wall-clock deadline (flaky under -race -count=30 load).
			s.notifyVecProgress()
		}
		s.log().Warn("vector embed failed",
			"namespace", item.namespace, "project", item.project,
			"path", item.path, "err", err)
	}
}

// reconcileAllVectors scans all projects and vectorizes any files that are missing
// from the vector index. This is the sweep equivalent of reconcileAllIndexes.
func (s *FSGitStorage) reconcileAllVectors(ctx context.Context) {
	if !s.VectorConfigured() {
		return
	}
	s.vecSweepRuns.Add(1)
	projects, _ := s.discoverProjects()
	for _, p := range projects {
		if ctx.Err() != nil {
			return
		}
		s.reconcileProjectVectors(ctx, p.namespace, p.name)
	}
	// Signal sweep COMPLETION (a full pass finished), distinct from vecSweepRuns
	// (which ticks at the START of the pass). Waiters that need the initial
	// reconcile to have finished — so its working-tree walk cannot race a
	// subsequent write and double-process a file — block on vecSweepsDone.
	s.vecSweepsDone.Add(1)
	s.notifyVecProgress()
}

func (s *FSGitStorage) reconcileProjectVectors(ctx context.Context, namespace, projectName string) {
	cfg := s.currentVecConfig()
	if cfg == nil {
		return
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return
	}

	// 1. Decide whether the existing store must be rebuilt (a changed PROCESS:
	//    schema, chunker rule, maxBytes, model identity, provider, …).
	st := s.vectorForRead(namespace, projectName)
	if st == nil {
		// vectorForRead returns nil for an absent store OR one the current code
		// cannot read (old schema / corrupt). If a file exists on disk it is the
		// latter — discard it so the loop below rebuilds a fresh v2 store (fixes the
		// gap where an ErrSchemaMismatch store was never auto-rebuilt).
		if _, statErr := os.Stat(s.vectorPath(namespace, projectName)); statErr == nil {
			s.log().Info("vector index: discarding unreadable/old store to rebuild",
				"namespace", namespace, "project", projectName)
			s.removeVectorFile(namespace, projectName)
			s.vecRebuilds.Add(1)
		}
		s.clearVectorProjectReady(namespace, projectName)
	} else {
		stored := storedBuildConditions(st)
		cur := s.currentConditions()
		if field, oldV, newV, differs := stored.firstDiff(cur); differs {
			s.log().Warn("vector index rebuild: build condition changed",
				"field", field, "old", oldV, "new", newV,
				"namespace", namespace, "project", projectName)
			s.removeVectorFile(namespace, projectName)
			s.vecRebuilds.Add(1)
			st = nil
			s.clearVectorProjectReady(namespace, projectName)
		}
	}

	// 2. Reconcile files by content hash: (re-)embed only files whose content hash
	//    differs from what is stored (a changed FILE). A rebuild in step 1 leaves
	//    no store, so every file is (re-)embedded.
	//
	// The hand-in and the write are not in step (2026-08-30, "dispatch the work"). A
	// file's chunks are submitted to the embedder's dispatcher and this loop goes on to
	// the next file; a file is written when its vectors are in, in the order the files
	// were submitted. How many files are between the two states is the DISPATCHER's
	// decision — Submit returns when the queue has taken the request and blocks at the
	// door when it is full — so what is held here is what the endpoint's concurrency
	// admits, and no number of this loop's own. Behind an embedder with no dispatcher
	// (a test's stand-in), vectorSubmit embeds synchronously and every pending is ready
	// when it is held, which is the shape this loop had before.
	//
	// Every write, counter, readiness flag and presence check is still made HERE, on this
	// goroutine, one file at a time: the store's bookkeeping did not become concurrent —
	// only the endpoint's work did.
	files := workingTreeFiles(projectPath)
	st = s.vectorForRead(namespace, projectName)
	// Anything still in the dispatcher's hands when this sweep returns — a stop on a
	// failure, a cancelled worker — is dropped before it is sent, or aborted if it was.
	sctx, release := context.WithCancel(ctx)
	defer release()
	consecFail := 0
	// failed applies the sweep's failure rule to one file and reports whether the sweep
	// stops. The rule is the one this loop always had; it is a function because a file
	// can now fail at the hand-in as well as at the write.
	failed := func(rel string, eerr error) bool {
		if errors.Is(eerr, vectorindex.ErrModelMismatch) {
			s.removeVectorFile(namespace, projectName)
			s.vecRebuilds.Add(1)
			return true
		}
		consecFail++
		s.log().Warn("vector sweep embed failed",
			"namespace", namespace, "project", projectName, "path", rel, "err", eerr)
		if consecFail >= vectorSweepConsecFailLimit {
			s.vecSweepAborts.Add(1)
			s.log().Warn("vector sweep: aborting project after consecutive failures",
				"namespace", namespace, "project", projectName, "consecutive", consecFail)
			return true
		}
		return false
	}
	// write commits one held file — waiting for its vectors if they are not in yet —
	// and reports whether the sweep stops.
	write := func(p *vectorPending) bool {
		if _, eerr := s.vectorWrite(sctx, namespace, projectName, p); eerr != nil {
			return failed(p.rel, eerr)
		}
		consecFail = 0
		if st == nil {
			st = s.vectorForRead(namespace, projectName) // now created
		}
		return false
	}
	var held []*vectorPending
	for rel, content := range files {
		if ctx.Err() != nil {
			return
		}
		if st != nil {
			if h, ok, _ := st.FileHash(rel); ok && bytes.Equal(h, contentHash(content)) {
				continue
			}
		}
		p, perr := s.vectorSubmit(sctx, namespace, projectName, rel, content)
		if perr != nil {
			if failed(rel, perr) {
				return
			}
			continue
		}
		if p == nil {
			continue // gone from the working tree; skipped and counted by vectorSubmit
		}
		held = append(held, p)
		// Write whatever is in, oldest first, without waiting on anything: the vectors
		// of the files ahead of this one are usually back by the time the door admits
		// the next, and a file is written the moment they are.
		for len(held) > 0 && held[0].ready() {
			p := held[0]
			held[0] = nil
			held = held[1:]
			if write(p) {
				return
			}
		}
	}
	// Nothing more to hand in: write the rest as each one's vectors arrive.
	for len(held) > 0 {
		if ctx.Err() != nil {
			return
		}
		p := held[0]
		held[0] = nil
		held = held[1:]
		if write(p) {
			return
		}
	}

	// 3. Prune files no longer present.
	if st != nil {
		paths, _ := st.FilePaths()
		for p := range paths {
			if _, exists := files[p]; !exists {
				_ = st.DeleteFile(p)
			}
		}
	}

	// 4. This project's chunk index is complete — hybrid can serve full results.
	s.setVectorProjectReady(namespace, projectName)
	// Broadcast AFTER the flag is set, so a waiter woken here observes the completed
	// state rather than the state one statement before it.
	//
	// IT IS NOT PINNED, and that is stated rather than left to be discovered. Removing
	// this line was applied as a break on 2026-08-30 and NOT NOTICED: without it a waiter
	// still wakes on the very next broadcast — the next file's write, or the notify
	// reconcileAllVectors fires when the whole sweep ends — so what its absence costs is
	// LATENCY on a store with more than one project, and whether that latency is observed
	// at all is a scheduling race between the waiter's re-check and this statement. A test
	// that claimed to catch it would be a test that catches a scheduler.
	//
	// It is kept because it makes the wake depend on this project's own completion instead
	// of on whatever unrelated work happens to notify next, which is the property the
	// waiter's doc claims. Same shape as the second notify after the ErrModelMismatch
	// discard above, whose reason is recorded there.
	s.notifyVecProgress()
}

// workingTreeFiles walks a project's working tree and returns a map of
// project-relative paths to file content. Uses the same derivativeWalkSkip*
// predicates as the fulltext index so the corpus is consistent.
func workingTreeFiles(projectPath string) map[string][]byte {
	files := make(map[string][]byte)
	_ = filepath.WalkDir(projectPath, func(p string, d fs.DirEntry, err error) error {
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
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	return files
}
