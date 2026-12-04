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
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// vectorQueueSize is how many written files wait for the write path's embedder.
//
// vectorSweepConsecFailLimit stood beside it until 2026-09-08: three consecutive failures
// abandoned a project's pass. It is GONE and is not replaced by another number — a larger
// limit is the same defect with more patience and a smaller one is the same defect sooner.
// What replaces it is a condition the pool holds and the sweep ASKS for (llm.Held), which
// no configuration expresses as a number at all. The decision, and what the count was
// actually deciding on, is progress/2026-09-08-what-the-sweep-stops-on.md §1 and §5.1.
const vectorQueueSize = 256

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
// queue). The goroutine stops when ctx is cancelled or the store is closed; Close waits
// for it. Safe to call multiple times; only the first call starts the worker.
func (s *FSGitStorage) StartVectorWorker(ctx context.Context, interval time.Duration) {
	if !s.VectorConfigured() {
		return
	}
	s.vecWorkerMu.Lock()
	defer s.vecWorkerMu.Unlock()
	if s.closed.Load() || !s.vecWorkerStarted.CompareAndSwap(false, true) {
		return
	}
	ctx, s.vecWorkerStop = context.WithCancel(ctx)
	s.vecWorkerWG.Add(1)
	// pass: held at vector.file, vector.prune
	go func() {
		defer s.vecWorkerWG.Done()
		s.vectorWorkerLoop(ctx, interval)
	}()
}

// endVectorWorker ends the worker's context and returns once the worker has. The store is
// marked closed first, so none is started after.
//
// waits: own, the worker this store started.
func (s *FSGitStorage) endVectorWorker() {
	s.vecWorkerMu.Lock()
	if s.vecWorkerStop != nil {
		s.vecWorkerStop()
	}
	s.vecWorkerMu.Unlock()
	s.vecWorkerWG.Wait()
}

// WaitVectorWorkerStopped blocks until the goroutine StartVectorWorker started has
// returned, or ctx ends first, and reports which. It never starts or cancels the worker
// itself — cancel the context given to StartVectorWorker first — and is a no-op wait (true
// at once) if the worker was never started.
//
// It exists for a caller OUTSIDE this package that owns a directory the worker writes
// into and must remove it once the worker has genuinely stopped, not merely once its
// readiness signal fired (open.md item F): `internal/storage`'s own tests already do this
// by reaching `vecWorkerWG` directly, which an out-of-package caller cannot. Without an
// exported join, `internal/librariansrc/libbench` cancelled the worker's context and
// removed its temp directory in the same breath — os.RemoveAll racing whatever write the
// worker's goroutine was still mid-flight on, the identical "directory not empty" failure
// this package's own tests hit under `-race -count=30` before they started joining it.
//
// waits: own, the worker this store started.
func (s *FSGitStorage) WaitVectorWorkerStopped(ctx context.Context) bool {
	done := make(chan struct{})
	// pass: none, waits for the worker to end
	go func() { s.vecWorkerWG.Wait(); close(done) }()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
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
		// DERIVED, and the derivation lives at the one place that chooses the number:
		// internal/libconfig's vectorSweepInterval. There is no key for it — this is not an
		// operator's dial — and a non-positive interval (what libbench passes) means no
		// ticker at all rather than a default nobody argued.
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
	if cfg := s.currentVecConfig(); cfg != nil {
		s.probeConfigOnce(ctx, cfg)
	}
	// Meet a failing endpoint the way the sweep does (open.md item DL), rather than
	// spending one request plus vectorNarrowAttempts more against it per queued file.
	// The sweep asks llm.Held AFTER a failure, to decide whether to stop the REST of a
	// pass; the write path has no "rest of a pass" — one item is one call — so it asks
	// BEFORE, and the effect is the same: a held endpoint costs this file nothing. The
	// file is left unembedded and requeued exactly as it would be requeued by a project
	// whose pass never reached it, with nothing recorded (not a failure — the endpoint
	// gave no verdict on this content, so the next pass or write hands it in again).
	if cfg := s.currentVecConfig(); cfg != nil {
		if f, holding := endpointHolding(cfg); holding {
			if !s.vecWriteHeldLogged {
				s.vecWriteHeldLogged = true
				s.log().Warn("vector write: the endpoint has stopped serving; queued files will not "+
					"be embedded until it recovers",
					"namespace", item.namespace, "project", item.project, "path", item.path,
					"failing_since", f.Since, "cause", f.Cause)
			}
			return
		}
		s.vecWriteHeldLogged = false
	}
	_, err := s.vectorEmbed(ctx, item.namespace, item.project, item.path, item.content)
	// The write path can change what the index holds between passes, in both directions:
	// an embed that fails leaves one more document out of it, and one that succeeds may
	// be the document that was missing. The fact is re-established here, by the same
	// function a pass concludes with, so it does not sit stale until the next sweep —
	// which on a store whose sweep interval is 0 never comes at all.
	//
	// A SUCCESS on a project that is already whole recounts nothing: there is nothing it
	// could change, and a walk per write is not paid for an answer that cannot move.
	if n, known := s.VectorUnindexed(item.namespace, item.project); known && (err != nil || n > 0) {
		defer s.recountUnindexed(item.namespace, item.project)
	}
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

// recountUnindexed re-establishes a project's shortfall outside a sweep pass, from the
// working tree and the store as they are now.
//
// It is not a second derivation: it is the same count (unindexedIn) over the same corpus
// (walkWorkingTree), written to the same place (concludeVectorPass). What it is not
// allowed to do is invent a conclusion — a project whose first pass has not concluded is
// still building, and the pass in progress is what will say what it left.
func (s *FSGitStorage) recountUnindexed(namespace, projectName string) {
	if _, known := s.VectorUnindexed(namespace, projectName); !known {
		return
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return
	}
	// The pass's own reach is carried through unchanged. This is not a pass: it looked
	// at ONE document, on the write path, and what the last pass never reached is still
	// what it never reached. Writing zero here would tell a reader that a pass which
	// stopped had considered the whole corpus.
	s.concludeVectorPass(namespace, projectName,
		unindexedIn(s.vectorForRead(namespace, projectName), workingTreePaths(projectPath)),
		s.vectorNeverReached(namespace, projectName))
	s.notifyVecProgress()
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
	s.probeConfigOnce(ctx, cfg)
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
		//
		// Readiness is cleared ONLY here, when a store that existed is being thrown
		// away: THAT is what falsifies the previous pass's conclusion (item DI). A
		// project whose store has never existed at all has nothing to falsify — the
		// previous pass's own concludeVectorPass call already recorded the true
		// shortfall, and a pass that has begun does not un-know it merely by
		// starting. Clearing unconditionally here made VectorUnindexed alternate
		// between "still building" (0, false) during every such pass and the real
		// count between passes, on a five-minute clock, forever, for a project
		// that will never finish building.
		if _, statErr := os.Stat(s.vectorPath(namespace, projectName)); statErr == nil {
			s.log().Info("vector index: discarding unreadable/old store to rebuild",
				"namespace", namespace, "project", projectName)
			s.removeVectorFile(namespace, projectName)
			s.vecRebuilds.Add(1)
			s.clearVectorProjectReady(namespace, projectName)
		}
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
	// The corpus, by name, for the shortfall this pass concludes with. Derived from the
	// walk the sweep already did rather than walked again, so the count is over exactly
	// the files this pass considered.
	names := make(map[string]bool, len(files))
	for rel := range files {
		names[rel] = true
	}
	st = s.vectorForRead(namespace, projectName)
	// Anything still in the dispatcher's hands when this sweep returns — a stop on a
	// failure, a cancelled worker — is dropped before it is sent, or aborted if it was.
	sctx, release := context.WithCancel(ctx)
	defer release()

	// EVERY exit from here that is not a cancellation concludes the pass, and this is the
	// only place that decides it (2026-09-02, items X and AJ). Until then only the ordinary
	// end at step 4 concluded: a pass that aborted after consecutive failures, or that
	// discarded a mismatched store, returned in the middle and left WaitVectorReady waiting
	// for a readiness that could never arrive — X, at the cost of two runs and a SIGQUIT.
	//
	// A CANCELLED sweep concludes nothing. A pass ending because the worker is shutting
	// down has established nothing about the index, and a waiter on that same context is
	// ending too.
	// unvisited is this pass's corpus less every document it has CONSIDERED — skipped,
	// handed in, or failed. What is left in it when the pass ends is what the pass never
	// reached, which is the second count the conclusion carries. A pass that walks the
	// whole corpus empties it.
	//
	// It is a second set of the same names rather than a counter because the gone-file
	// case removes a document from the corpus as well as from the walk, and a count would
	// have to be corrected for it in a second place.
	unvisited := make(map[string]bool, len(files))
	for rel := range files {
		unvisited[rel] = true
	}
	// verdictSkipped is the set this pass did not hand in because the endpoint's
	// standing verdict on their exact content already stands (verdictStands, below).
	// They ARE on the record — named, with the endpoint's own refusal text, on the
	// pass that first attempted them — but that pass is not this one, and nothing
	// since has said the set once for a reader who only sees the passes after it
	// (item DP). Reported once here, at the level below a failure: a per-pass line is
	// exactly the noise the skip exists to remove.
	var verdictSkipped []string

	concluded := false
	// notConfiguredLogged bounds the burst a mid-pass configuration clear would
	// otherwise leave in the log: every remaining document in the pass hits
	// errVectorNotConfigured, which is a PROJECT-level fact (the operator changed
	// the configuration) said once, not a per-file failure said once per file
	// (open.md item DR).
	notConfiguredLogged := false
	conclude := func() {
		if concluded || ctx.Err() != nil {
			return
		}
		concluded = true
		if len(verdictSkipped) > 0 {
			s.log().Debug("vector sweep: skipped on the endpoint's standing verdict",
				"namespace", namespace, "project", projectName,
				"count", len(verdictSkipped), "paths", verdictSkipped)
		}
		s.concludeVectorPass(namespace, projectName,
			unindexedIn(s.vectorForRead(namespace, projectName), names), len(unvisited))
		// Broadcast AFTER the state is written, so a waiter woken here observes the
		// concluded state rather than the state one statement before it.
		s.notifyVecProgress()
	}
	defer conclude()

	// failed applies the sweep's failure rule to one file and reports whether the pass
	// stops. Until 2026-09-08 the rule was a count of consecutive failures; it is now the
	// one condition §5.1 of the decision note states, and the sweep does not compute it:
	//
	//	A pass ends early only when the endpoint has stopped serving: the request it
	//	most recently did not serve was sent again and was not served again, and it has
	//	served nothing since.
	//
	// That is the DISPATCHER'S observation, and the dispatcher is the only place it can be
	// made — one pool per role, holding every caller's outcomes, where this sees one
	// project's files. So the sweep ASKS (llm.Held) and reads the answer. Deriving it here
	// from error values would be `manifest/never.md`'s *Shape* twice over: a second
	// derivation of one fact, and the storage layer reaching for a property of a client it
	// does not own.
	//
	// Everything else goes on. A document the endpoint refused, a span the store would not
	// take, a credential that is wrong, a project store that will not open: none of them is
	// the endpoint having stopped, and three of them in a row is three facts about three
	// files and no fact about the fourth. What bounds the repetition instead is content
	// identity — vectorWrite records the endpoint's verdict and the loop below does not
	// hand the same content in again.
	// Declared here, ahead of `failed` below, so that closure can read how many
	// dispatched-but-unwritten files an abort discards (open.md item DJ) — the files
	// still in `held` at the moment it decides to stop, some of which the endpoint may
	// already have served. Nothing about the loop's own order changes; only WHEN the
	// count exists.
	var held []*vectorPending
	failed := func(rel string, eerr error) bool {
		if errors.Is(eerr, vectorindex.ErrModelMismatch) {
			s.removeVectorFile(namespace, projectName)
			s.vecRebuilds.Add(1)
			return true
		}
		if errors.Is(eerr, errVectorNotConfigured) {
			if !notConfiguredLogged {
				notConfiguredLogged = true
				s.log().Warn("vector sweep: configuration cleared mid-pass; the rest of this pass will not embed",
					"namespace", namespace, "project", projectName)
			}
			return false
		}
		s.log().Warn("vector sweep embed failed",
			"namespace", namespace, "project", projectName, "path", rel, "err", eerr)
		f, holding := endpointHolding(cfg)
		if !holding {
			return false
		}
		s.vecSweepAborts.Add(1)
		// The line names what stopped the pass and how much of the project it did not
		// look at. It named a consecutive count until 2026-09-08, which was the one
		// thing about it a reader could not act on: the three files were a different
		// three every pass (the hash skip does not reset a counter, so the rule bit
		// hardest when the index was most complete), and the hundred the pass never
		// reached left no line anywhere. That is open.md's BM.
		// discarded_in_flight is what `held` still carries at this moment — every file
		// already dispatched to the embedder but not yet written, including any the
		// endpoint had already served. `sctx`'s cancellation (this function's own
		// `defer release()`) aborts every one of those requests on the way out, and
		// until now nothing counted them: `vecFailedEmbed` counts only files that
		// reached `vectorWrite`, and a held prefix never does.
		s.log().Warn("vector sweep: the endpoint has stopped serving; this project's pass ends here",
			"namespace", namespace, "project", projectName, "path", rel,
			"failing_since", f.Since, "cause", f.Cause,
			"never_reached", len(unvisited), "discarded_in_flight", len(held))
		return true
	}
	// write commits one held file — waiting for its vectors if they are not in yet —
	// and reports whether the sweep stops.
	write := func(p *vectorPending) bool {
		if _, eerr := s.vectorWrite(sctx, namespace, projectName, p); eerr != nil {
			return failed(p.rel, eerr)
		}
		if st == nil {
			st = s.vectorForRead(namespace, projectName) // now created
		}
		return false
	}
	for rel, content := range files {
		if ctx.Err() != nil {
			return
		}
		s.step("vector.file", namespace, projectName, rel)
		delete(unvisited, rel)
		hash := contentHash(content)
		if st != nil {
			if h, ok, _ := st.FileHash(rel); ok && bytes.Equal(h, hash) {
				continue
			}
		}
		// The endpoint has already answered about exactly this content and its answer
		// was not a vector. The same request would get the same answer, so it is not
		// sent again — the same rule the hash skip above applies to a file the store
		// HOLDS, applied to one it does not. The document stays out of the index and
		// unindexedIn counts it, so nothing about what a caller is told changes; what
		// changes is that the pass stops paying the derived width plus three narrowing
		// attempts for it every five minutes for as long as the file says what it says.
		//
		// A verdict is remembered and a request that was NOT SERVED is not: the record
		// is written only where llm.Served says the endpoint answered (vectorWrite), so
		// a transport failure, a 5xx or the request ceiling leaves nothing here and the
		// next pass hands the document in again.
		if s.verdictStands(namespace, projectName, rel, hash) {
			verdictSkipped = append(verdictSkipped, rel)
			continue
		}
		p, perr := s.vectorSubmit(sctx, namespace, projectName, rel, content)
		if perr != nil {
			if failed(rel, perr) {
				return
			}
			continue
		}
		if p == nil {
			// Gone from the working tree; skipped and counted by vectorSubmit. It is
			// not one of this project's documents any more, so it is not one the
			// index can be short of.
			delete(names, rel)
			continue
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
				s.step("vector.prune", namespace, projectName, p)
				_ = st.DeleteFile(p)
			}
		}
	}

	// 4. This project's pass is over, and it says what it left. On this exit — every file
	// written, every gone path pruned — the shortfall is ordinarily zero, and is not zero
	// when a file failed to embed: a build that ends `112 embedded, 1 failed` is over and
	// is NOT whole, which is the sentence item AJ existed because nothing could say.
	//
	// Broadcast AFTER the state is written, so a waiter woken here observes the completed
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
	conclude()
}

// endpointHolding asks the configured embedder's door whether its endpoint has stopped
// serving, and reads back since when and with what cause.
//
// It is a QUESTION and not a derivation, and that distinction is the whole of why it is
// three lines. The state it reads is the dispatcher's: one pool per role, holding every
// caller's outcomes, which observed that the request it most recently did not serve was
// sent again and not served again and that it has served nothing since. Nothing in this
// package could observe that — a sweep sees one project's files through one embedder and
// would have to infer an endpoint's health from error values, per project, which is a
// second derivation of a fact the pool is the one place that can hold.
//
// # An embedder with no pool is never holding
//
// llm.Held is asked by type assertion, the way llm.Dispatcher and llm.BatchEmbedder are.
// A stand-in embedder in a test binary implements none of it and answers false, so a pass
// behind one never ends early — which is right: there is no endpoint for it to be a fact
// about, and the failures such an embedder produces are the stand-in's own.
func endpointHolding(cfg *VectorIndexConfig) (llm.Failing, bool) {
	if cfg == nil {
		return llm.Failing{}, false
	}
	h, ok := cfg.Embedder.(llm.Held)
	if !ok {
		return llm.Failing{}, false
	}
	return h.Holding()
}

// workingTreeFiles walks a project's working tree and returns a map of
// project-relative paths to file content. Uses the same derivativeWalkSkip*
// predicates as the fulltext index so the corpus is consistent.
func workingTreeFiles(projectPath string) map[string][]byte {
	files := make(map[string][]byte)
	walkWorkingTree(projectPath, func(rel, full string) {
		data, readErr := os.ReadFile(full)
		if readErr != nil {
			return
		}
		files[rel] = data
	})
	return files
}

// workingTreePaths is workingTreeFiles without the contents: the same corpus, named.
//
// It exists because the shortfall a pass concludes with — how many of this project's
// documents the index does not hold — is a question about NAMES, and reading every
// document to count names would be reading the corpus to answer a question about it.
func workingTreePaths(projectPath string) map[string]bool {
	paths := make(map[string]bool)
	walkWorkingTree(projectPath, func(rel, _ string) { paths[rel] = true })
	return paths
}

// walkWorkingTree visits every file of a project's working tree that the derivative
// indexes hold, and is the ONE definition of which files those are. Both collectors above
// use it, so "the corpus" cannot come to mean two things depending on which one is asked —
// and the shortfall is counted over exactly the set the sweep embeds.
// pass: held at vector.file, vector.prune
func walkWorkingTree(projectPath string, visit func(rel, full string)) {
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
		visit(filepath.ToSlash(rel), p)
		return nil
	})
}

// unindexedIn counts the documents of `files` that the chunk index does not hold.
//
// It is the mirror of the sweep's own prune, over the same two sets: the prune asks which
// stored paths the working tree no longer has, and this asks which working-tree paths the
// store does not have. A nil store holds nothing, so every document is missing from it.
//
// It reads NAMES ONLY — no content, no hash comparison. A file whose content changed is
// present in the index (a stale vector, which the next pass re-embeds), and calling it
// missing would make the number mean two things.
func unindexedIn(st *vectorindex.Store, files map[string]bool) int {
	if st == nil {
		return len(files)
	}
	paths, err := st.FilePaths()
	if err != nil {
		// The store could not be read; nothing is established about what it holds, and
		// a guess here would be a number a caller reads as measured.
		return 0
	}
	n := 0
	for p := range files {
		if !paths[p] {
			n++
		}
	}
	return n
}
