package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage/catalog"
	"github.com/sopranoworks/shoka/internal/storage/deletedlog"
	"github.com/sopranoworks/shoka/internal/storage/filelock"
	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/internal/storage/nsregistry"
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/internal/storage/walworker"
	"github.com/sopranoworks/shoka/pkg/reposcaffold"
	"github.com/sopranoworks/shoka/pkg/search"
)

// FSGitStorage implements StorageService with the file system as the ground
// truth and git as a background audit log (the 2026-05-30 storage redesign).
//
// Reads are pure os.ReadFile — no lock, no git. Writes take a per-file lock only
// across the check-and-write critical section, append to a write-ahead log, and
// return immediately; the git commit happens later in a background worker pool.
// The old global s.mu is gone.
type FSGitStorage struct {
	// holdCommit is a TEST SEAM (set only by tests in this package; nil when serving): called at
	// the start of every WAL commit, so a test can hold exactly the window between an
	// acknowledged write or delete and its commit landing.
	holdCommit atomic.Pointer[func(wal.Entry)]
	// passStep is a TEST SEAM (passsteps.go).
	passStep atomic.Pointer[func(stage, namespace, project, item string)]
	// commitBarrierBound overrides commitBarrierDefaultBound (tests only; zero = the default).
	commitBarrierBound time.Duration
	// closed is set when Close begins: a barrier wait gives up instead of waiting for a pool
	// that is being shut down.
	closed atomic.Bool
	// barrierWaiting counts callers inside waitCommitted (an observable for tests).
	barrierWaiting atomic.Int64
	// lfSweepWG tracks the lost+found sweep goroutine, so a test can join it after cancelling.
	lfSweepWG sync.WaitGroup

	baseDir string

	locks         *filelock.Manager
	wal           *wal.Log
	pool          *walworker.Pool
	maxWALEntries int

	// lock-scope: store, memory
	stateMu sync.RWMutex
	states  map[string]ProjectState

	// catalogs holds one open per-project catalog (the 2026-05-30 catalog
	// directive) keyed by "<namespace>/<project>". Catalogs are opened/rebuilt at
	// startup, created on CreateProject, and opened lazily otherwise. The bbolt
	// handles are concurrency-safe; catMu guards only the map.
	// lock-scope: store, memory
	catMu    sync.Mutex
	catalogs map[string]*catalog.Catalog
	// lock-scope: project
	catOpen keyedMutex // each project's opening lock: see catalog_store.go

	// indexes holds one open per-project derivative index (the 2026-06-04 I1
	// directive) keyed by "<namespace>/<project>", at the sibling path
	// <base>/<ns>/<project>.index.db. Like the catalog it is a disposable
	// derivative of the truth, opened lazily and rebuilt by StartIndexSweep when
	// missing/stale/corrupt. The bbolt handles are concurrency-safe; idxMu guards
	// only the map. I1 keeps this store warm but no query reads it yet (the fast
	// path is I2/I3).
	// lock-scope: store, memory
	idxMu   sync.Mutex
	indexes map[string]*index.Index
	// lock-scope: project
	idxOpen keyedMutex // each project's opening lock: see index_store.go

	// deletedLogs holds one open per-project deleted-file log (the 2026-06-18
	// deleted-log directive) keyed by "<namespace>/<project>", at the sibling path
	// <base>/<ns>/<project>.deleted.db. It is a SEPARATE store (not a bucket in the
	// index — keeps the index's present-paths-only invariant), a disposable
	// derivative of git: the commit-land hook keeps it live and a bounded two-trigger
	// repair rebuilds it when absent. dlMu guards only the map; the bbolt handles are
	// concurrency-safe. dlUpdateFailed counts best-effort hook failures (the I1
	// idxUpdateFailed precedent): a failure never fails the commit; repair is the net.
	// lock-scope: store, memory
	dlMu        sync.Mutex
	deletedLogs map[string]*deletedlog.Store
	// lock-scope: project
	dlOpen keyedMutex // each project's opening lock: see deletedlog_store.go
	// dlLocks is each project's deleted-log lock: held for one change to it, or for the one
	// putting in place a rebuild ends with. dlRebuilds, under dlMu, is the rebuilds under way,
	// and dlRebuildSeq names their scratch stores.
	// lock-scope: project
	dlLocks        keyedMutex
	dlRebuilds     map[string]map[*deletedChanges]bool
	dlRebuildSeq   atomic.Uint64
	dlUpdateFailed atomic.Int64

	// Commit-times record (the 2026-08-15 record-the-commit-time directive):
	// the per-live-path landed-commit instant kept in the catalog's
	// _commit_times bucket by the commit-land funnel. ctUpdateFailed counts
	// best-effort hook failures (the dlUpdateFailed precedent): a failure
	// never fails the commit; the path's record stays at its previous value
	// until the next landed commit stamps it or a catalog rebuild forces the
	// backfill (backfillCommitTimes).
	ctUpdateFailed atomic.Int64
	// ctRecordReads counts step 2 of the rule for a document's time: every read of
	// the commit-time record made because a document's NAME could not answer. A
	// corpus whose documents all carry distinct dates in their names searches with
	// this unmoved; one whose names say nothing pays one read per document per
	// search, and no more, because a reference carries what was resolved for it.
	ctRecordReads atomic.Int64

	// Deleted-log tunables (from Options.DeletedLog / config storage.deleted_log).
	// There is deliberately NO interval: repair is lazy on two triggers (log absent;
	// revival-hash-gone), never a background sweep. repairDepth bounds the recent-
	// commit rebuild walk; maxEntries is the FIFO cap.
	deletedLogEnabled     bool
	deletedLogRepairDepth int
	deletedLogMaxEntries  int

	// fixLinksKicks wakes the repair of links after a move (I3). A Move records the
	// repair it owes and does a non-blocking send here (so it stays a pure rename); the
	// StartIndexSweep goroutine makes the repairs owed when woken and after every pass.
	fixLinksKicks chan struct{}

	// Index observability counters: best-effort incremental-update failures and
	// repair-sweep rebuilds. Update failures are surfaced via IndexCounters();
	// rebuilds are split by reason (stale marker vs recreated nil-handle) and
	// surfaced reason-labelled via IndexRebuildCounters(). IndexCounters() still
	// returns their sum as the rebuild total for callers that want the aggregate.
	idxUpdateFailedWrite  atomic.Int64
	idxUpdateFailedDelete atomic.Int64
	idxRebuildsStale      atomic.Int64
	idxRebuildsRecreated  atomic.Int64

	// Index-line class-B: index repair-sweep passes (the 2026-06-05 M2 directive).
	// A plain atomic incremented once per reconcile pass, read on scrape via
	// IndexSweepRuns(). Distinct from rebuilds: a pass that rebuilds nothing still
	// counts (the metric shows the worker is alive and how often it reconciles).
	idxSweepRuns     atomic.Int64
	idxDocsRewritten atomic.Int64 // documents the repair sweep re-derived (IndexDocsRewritten)
	idxBusyBound     atomic.Int64 // SetIndexBusyBound, in nanoseconds

	// I2 content-search fast-path outcome (the 2026-06-05 M2 directive). One add
	// per content-searching query at the engage/fallback decision in SearchFiles —
	// fastpath when the healthy index narrows reads, fallback when no query bigram
	// or an unhealthy/absent index means every file is read. One atomic per query,
	// never per file (the WalkDir loop is untouched). Filename-only searches never
	// reach the decision and are counted in neither. Read via SearchFastpathStats().
	searchFastpath atomic.Int64
	searchFallback atomic.Int64

	// I3 fix_links worker counters (the 2026-06-05 M2 directive). enqueued/dropped
	// split the post-move kick at enqueueFixLinks (a full cap-256 channel drops —
	// the dropped count is the key health signal that link repairs are being lost);
	// this one pair is incremented on the Move (request) path, one atomic per move.
	// The remaining four run on the sweep goroutine that drains the kick: rewrites
	// (successful if_match referrer rewrites), conflicts (VersionConflictError
	// back-offs), and lookupIndex/lookupTruthscan (referrers answered by the index
	// vs the discoverReferrers truth-scan). Read via FixLinks* Source methods.
	fixLinksEnqueued        atomic.Int64
	fixLinksDropped         atomic.Int64
	fixLinksRewrites        atomic.Int64
	fixLinksConflicts       atomic.Int64
	fixLinksLookupIndex     atomic.Int64
	fixLinksLookupTruthscan atomic.Int64

	// lost+found worker counters (the 2026-06-05 M3 directive). sweeps is
	// incremented once per sweepAllProjects pass (initial + each ticker tick),
	// distinct from actions (a pass that acts on nothing still counts) — the
	// sweep-pass analogue of idxSweepRuns. disposed/moved split the two action
	// arms in sweepProject (an untracked file matching shoka.disposable is deleted;
	// otherwise it is relocated to lost+found); the third arm (tracked → untouched)
	// is not an action and is not counted. There is deliberately NO "quarantined"
	// action: the sweep never quarantines — that is the D3 walworker's deposit,
	// already counted as shoka_wal_quarantined_total (M1). skippedCorrupted/
	// skippedDangerous split the healthy-only gate (sweepProject returns without
	// acting on a non-healthy project), labelled by the two non-healthy
	// ProjectStates. Read via LostFound* Source methods.
	lostFoundSweeps           atomic.Int64
	lostFoundDisposed         atomic.Int64
	lostFoundMoved            atomic.Int64
	lostFoundSkippedCorrupted atomic.Int64
	lostFoundSkippedDangerous atomic.Int64

	// Catalog observability counters, surfaced through the metrics Source (§10).
	catUpdateFailedWrite   atomic.Int64
	catUpdateFailedDelete  atomic.Int64
	catInvariantViolations atomic.Int64

	// removeFile is how a delete or a move removes a file; os.Remove outside tests.
	removeFile func(path string) error
	// appendRecord is how a mutation appends its record; s.wal.Append outside tests.
	appendRecord         func(wal.Entry) (uint64, error)
	catRebuildMissing    atomic.Int64
	catRebuildCorrupt    atomic.Int64
	catRebuildSchema     atomic.Int64
	catRebuildUnreadable atomic.Int64

	// lazyRescans counts D1 lazy-rescan-on-corrupted-hit invocations: a write that
	// hit checkWritable's case StateCorrupted and re-ran DetectDrift before deciding
	// (B-25). Observability for the self-extinguishing cost — a healthy project never
	// increments it; a genuinely-corrupted one re-pays per write attempt until
	// recovery clears it. Surfaced via LazyRescanCount().
	lazyRescans atomic.Int64

	// vecStores holds one open per-project vector index keyed by
	// "<namespace>/<project>", at the sibling path <base>/<ns>/<project>.vector.db.
	// Like the fulltext index it is a disposable derivative, opened lazily and
	// rebuilt by the vector sweep when missing/stale/model-changed.
	// lock-scope: store, memory
	vecStoreMu sync.Mutex
	vecStores  map[string]*vectorindex.Store
	// vecOpen is each project's opening lock; vecClosing, the stores a discard has taken out
	// of the map and not yet closed; vecDiscards, how many discards there have been. The last
	// two are under vecStoreMu. See vector_store.go.
	// lock-scope: project
	vecOpen     keyedMutex
	vecClosing  map[string]chan struct{}
	vecDiscards int

	// vecConfig is the injected embedder configuration (nil = vector index disabled).
	// vecMu guards the config pointer; vecDimOnce + vecResolvedDims handle lazy
	// dimension resolution from the first embed response.
	// lock-scope: store, memory
	vecMu           sync.Mutex
	vecConfig       *VectorIndexConfig
	vecDimOnce      sync.Once
	vecResolvedDims int

	// rerankJ is the optional judge that gets the last word on a hybrid ranking
	// (see SetRerankJudge). It is guarded by vecMu because it is part of the same
	// retrieval configuration and is swapped by the same live-reload path that
	// swaps vecConfig, and it is NIL by default: with nothing configured the
	// ranking is the fusion's, exactly as it was before the stage existed.
	rerankJ search.Judge

	// Derived vector settings, recomputed on SetVectorConfig (guarded by vecMu):
	// vecMaxBytes is the request width derived from the configured embedder — what one
	// embedding request carries, not a chunk bound (a chunk is unbounded since
	// 2026-09-06 and is embedded as several indexes when wider);
	// vecPass holds what the last CONCLUDED sweep pass found for each project — that it concluded, which is the
	// migration-degrade path's readiness, and how many of the project's documents the
	// index does not hold; vecIdentityWarned makes the unknown-identity warning fire
	// once.
	vecMaxBytes       int
	vecPass           map[string]vecPassResult
	vecIdentityWarned atomic.Bool
	// vecWriteHeldLogged makes processVectorItem's "the write path met a held endpoint"
	// warning fire once per hold episode rather than once per queued file (open.md item
	// DL): set when a file is skipped because the pool reports the endpoint holding,
	// cleared the next time a file is NOT skipped for that reason, so a later episode
	// warns again. Read and written only from the single vector-worker goroutine.
	vecWriteHeldLogged bool
	// vecEndpoint is WHICH endpoint the current bound was derived against — the subset
	// of the build conditions that describes the backend rather than the process. It is
	// what a limit the endpoint states is remembered under and looked up by
	// (statedbound.go), so a number one server said is never handed to another.
	vecEndpoint endpointIdentity
	// vecVerdict holds, per project, the content hash of every document the ENDPOINT
	// gave a verdict on — it answered, and its answer was about that document rather
	// than a failure to serve it (llm.Served). A document in here is not handed in
	// again until its content changes, so a pass stops paying the narrowing's four
	// requests per unembeddable file every five minutes and pays them once per version
	// of the file (progress/2026-09-08-what-the-sweep-stops-on.md §5.2).
	//
	// It is guarded by vecStoreMu, with vecStores and vecPass, because what invalidates
	// it is what invalidates the store: every discard — a changed build condition
	// (storedBuildConditions.firstDiff), an unreadable store, a model mismatch — goes
	// through removeVectorFile, and a model change on reload goes through
	// discardAllVectorStores. Both drop this with the handle.
	//
	// It is in memory and not in the store's own file, and that is a decision with a
	// cost: a restart forgets it and the first pass after one pays each refusal again.
	// What it buys is the case the record exists for — a project NO document of which
	// can be embedded has no store to write into (and no resolved dimensions to create
	// one with), so a record living in the store would be unavailable exactly where the
	// repetition is worst. A restart is not every five minutes.
	//
	// DECIDED, 2026-09-12 (open.md item DQ): the cost is accepted rather than moved. A
	// home that survives a restart, is per-project, is discarded by whatever discards
	// the store, AND exists for a project with no store is a fourth requirement neither
	// in-memory nor the store's own file meets today — the store's file fails exactly
	// the "no store to write into" case this exists for, and nothing else in the tree
	// is both per-project and restart-durable without being the store. A restart is
	// not every five minutes; paying the narrowing once per restart for the documents
	// that were already unembeddable is the honest form of this record's tradeoff, not
	// a gap to be engineered around with a fourth requirement satisfied by nothing.
	vecVerdict map[string]map[string]string
	// vecCond is the current BuildConditions (Dimensions may be 0 until resolved);
	// vecExtraMeta is its non-Create-owned meta keys, written to a store on Create.
	vecCond      BuildConditions
	vecExtraMeta map[string]string

	// vecQueue is the non-blocking channel the write path enqueues files into for
	// background vectorization.
	vecQueue         chan vectorWorkItem
	vecWorkerStarted atomic.Bool
	// vecWorkerMu makes starting the worker and Close's ending of it one or the other, and
	// holds vecWorkerStop, which ends the context the worker runs under.
	// lock-scope: store, memory
	vecWorkerMu   sync.Mutex
	vecWorkerStop context.CancelFunc

	// holdProbe is a test-only seam: when set, dispatchProbePair calls it between handing the
	// truncation probe in and waiting for its answer. Nil when serving.
	holdProbe atomic.Pointer[func()]

	// vecProbedConfig is the last *VectorIndexConfig probeConfigOnce ran the
	// silent-truncation check (item AD) for, by pointer identity — guarded by vecMu.
	// Read and set only from the vector worker's own goroutine (reconcileProjectVectors,
	// processVectorItem), never from SetVectorConfig's own caller: a first attempt ran
	// the probe from an unawaited goroutine there and raced the worker's concurrent use
	// of the SAME embedder instance.
	vecProbedConfig *VectorIndexConfig

	// Vector index observability counters.
	vecEnqueued           atomic.Int64
	vecDropped            atomic.Int64
	vecEmbedded           atomic.Int64
	vecFailedEmbed        atomic.Int64
	vecUpdateFailedDelete atomic.Int64
	vecRebuilds           atomic.Int64
	vecSweepRuns          atomic.Int64
	vecSweepAborts        atomic.Int64
	// vecEmbedSkippedGone counts embeds skipped because the file vanished from the
	// working tree before the (async) embed ran — the delete/embed ordering-race
	// guard firing (fix-index-delete-race). A queued embed for a since-deleted or
	// moved-away path is dropped instead of resurrecting it as a phantom hit.
	vecEmbedSkippedGone atomic.Int64
	// vecSweepsDone counts COMPLETED reconcile passes (incremented at the end of
	// reconcileAllVectors), as opposed to vecSweepRuns which ticks at the start.
	// Tests wait on this (via the vecProgress signal) to know the initial sweep's
	// working-tree walk has finished before they write, avoiding a double-process
	// race. Not a production metric.
	vecSweepsDone atomic.Int64

	// vecProgress is a broadcast signal fired whenever the vector worker makes an
	// observable counter change (an embed succeeds or fails, or a reconcile sweep
	// pass completes). vecProgressCh is closed-and-replaced on each change under
	// vecProgressMu; a waiter captures the current channel, checks the counter it
	// cares about, and blocks on the channel if not yet satisfied. This lets tests
	// wait on a real signal for worker progress instead of racing a fixed
	// wall-clock deadline against goroutine scheduling under -race -count=30. It
	// carries no production behaviour: the worker's counters and abort semantics
	// are unchanged; this only exposes a synchronisation point.
	// lock-scope: store, memory
	vecProgressMu sync.Mutex
	vecProgressCh chan struct{}

	// notify is the in-process notification center (internal/notify). It may be
	// nil; every call site uses the nil-safe receiver method, so storage never
	// guards it. It is a side-channel: a failure to publish (impossible in the
	// MVP) must never affect a storage operation's outcome.
	notify *notify.Center

	// scopeCleaner removes authorization grants that reference a deleted namespace/
	// project BY NAME (the B-28 cascade cleanup) from the userstore + oauthstore + invite
	// scopes, so re-creating the same name never resurrects old access. It is wired at
	// composition (cmd/shoka) over those sibling stores via SetScopeCleaner; storage
	// only knows the interface, keeping the go-git layer decoupled from the auth stores.
	// nil = no-op (e.g. tests with no user/oauth stores) — DeleteProject/DeleteNamespace
	// then perform only the on-disk removal.
	scopeCleaner ScopeCleaner

	// nsReg is the managed-namespace registry (B-28 ns/proj-management stage A): the
	// EXPLICIT set of namespaces Shoka manages + their managed project names, at
	// <base>/namespaces.db. It is "what should be" — the record that outlives a directory's
	// disappearance, which ListNamespaces returns (the managed set, NOT every subdir) and
	// which stage B's health check compares against on-disk/git reality. Storage-owned
	// (opened here, not injected like userstore/oauthstore) because ListNamespaces /
	// CreateNamespace / DeleteNamespace / Create-/DeleteProject all maintain it.
	nsReg *nsregistry.Registry

	// life orders the creates, deletes, moves, renames and recovery actions on projects and
	// namespaces by the names they act on (decided.go): what such a call reports is decided
	// and acted on holding those names.
	// lock-scope: namespace, held at delete.tree, rename.project, adopt.project
	life lifecycle

	// The special ops (move and the namespace and project renames, B-28) hold the names they
	// act on (life), as the creates, deletes and recovery actions do, so that of two of
	// them on one name the second sees what the first did. A special op is the ONLY thing permitted to move
	// the established <ns>/<project> layout, and only under its fence: the op journals its
	// intent (auto-recovered on interruption) and the target keys are fenced in the sets below
	// (moving holds project keys; movingNs holds whole namespaces for a namespace rename,
	// which fences the namespace as a whole rather than enumerating-and-marking each project,
	// which would race a concurrent project create). Both are consulted by checkWritable to
	// refuse writes with the retriable ErrProjectMoving for the op's (short, serialized)
	// duration.
	// lock-scope: store, memory
	movingMu sync.Mutex
	moving   map[string]bool
	movingNs map[string]bool
	// writing counts the file changes inside each project, and looks the looks at its files
	// under way (presence.go). Both under movingMu.
	writing map[string]int
	looks   map[string]*sync.WaitGroup

	// commitClock is what the commit funnel reads for the instant it stamps on a
	// commit and records as the document's ordering key. Nil — the only value
	// production ever has — means time.Now.
	//
	// It exists because that instant REACHES A RANKING DECISION and nothing else can
	// pin it (the 2026-08-21 "zero or one hundred" directive, § 1). A document's
	// ordering key is this value truncated to the second (recency.At), and the
	// librarian's same-day tie-break compares the same record, so which of two
	// documents is "newer" is decided by where a second boundary happened to fall
	// while the corpus was being written. For the product that is correct and is the
	// feature: a document's recency IS when its commit landed. For a FIXTURE it means
	// the corpus's recency structure is drawn fresh on every build, and a bench that
	// cannot fix its fixture's document times cannot be compared with itself.
	//
	// Read under clockMu because the funnel runs on the WAL worker's goroutines while
	// a harness installs the clock from the test's.
	// lock-scope: store, memory
	clockMu     sync.RWMutex
	commitClock func() time.Time

	// identityDefaults is the configured single-user identity + agent fallback
	// used to author commits (the 2026-06-01 identity-config directive). The
	// per-request agent declaration arrives on the write's context; this is the
	// floor it resolves against. PROVISIONAL — see internal/identity (B-28).
	identityDefaults identity.Defaults

	changeHandler ChangeHandler
	logger        *slog.Logger

	// relocWG tracks the non-blocking leftover-relocation goroutine StartupInit
	// spawns (D4 / B-38.1). It is deliberately NOT awaited on the synchronous
	// startup gate — that would undo the D4 §4 property (listener-startup latency
	// must not include a whole-tree move). It is awaited only by Close (clean
	// shutdown: an object awaits its own in-flight goroutine before tearing down)
	// and by in-package tests, which use it to wait for the relocation deposit to
	// finish before t.TempDir() cleanup runs (B-42 — closes the teardown race
	// where RemoveAll caught a mid-deposit lost+found directory non-empty).
	relocWG sync.WaitGroup

	// idxSweepWG tracks the StartIndexSweep goroutine so it can be joined after its
	// context is cancelled. Like relocWG (B-42), in-package tests await it before
	// t.TempDir() cleanup runs, closing the teardown race where RemoveAll caught
	// the sweep goroutine mid-fixLinks writing into the project repo ("directory
	// not empty"). It is deliberately NOT awaited by Close: unlike the finite
	// relocation goroutine, the sweep goroutine only exits when its context is
	// cancelled, and production's periodic sweeps (drift/lost+found/index) are all
	// fire-and-forget past ctx cancel — awaiting this in Close would require an
	// ordering guarantee (cancel-before-Close) the current shutdown path does not
	// make, and could deadlock. The test owns the cancel+join.
	idxSweepWG sync.WaitGroup

	// vecWorkerWG tracks the StartVectorWorker goroutine, for exactly the reason
	// idxSweepWG tracks the sweep and on exactly the same terms (2026-08-09). The vector
	// worker writes into the project repo — it embeds and stores chunks — so a test whose
	// t.TempDir() cleanup runs while it is mid-write sees RemoveAll fail with "directory
	// not empty". That is what TestVector_WriteEnqueuesAndWorkerProcesses hit under
	// -race -count=30: cancel() only SIGNALS the loop, and nothing joined it.
	//
	// Unlike the sweep, it is ended and awaited by Close: the worker writes into stores Close
	// closes, and runs under a context Close can end, so waiting needs no cancel from outside.
	vecWorkerWG sync.WaitGroup
}

// Options carries the storage-redesign tunables (§12). Zero values take the
// component packages' defaults.
type Options struct {
	FileLock      filelock.Config
	WALMaxEntries int
	WALWorker     walworker.Config
	// NotifyCenter is the in-process notification center events are published
	// to on successful mutations. It may be nil; storage tolerates that (the
	// hooks become no-ops).
	NotifyCenter *notify.Center

	// Identity is the configured single-user identity + agent fallback used to
	// author commits. Zero-valued fields fall back to safe built-in defaults so
	// storage constructed without identity (e.g. in tests) still produces an
	// intentional author. PROVISIONAL — see internal/identity (B-28).
	Identity identity.Defaults

	// DeletedLog carries the deleted-file log tunables (config storage.deleted_log).
	// The zero value is a sensible default-on store (see deletedLogDefaults).
	DeletedLog DeletedLogOptions
}

// DeletedLogOptions configures the per-project deleted-file log. Enabled is a
// pointer so the zero value (nil) means "default on" — storage built without
// config (e.g. tests) gets a live deleted-log; the config layer passes an explicit
// value. RepairDepth bounds the recent-commit repair walk; MaxEntries is the FIFO
// cap. There is no interval — repair is lazy (two triggers), never a sweep.
type DeletedLogOptions struct {
	Enabled     *bool
	RepairDepth int
	MaxEntries  int
}

// deletedLogDefaults resolves unset deleted-log tunables to the directive's
// defaults (enabled true, repair_depth 50, max_entries 1000). A nil Enabled or a
// non-positive RepairDepth/MaxEntries means "unset"; the config layer applies its
// own defaults too, so this only guards storage built without config (e.g. tests).
func deletedLogDefaults(o DeletedLogOptions) (enabled bool, repairDepth, maxEntries int) {
	enabled = o.Enabled == nil || *o.Enabled
	repairDepth = o.RepairDepth
	if repairDepth <= 0 {
		repairDepth = 50
	}
	maxEntries = o.MaxEntries
	if maxEntries <= 0 {
		maxEntries = 1000
	}
	return enabled, repairDepth, maxEntries
}

// ChangeEvent describes a successful mutation, delivered to a registered handler
// after the background git commit lands.
type ChangeEvent struct {
	// Event is one of eight, and the list is the webhook contract's event types:
	// file_written | file_deleted | file_moved | project_created | project_deleted |
	// project_moved | project_renamed | namespace_renamed.
	Event      string
	Namespace  string
	Project    string
	Path       string
	CommitHash string
	Timestamp  time.Time
	// OldNamespace/OldProject are where the thing was BEFORE, for the three events that
	// relocate one: project_moved sets both, project_renamed sets both (the namespace
	// is unchanged and stated anyway, because "from" is an address and not a delta),
	// and namespace_renamed sets OldNamespace alone. Namespace/Project hold the new
	// location in every case. They reach the delivered webhook body — see
	// webhookEventFor in cmd/shoka — because where something was is the one question
	// a relocation event exists to answer.
	OldNamespace string
	OldProject   string
}

// ChangeHandler receives ChangeEvents after a successful mutation. It must not
// block (e.g. it should fan out to webhooks asynchronously).
type ChangeHandler func(ChangeEvent)

// Typed errors returned by the write path. Callers (and the MCP tool layer in
// §8) distinguish them to produce the structured {reason} responses.
var (
	// ErrProjectDangerous means the project's .git is unreadable/absent.
	ErrProjectDangerous = errors.New("project is in dangerous state: git repository is unreadable")
	// ErrProjectNotFound means the mutation targeted a project that has no git
	// repository — it was never created (CreateProject git-inits). Without this the
	// write path silently half-creates a project (the B-37 phantom); the guard in
	// checkWritable refuses such ops before any side-effect.
	ErrProjectNotFound = errors.New("project not found: no git repository at the target path")
	// ErrProjectCorrupted means the working tree drifted from git HEAD outside
	// the redesign's write path (hand-edit, git pull, another tool).
	ErrProjectCorrupted = errors.New("project is in corrupted state: working tree has uncommitted drift")
	// ErrWriteDisabled means the project's pending changes in the WAL have reached the threshold.
	ErrWriteDisabled = errors.New("writes are disabled: write-ahead log is full")
	// ErrProjectMoving means the project is being moved, renamed or deleted right now — or its
	// namespace is being renamed (B-28 move + ns/proj rename). It is transient and RETRIABLE:
	// the op is a brief, serialized special op, after which a retry finds the project writable,
	// or gone from this name.
	ErrProjectMoving = errors.New("project is being moved, renamed or deleted; retry shortly")
)

// VersionConflictError is returned by writes/deletes when the caller's expected
// value (if_match) does not match the file's current etag. Current is the
// current etag (sha256 of the file's content right now).
type VersionConflictError struct {
	Expected string
	Current  string
}

func (e *VersionConflictError) Error() string {
	return fmt.Sprintf("etag conflict: expected %q but current etag is %q", e.Expected, e.Current)
}

// SetChangeHandler registers a handler invoked after successful writes, deletes,
// and project creation.
func (s *FSGitStorage) SetChangeHandler(h ChangeHandler) { s.changeHandler = h }

// SetRerankJudge installs (or, with nil, removes) the judge that gets the last word
// on a hybrid ranking. It is the LAST stage of the ranking — each half, then MMR,
// then RRF, then this — because a reranker modifies a settled candidate list rather
// than selecting one, and it is the only stage that costs a model round-trip.
//
// cmd/shoka installs one here at startup, from librarian.rerank_url (d3e2213,
// cmd/shoka/main.go). It is installed on the STORE and not on any one tool, because
// re-ranking is a stage of the ranking rather than something a caller does with a
// result: search_files in hybrid mode and ask_the_librarian rank the same corpus
// through the same judge and cannot be made to rank it differently. The librarian
// used to own a cross-encoder and rerank its own hits after receiving them; it does
// not, and pkg/librarian is now only the client.
//
// It is ABSENT by default, and absent means absent: a deployment that names no
// rerank_provider and no rerank_url has no judge, the owner installs nil, and
// search.rerank returns the fused order untouched. That is the shipped behaviour and a
// supported configuration, not a degraded one.
//
// Any llm.Ranker satisfies search.Judge; the interface is declared in
// pkg/search because the dependency cannot run the other way (Anchor 4,
// internal/archlint/pkg_module_boundary_test.go).
func (s *FSGitStorage) SetRerankJudge(j search.Judge) {
	s.vecMu.Lock()
	s.rerankJ = j
	s.vecMu.Unlock()
}

// rerankJudge reads the installed judge, or nil.
func (s *FSGitStorage) rerankJudge() search.Judge {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	return s.rerankJ
}

// RerankJudgeInstalled reports whether a judge is installed. It ANSWERS; it does not hand
// the judge out.
//
// It exists because "did the reload install one" is a question about this store, and the
// store is the only thing that can answer it — the alternative was for a caller to hold
// the judge and compare it to nil, which is exactly the shape internal/libconfig and
// internal/archlint's Anchor-7 rules exist to remove. A bool crosses; a judge does not.
func (s *FSGitStorage) RerankJudgeInstalled() bool {
	s.vecMu.Lock()
	defer s.vecMu.Unlock()
	return s.rerankJ != nil
}

// SetLogger attaches a structured logger.
func (s *FSGitStorage) SetLogger(l *slog.Logger) { s.logger = l }

// Logger returns the configured logger, or a discard logger if none is set.
func (s *FSGitStorage) Logger() *slog.Logger {
	if s.logger == nil {
		return slog.New(slog.DiscardHandler)
	}
	return s.logger
}

func (s *FSGitStorage) log() *slog.Logger { return s.Logger() }

func (s *FSGitStorage) emit(ev ChangeEvent) {
	s.log().Info("git change committed",
		"event", ev.Event,
		"namespace", ev.Namespace,
		"project", ev.Project,
		"path", ev.Path,
		"commit", ev.CommitHash,
	)
	if s.changeHandler != nil {
		s.changeHandler(ev)
	}
}

// NewFSGitStorage creates storage with default tunables.
func NewFSGitStorage(baseDir string) (*FSGitStorage, error) {
	return NewFSGitStorageWithOptions(baseDir, Options{})
}

// NewFSGitStorageWithOptions creates storage and starts the lock reaper and the
// background commit worker pool. Any entries already in the WAL (from a previous
// run) are drained on startup.
func NewFSGitStorageWithOptions(baseDir string, opts Options) (*FSGitStorage, error) {
	absBaseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("failed to get absolute path for base directory: %w", err)
	}
	if err := os.MkdirAll(absBaseDir, 0o755); err != nil {
		return nil, fmt.Errorf("failed to create base directory: %w", err)
	}

	w, err := wal.Open(absBaseDir)
	if err != nil {
		return nil, fmt.Errorf("failed to open WAL: %w", err)
	}

	// Managed-namespace registry (stage A): a storage-owned sibling bbolt store at
	// <base>/namespaces.db. Opened here so ListNamespaces/Create/Delete can consult the
	// MANAGED set from the moment storage exists; the one-time rescue-adopt + the always-
	// managed `default` are seeded in StartupInit (which captures registry-emptiness first).
	nsReg, err := nsregistry.Open(filepath.Join(absBaseDir, "namespaces.db"))
	if err != nil {
		return nil, fmt.Errorf("failed to open namespace registry: %w", err)
	}

	maxWAL := opts.WALMaxEntries
	if maxWAL <= 0 {
		maxWAL = 1000
	}

	s := &FSGitStorage{
		baseDir:          absBaseDir,
		locks:            filelock.NewManager(opts.FileLock),
		wal:              w,
		maxWALEntries:    maxWAL,
		states:           make(map[string]ProjectState),
		catalogs:         make(map[string]*catalog.Catalog),
		indexes:          make(map[string]*index.Index),
		deletedLogs:      make(map[string]*deletedlog.Store),
		dlRebuilds:       make(map[string]map[*deletedChanges]bool),
		vecStores:        make(map[string]*vectorindex.Store),
		vecClosing:       make(map[string]chan struct{}),
		vecPass:          make(map[string]vecPassResult),
		vecVerdict:       make(map[string]map[string]string),
		vecQueue:         make(chan vectorWorkItem, vectorQueueSize),
		vecProgressCh:    make(chan struct{}),
		fixLinksKicks:    make(chan struct{}, 1),
		notify:           opts.NotifyCenter,
		nsReg:            nsReg,
		moving:           make(map[string]bool),
		movingNs:         make(map[string]bool),
		writing:          make(map[string]int),
		looks:            make(map[string]*sync.WaitGroup),
		identityDefaults: withIdentityFallback(opts.Identity),
	}
	s.deletedLogEnabled, s.deletedLogRepairDepth, s.deletedLogMaxEntries = deletedLogDefaults(opts.DeletedLog)
	opts.WALWorker.Recovered = s.commitsRecovered
	// Whatever a rebuild that never finished left: this process has none under way.
	if err := os.RemoveAll(s.rebuildScratch()); err != nil {
		s.log().Warn("deleted-log rebuild scratch not cleared", "err", err)
	}
	s.pool = walworker.NewPool(w, s.commitEntry, s.quarantineEntry, opts.WALWorker)
	return s, nil
}

// withIdentityFallback fills empty identity defaults with safe built-ins, so
// storage built without an Identity (e.g. in tests, or an old config) still
// produces an intentional, non-environmental commit author.
func withIdentityFallback(d identity.Defaults) identity.Defaults {
	if d.UserName == "" {
		d.UserName = "Shoka Operator"
	}
	if d.UserEmail == "" {
		d.UserEmail = "operator@shoka.local"
	}
	if d.AgentName == "" {
		d.AgentName = "shoka-agent"
	}
	return d
}

// Close stops the worker pool and lock reaper. WAL files on disk are preserved.
//
// waits: own, the goroutines this store started.
func (s *FSGitStorage) Close() error {
	s.closed.Store(true)
	// Await the non-blocking leftover-relocation goroutine (B-42) before tearing
	// anything down: an object's Close should not return while a goroutine it
	// spawned is still depositing into lost+found. This is the shutdown side of
	// relocWG — production gains a clean shutdown (it rides cmd/shoka/main.go's
	// existing `defer s.Close()`); the startup gate is unaffected.
	s.relocWG.Wait()
	// End the vector worker and wait for it: it reads files under their locks and writes the
	// vector stores, both closed below.
	s.endVectorWorker()
	if s.pool != nil {
		// waits: wide, every commit under way; because the store is closing.
		_ = s.pool.Shutdown(30 * time.Second)
	}
	if s.locks != nil {
		s.locks.Stop()
	}
	if s.wal != nil {
		_ = s.wal.Close()
	}
	s.catMu.Lock()
	for key, c := range s.catalogs {
		if c != nil {
			if err := c.Close(); err != nil {
				s.log().Warn("catalog close failed", "project", key, "err", err)
			}
		}
		delete(s.catalogs, key)
	}
	s.catMu.Unlock()
	for _, key := range openKeys(&s.idxMu, s.indexes) {
		s.closeIndex(splitProjectKeyLocal(key))
	}
	for _, key := range openKeys(&s.dlMu, s.deletedLogs) {
		s.evictDeletedLogHandle(splitProjectKeyLocal(key))
	}
	s.vecStoreMu.Lock()
	for key, st := range s.vecStores {
		if st != nil {
			if err := st.Close(); err != nil {
				s.log().Warn("vector index close failed", "project", key, "err", err)
			}
		}
		delete(s.vecStores, key)
	}
	s.vecStoreMu.Unlock()
	if s.nsReg != nil {
		if err := s.nsReg.Close(); err != nil {
			s.log().Warn("namespace registry close failed", "err", err)
		}
	}
	return nil
}

// openKeys is the keys of a map of open handles as it is now.
func openKeys[H any](mu *sync.Mutex, m map[string]H) []string {
	mu.Lock()
	defer mu.Unlock()
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}

func projectKey(namespace, projectName string) string { return namespace + "/" + projectName }

func (s *FSGitStorage) getProjectPath(namespace, projectName string) (string, error) {
	// Path resolution + name validation are the shared reposcaffold primitive
	// (promoted 2026-07-22): default the namespace, validate both segments the
	// same GitHub-style way, and join under baseDir. Same defaulting, same error
	// strings, same join as the hand-rolled version this replaced.
	return reposcaffold.ProjectPath(s.baseDir, namespace, projectName)
}

// ProjectPath returns the absolute working-tree path of a project, validating
// the namespace/project names the same way the read/write paths do. It is the
// authorized root the ask_the_librarian guard confines reads to (B-73); it does
// not require the project to exist.
func (s *FSGitStorage) ProjectPath(namespace, projectName string) (string, error) {
	return s.getProjectPath(namespace, projectName)
}

// relWithin validates path traversal and returns the slash-relative path.
func relWithin(projectPath, path string) (string, string, error) {
	fullPath := filepath.Join(projectPath, path)
	rel, err := filepath.Rel(projectPath, fullPath)
	if filepath.IsAbs(path) || err != nil || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") {
		return "", "", fmt.Errorf("invalid file path: %s", path)
	}
	return fullPath, filepath.ToSlash(rel), nil
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// CreateProject initializes a new project directory and a Git repository within
// it. It is the legacy non-ctx entry point (used widely by tests and any caller
// without a sender to declare); it delegates to CreateProjectCtx with a
// background context, so the resulting project.create event dispatches to every
// subscriber. The write-path handlers (web/MCP) use CreateProjectCtx to carry a
// sender so the creator is not notified of its own project.create.
func (s *FSGitStorage) CreateProject(namespace, projectName string) error {
	_, err := s.CreateProjectCtx(context.Background(), namespace, projectName)
	return err
}

// CreateProjectCtx is CreateProject carrying a context so a sender identity (the
// originating /ws/ui connection or MCP session) flows to the project.create
// notification, excluding the originator from its own event (2026-06-01
// sender-exclusion directive). A context with no sender (the CreateProject
// wrapper) dispatches to all subscribers, preserving prior behaviour. created is
// true when this call made the project and false when it found it there.
func (s *FSGitStorage) CreateProjectCtx(ctx context.Context, namespace, projectName string) (created bool, err error) {
	// Normalize the namespace-omitted entry point to the default namespace up front, so the
	// path, catalog, managed registry, and notification all agree on "default" (the registry
	// key must be non-empty; getProjectPath already normalizes the path the same way).
	if namespace == "" {
		namespace = DefaultNamespace
	}
	created, err = s.createProjectLocked(namespace, projectName)
	if err != nil || !created {
		// Re-creating an existing project is not a user-visible mutation: nothing is published.
		return false, err
	}
	// Notification center: a genuine new project was created. The ctx-borne sender excludes the
	// creator from its own project.create. Published with no name held.
	s.notify.NotifyFrom(notify.SenderFrom(ctx), "project.create", namespace+"/"+projectName, "")
	s.emit(ChangeEvent{
		Event:     "project_created",
		Namespace: namespace,
		Project:   projectName,
		Timestamp: time.Now(),
	})
	return true, nil
}

// createProjectLocked decides, holding the project's name, whether the project is there, and makes it if not.
func (s *FSGitStorage) createProjectLocked(namespace, projectName string) (bool, error) {
	projectPath, err := s.getProjectPath(namespace, projectName) // validates names
	if err != nil {
		return false, err
	}
	unlock, err := s.lockForChange(aProject(namespace, projectName))
	if err != nil {
		return false, fmt.Errorf("cannot create project %s/%s: %w", namespace, projectName, err)
	}
	defer unlock()
	// The decision is this look, taken under the lock. git's own refusal of a second init is not
	// one: PlainInit reads HEAD and writes it in two steps, so two creates inside it can both win.
	existed := reposcaffold.HasGitRepo(projectPath)
	s.decided("create_project", namespace+"/"+projectName)
	// Directory creation + git init are the shared reposcaffold primitive
	// (promoted 2026-07-22). Options{} ⇒ non-bare, go-git's default HEAD, no
	// extra config, 0o755 — byte-identical to the hand-rolled MkdirAll+PlainInit
	// this replaced. Shoka never receives git pushes (mutations flow through its
	// WAL/commit path), so unlike GitCote it needs no default-branch or
	// receive.denyCurrentBranch option.
	res, err := reposcaffold.Create(s.baseDir, namespace, projectName, reposcaffold.Options{})
	if err != nil {
		return false, err
	}
	if res.AlreadyExisted && !existed {
		// Nothing that creates under the lock can have done this, so say neither word.
		return false, fmt.Errorf("a repository appeared at %s/%s while it was being created; retry", namespace, projectName)
	}
	if res.AlreadyExisted {
		// The managed record must still be consistent (B-28 stage A): ensure the project
		// (and its parent namespace) are registered as managed even on this path.
		return false, s.registerManagedProject(namespace, projectName)
	}
	s.setState(namespace, projectName, StateHealthy)
	// Catalog (§5.5): the new project gets a catalog DB. catalogFor opens it if a
	// stale DB somehow exists, else creates it. Failure here is a hard failure for
	// create_project — the project directory and git repo are left for the
	// operator to clean up (consistent with "surface the inconsistent state").
	if _, cerr := s.catalogFor(namespace, projectName); cerr != nil {
		s.log().Error("catalog create failed for new project",
			"namespace", namespace, "project", projectName, "err", cerr)
		return false, fmt.Errorf("create catalog: %w", cerr)
	}
	// Managed registry (B-28 stage A): record the project under its namespace, auto-
	// registering the parent namespace if absent (decision 5 — the safety-net path; the
	// primary route is explicit CreateNamespace via the management UI). Like the catalog
	// above this is part of bringing the project under management, so a failure fails the
	// create (the project would otherwise exist on disk but not in the managed set).
	if rerr := s.registerManagedProject(namespace, projectName); rerr != nil {
		return false, rerr
	}
	return !existed, nil
}

// WriteFile writes content with no optimistic-concurrency check.
func (s *FSGitStorage) WriteFile(namespace, projectName, path, content string) error {
	_, err := s.write(context.Background(), "", namespace, projectName, path, content, nil)
	return err
}

// WriteFileVersioned writes with optimistic locking. A non-empty expectedVersion
// must equal the file's current etag (sha256 of its content) or a
// *VersionConflictError is returned. Returns the new etag.
func (s *FSGitStorage) WriteFileVersioned(namespace, projectName, path, content, expectedVersion string) (string, error) {
	return s.write(context.Background(), "", namespace, projectName, path, content, ifMatchPtr(expectedVersion))
}

// Write is the redesign's write entry point (used by the §8 tool layer). ifMatch
// nil skips the check; non-nil requires the current etag to equal *ifMatch.
func (s *FSGitStorage) Write(ctx context.Context, sessionID, namespace, projectName, path, content string, ifMatch *string) (string, error) {
	return s.write(ctx, sessionID, namespace, projectName, path, content, ifMatch)
}

// Create writes a file only where there is none, decided under the lock it writes under; a file
// already there is a *VersionConflictError carrying its etag.
func (s *FSGitStorage) Create(ctx context.Context, sessionID, namespace, projectName, path, content string) (string, error) {
	out, err := s.writeTransformed(ctx, sessionID, namespace, projectName, path, nil, requireAbsent, false, "",
		func(_ []byte) ([]byte, error) { return []byte(content), nil })
	return out.ETag, err
}

// filePresence is what a write requires of the path it writes to.
type filePresence int

const (
	eitherWay       filePresence = iota // the file is made or replaced
	requireExisting                     // an edit of a file that is there
	requireAbsent                       // the making of a file that is not
)

// WriteReporting is Write returning what it did: whether the path held a file, and whether that
// file already held these bytes, both read under the per-file lock the write is made under.
func (s *FSGitStorage) WriteReporting(ctx context.Context, sessionID, namespace, projectName, path, content string, ifMatch *string) (WriteOutcome, error) {
	return s.writeTransformed(ctx, sessionID, namespace, projectName, path, ifMatch, eitherWay, false, "",
		func(_ []byte) ([]byte, error) { return []byte(content), nil })
}

func ifMatchPtr(expected string) *string {
	if expected == "" {
		return nil
	}
	return &expected
}

func (s *FSGitStorage) write(ctx context.Context, sessionID, namespace, projectName, path, content string, ifMatch *string) (string, error) {
	// A plain whole-file write is the identity transform: the new bytes are the
	// caller's content, regardless of the file's current bytes.
	out, err := s.WriteReporting(ctx, sessionID, namespace, projectName, path, content, ifMatch)
	return out.ETag, err
}

// wantsFile refuses a path that cannot be a file: a directory, or a path under a file. A path
// where there is nothing yet passes.
func wantsFile(path string) error {
	fi, err := os.Stat(path)
	switch {
	case errors.Is(err, syscall.ENOTDIR):
		return ErrThroughFile
	case err == nil && fi.IsDir():
		return ErrIsDirectory
	}
	return nil
}

// writeTransformed is the shared read-modify-write critical section behind write()
// (whole-file replace) and the B-36 partial-edit ops AppendToFile / PatchFile.
// Under the per-file lock it reads the file's current faithful bytes, enforces
// if_match against their etag, hands them to transform to compute the new bytes
// (transform may return a typed error — e.g. *MatchError — to abort with no
// write), writes the result atomically, appends ONE ordinary "write" WAL entry
// (so the background worker makes one faithful commit), updates the catalog, and
// publishes the file.write NOTIFY. transform always sees the SERVER's bytes, so
// for a partial edit the only LLM-mediated bytes are whatever it splices in. No
// new lock, WAL op, commit branch, or NOTIFY kind: append/patch are, to every
// observer, just file writes.
func (s *FSGitStorage) writeTransformed(ctx context.Context, sessionID, namespace, projectName, path string, ifMatch *string, presence filePresence, keepIfSame bool, subject string, transform func(current []byte) ([]byte, error)) (WriteOutcome, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return WriteOutcome{}, err
	}
	fullPath, rel, err := relWithin(projectPath, path)
	if err != nil {
		return WriteOutcome{}, err
	}
	// A call that writes only where the content differs may find nothing to write, which a
	// project that refuses writes can still answer; its refusal waits for that look.
	unwritable := s.checkWritable(namespace, projectName)
	if unwritable != nil && (!keepIfSame || s.State(namespace, projectName) == StateDangerous) {
		return WriteOutcome{}, unwritable
	}
	s.decided("checked", namespace+"/"+projectName+"/"+rel)
	kept := false

	var newEtag string
	var out WriteOutcome
	lockErr := s.locks.WithLock(ctx, sessionID, fullPath, func() error {
		leave, err := s.enterWrite(namespace, projectName)
		if err != nil {
			return err
		}
		defer leave()
		if err := wantsFile(fullPath); err != nil {
			return err
		}
		current, readErr := os.ReadFile(fullPath) // current is empty if absent
		// keepIfSame (restore): a file that already holds what would be written is left alone,
		// whatever if_match says, since nothing is overwritten.
		if keepIfSame {
			if same, terr := transform(current); terr == nil && readErr == nil && bytes.Equal(current, same) {
				out.Existed, out.Unchanged, kept = true, true, true
				newEtag = sha256Hex(current)
				s.decided("write", namespace+"/"+projectName+"/"+rel)
				return nil
			}
			if unwritable != nil {
				return unwritable
			}
		}
		// requireExisting (append_to_file): an edit op must not bring a file into
		// existence — creation is write_file's job (and its allowlist gate). An
		// append to an absent path is a typed error that writes nothing. The check
		// is inside the per-file lock, so it cannot race a concurrent create.
		if presence == requireExisting && os.IsNotExist(readErr) {
			return ErrFileNotFound
		}
		// What cannot be read cannot be put back.
		if readErr != nil && !os.IsNotExist(readErr) {
			return fmt.Errorf("failed to read file before write: %w", readErr)
		}
		currentEtag := sha256Hex(current)
		if ifMatch != nil && *ifMatch != currentEtag {
			return &VersionConflictError{Expected: *ifMatch, Current: currentEtag}
		}
		if presence == requireAbsent && readErr == nil {
			return &VersionConflictError{Current: currentEtag}
		}
		newContent, terr := transform(current)
		if terr != nil {
			return terr
		}
		// What this write is going to have done, from the bytes read under this lock. A write of
		// the bytes already there is still made: its commit is what brings a file git does not
		// hold back under it.
		out.Existed = readErr == nil
		out.Unchanged = out.Existed && bytes.Equal(current, newContent)
		s.decided("write", namespace+"/"+projectName+"/"+rel)
		// Parent-create + atomic write run under the directory-scoped lock (B-48):
		// it serialises this MkdirAll+create against a concurrent empty-dir reaper
		// on the same parent, closing the MkdirAll→CreateTemp window so the reaper
		// can never delete the directory between its creation and the file landing
		// in it. The dir-lock is INNER to the per-file lock already held here
		// (file-outer, dir-inner — the deadlock-free order; see WithDirLock).
		var held before
		if werr := s.locks.WithDirLock(ctx, sessionID, filepath.Dir(fullPath), func() error {
			held = heldBefore(projectPath, fullPath, rel, current, out.Existed)
			if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
				return fmt.Errorf("failed to create directories for file: %w", err)
			}
			if err := atomicWriteFile(fullPath, newContent); err != nil {
				return fmt.Errorf("failed to write file: %w", err)
			}
			return nil
		}); werr != nil {
			return werr
		}
		newEtag = sha256Hex(newContent)
		id := identity.Resolve(ctx, s.identityDefaults)
		if _, err := s.record(wal.Entry{
			Namespace:    namespace,
			Project:      projectName,
			Path:         rel,
			Op:           "write",
			Content:      newContent,
			UserName:     id.UserName,
			UserEmail:    id.UserEmail,
			AgentName:    id.AgentName,
			WorkerID:     id.WorkerID,
			AuthorIsUser: id.AuthorIsUser,
			Subject:      subject,
		}); err != nil {
			return s.undone(ctx, sessionID, "failed to append to WAL", "the file was not written", err, held)
		}
		// Catalog update (working tree → WAL → catalog, §5.1). Best-effort: it
		// never fails the write, since the working tree and WAL already succeeded.
		s.catalogPut(namespace, projectName, rel, newEtag, len(newContent), fullPath)
		// Index update (I1): strictly after the authoritative catalog op, equally
		// best-effort, under the same lock. A failure leaves the index stale for
		// the repair sweep; it never fails the write.
		s.indexPut(namespace, projectName, rel, newContent, newEtag)
		// Vector index: enqueue for async background embedding. Non-blocking:
		// if the queue is full the item is dropped (the sweep catches it later).
		s.vectorEnqueue(namespace, projectName, rel, newContent)
		return nil
	})
	if lockErr != nil {
		return WriteOutcome{}, lockErr
	}
	if kept {
		out.ETag = newEtag
		return out, nil
	}
	s.pool.Notify()
	// Notification center: publish only on success, after the write is durable
	// (atomic file write + WAL append committed under the lock). rel is the
	// cleaned within-project path, matching the WAL record. The ctx-borne sender
	// (the originating /ws/ui connection or MCP session) is passed so the center
	// does not echo this write back to its originator (2026-06-01 directive).
	s.notify.NotifyFrom(notify.SenderFrom(ctx), "file.write", namespace+"/"+projectName, rel)
	out.ETag = newEtag
	return out, nil
}

// ReadFile reads the content of a file from a project. No lock, no git access.
func (s *FSGitStorage) ReadFile(namespace, projectName, path string) (string, error) {
	content, _, err := s.ReadFileWithETag(namespace, projectName, path)
	return content, err
}

// ReadFileWithETag reads a file and returns its content and etag (sha256 of the
// content). It takes no lock and never touches git. Dangerous projects are
// refused.
func (s *FSGitStorage) ReadFileWithETag(namespace, projectName, path string) (string, string, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return "", "", err
	}
	if s.State(namespace, projectName) == StateDangerous {
		return "", "", ErrProjectDangerous
	}
	fullPath, rel, err := relWithin(projectPath, path)
	if err != nil {
		return "", "", err
	}
	content, err := os.ReadFile(fullPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Not found in the working tree. Consult the catalog (cold path only):
			// if the catalog claims this path exists, the core invariant is broken
			// (catalog membership must imply working-tree presence). Surface it as
			// a warning + metric + notify event, but still return not-found to the
			// caller (§5.4 / design-log §6.1). Never creates a catalog on a read.
			if c := s.catalogForRead(namespace, projectName); c != nil {
				if s.claimedWithoutFile(c, rel, fullPath) {
					s.log().Warn("catalog invariant violation: catalog has path but working tree does not",
						"namespace", namespace, "project", projectName, "path", rel)
					s.catInvariantViolations.Add(1)
					s.notify.Notify("catalog.invariant_violation", namespace+"/"+projectName, rel)
				}
			}
		}
		return "", "", fmt.Errorf("failed to read file: %w", err)
	}
	return string(content), sha256Hex(content), nil
}

// StatModTime returns the working-tree filesystem modification time of a single
// file (os.Stat().ModTime()) — the same inode mtime that ListFiles reports via
// fs.DirEntry.Info(). It takes no lock and never touches git, so it reflects the
// latest write immediately rather than waiting for the background commit. The
// missing-file and other os.Stat errors are returned to the caller, not masked.
func (s *FSGitStorage) StatModTime(namespace, projectName, path string) (time.Time, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return time.Time{}, err
	}
	fullPath, _, err := relWithin(projectPath, path)
	if err != nil {
		return time.Time{}, err
	}
	info, err := os.Stat(fullPath)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to stat file: %w", err)
	}
	return info.ModTime(), nil
}

// ListProjects returns a list of project names within a namespace.
func (s *FSGitStorage) ListProjects(namespace string) ([]string, error) {
	// Per-namespace enumeration is the shared reposcaffold primitive (promoted
	// 2026-07-22): default+validate the namespace, os.ReadDir the namespace dir,
	// and keep the dir && non-dot && has-.git entries in lexicographic order.
	// This still agrees with discoverProjects's classifyProjectEntry (the B-31
	// single-predicate invariant): both decide "is this a project" through the
	// same reposcaffold.HasGitRepo git check plus the identical dir/dot rule, so
	// the UI/MCP listing can never diverge from discovery.
	return reposcaffold.ListProjects(s.baseDir, namespace)
}

// DeleteFile deletes a file with no optimistic-concurrency check.
func (s *FSGitStorage) DeleteFile(namespace, projectName, path string) error {
	_, err := s.deleteFile(context.Background(), "", namespace, projectName, path, nil)
	return err
}

// DeleteFileVersioned deletes with optimistic locking (see WriteFileVersioned).
func (s *FSGitStorage) DeleteFileVersioned(namespace, projectName, path, expectedVersion string) (string, error) {
	return s.deleteFile(context.Background(), "", namespace, projectName, path, ifMatchPtr(expectedVersion))
}

// Delete is the redesign's delete entry point (used by the §8 tool layer).
func (s *FSGitStorage) Delete(ctx context.Context, sessionID, namespace, projectName, path string, ifMatch *string) error {
	_, err := s.deleteFile(ctx, sessionID, namespace, projectName, path, ifMatch)
	return err
}

// removeAndRecord removes a file and then records the removal; the caller holds the per-file
// lock. The order is that way round because a record is carried out whatever became of the disk:
// the background commit, or the next start after a crash, removes the path from the repository.
// So nothing is recorded until the file is gone. A removal that fails leaves nothing behind; a
// record that cannot be appended puts the file back.
//
// A crash between the removal and the record leaves the file gone, and the repository and the
// catalog still holding it: at the next start the project is corrupted, with the path listed as
// deleted, and the operator accepts the removal or restores the file. A crash after the record
// is finished at the next start: the log is committed and the catalog rebuilt.
func (s *FSGitStorage) removeAndRecord(ctx context.Context, sessionID, namespace, projectName, rel, fullPath string, content []byte) error {
	if err := s.remove(fullPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("failed to remove file from disk: %w", err)
	}
	id := identity.Resolve(ctx, s.identityDefaults)
	if _, err := s.record(wal.Entry{
		Namespace:    namespace,
		Project:      projectName,
		Path:         rel,
		Op:           "delete",
		UserName:     id.UserName,
		UserEmail:    id.UserEmail,
		AgentName:    id.AgentName,
		WorkerID:     id.WorkerID,
		AuthorIsUser: id.AuthorIsUser,
	}); err != nil {
		return s.undone(ctx, sessionID, "failed to append to WAL", "the file was not deleted", err,
			before{full: fullPath, rel: rel, existed: true, content: content})
	}
	// The catalog, the search index and the vectors let go of the path. Best-effort.
	s.catalogDelete(namespace, projectName, rel)
	s.indexDelete(namespace, projectName, rel)
	s.vectorDelete(namespace, projectName, rel)
	return nil
}

func (s *FSGitStorage) record(e wal.Entry) (uint64, error) {
	if s.appendRecord != nil {
		return s.appendRecord(e)
	}
	return s.wal.Append(e)
}

func (s *FSGitStorage) remove(path string) error {
	if s.removeFile != nil {
		return s.removeFile(path)
	}
	return os.Remove(path)
}

// claimedWithoutFile reports whether the catalog claims a path that has no file while no change
// to it is under way. It never waits: with the file's lock held the answer is no.
func (s *FSGitStorage) claimedWithoutFile(c *catalog.Catalog, rel, fullPath string) bool {
	if had, err := c.HasFile(rel); err != nil || !had {
		return false
	}
	claimed := false
	s.locks.TryLook(fullPath, func() {
		if had, err := c.HasFile(rel); err != nil || !had {
			return
		}
		_, serr := os.Lstat(fullPath)
		claimed = errors.Is(serr, os.ErrNotExist)
	})
	return claimed
}

func (s *FSGitStorage) deleteFile(ctx context.Context, sessionID, namespace, projectName, path string, ifMatch *string) (string, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return "", err
	}
	fullPath, rel, err := relWithin(projectPath, path)
	if err != nil {
		return "", err
	}
	if err := s.checkWritable(namespace, projectName); err != nil {
		return "", err
	}
	s.decided("checked", namespace+"/"+projectName+"/"+rel)

	lockErr := s.locks.WithLock(ctx, sessionID, fullPath, func() error {
		leave, err := s.enterWrite(namespace, projectName)
		if err != nil {
			return err
		}
		defer leave()
		// A delete takes a file. A path that is not there, one that runs through a file, and a
		// directory are refusals, decided inside the per-file lock (so they cannot race a concurrent
		// create) and before anything is removed or recorded: the WAL record of a delete
		// removes whatever the repository holds at that path, so it must name a file.
		fi, serr := os.Lstat(fullPath)
		switch {
		case errors.Is(serr, os.ErrNotExist), errors.Is(serr, syscall.ENOTDIR):
			return ErrFileNotFound
		case serr != nil:
			return fmt.Errorf("failed to stat file before delete: %w", serr)
		case fi.IsDir():
			return ErrIsDirectory
		}
		// The bytes are held so that a removal that cannot then be recorded can be undone.
		current, rerr := os.ReadFile(fullPath)
		if rerr != nil {
			return fmt.Errorf("failed to read file before delete: %w", rerr)
		}
		currentEtag := sha256Hex(current)
		if ifMatch != nil && *ifMatch != currentEtag {
			return &VersionConflictError{Expected: *ifMatch, Current: currentEtag}
		}
		if err := s.removeAndRecord(ctx, sessionID, namespace, projectName, rel, fullPath, current); err != nil {
			return err
		}
		// One-level empty-parent reap (B-48): the delete may have emptied the
		// parent directory; reclaim it on the spot — one level only, rm semantics,
		// dir-locked. The dir-lock is INNER to the per-file lock held here
		// (file-outer, dir-inner). If the parent still holds other files the reap
		// is a no-op (ENOTEMPTY); if removing it empties the grandparent, that is
		// reaped only by a later operation or the sweep backstop (no chain ascent).
		s.reapEmptyDir(ctx, sessionID, projectPath, filepath.Dir(fullPath))
		return nil
	})
	if lockErr != nil {
		return "", lockErr
	}
	s.pool.Notify()
	// Notification center: publish only on success. rel is the cleaned
	// within-project path, matching the WAL record. The ctx-borne sender is
	// passed so the originator is not notified of its own delete (2026-06-01).
	s.notify.NotifyFrom(notify.SenderFrom(ctx), "file.delete", namespace+"/"+projectName, rel)
	return "", nil
}

// checkWritable rejects writes when the project is corrupted/dangerous or the
// WAL is full.
func (s *FSGitStorage) checkWritable(namespace, projectName string) error {
	// A project being moved/renamed — or any project under a namespace being renamed — is
	// briefly fenced (B-28 move + ns/proj rename): refuse writes with a retriable error for
	// the op's (short, serialized) duration.
	if s.isMoving(namespace, projectName) || s.isMovingNs(namespace) {
		return ErrProjectMoving
	}
	switch s.State(namespace, projectName) {
	case StateDangerous:
		return ErrProjectDangerous
	case StateCorrupted:
		// B-25 (D1): the in-memory corrupted state may merely be stale. An operator
		// can reconcile drift out-of-band (commit the working tree by hand — exactly
		// how this project's own directives/reports are placed), after which the tree
		// matches the catalog but nothing has re-run DetectDrift, so honest writes
		// keep being refused with reason=corrupted until the next rescan/restart. Look
		// again before refusing: re-run drift detection, then proceed iff the project
		// is now genuinely healthy.
		//
		// This recomputes TRUTH, not success. If the bytes actually diverge from the
		// catalog (an operator content-edit behind Shoka's back), DetectDrift reports
		// Modified, the state stays corrupted, and the write is still (correctly)
		// refused — the operator's path then is recovery (RepairTrackedChanges), not a
		// write that papers over a real divergence.
		//
		// No deadlock: this branch holds no lock (State() RLocked and released before
		// the switch body), DetectDrift takes no file lock, and the per-file lock is
		// taken only after checkWritable returns; setState is stateMu-guarded. Cost is
		// self-extinguishing — paid only on the corrupted branch, and the first clean
		// rescan flips the project to healthy so subsequent writes hit case
		// StateHealthy and skip it.
		s.lazyRescans.Add(1)
		_, _ = s.DetectDrift(namespace, projectName)
		switch s.State(namespace, projectName) {
		case StateDangerous:
			return ErrProjectDangerous
		case StateHealthy:
			// Genuinely healthy now: fall through to the repo-less / WAL-full guards
			// below and allow the write.
		default:
			return ErrProjectCorrupted
		}
	}
	// A mutation may only touch a real, git-backed project. CreateProject git-inits,
	// so a legitimate project always has a repo; a repo-less path is "not a project".
	// Without this, a write to a never-created project is silently accepted and
	// half-creates one — a working-tree dir, a per-project .db, and an un-committable
	// WAL entry the worker loops on forever (the B-37 phantom). checkWritable is the
	// single gate every mutation (write/delete/append/patch/move) funnels through, and
	// it runs before any side-effect, so the half-project is never born. The state
	// switch above stays first, so a KNOWN dangerous/corrupted project keeps its own
	// reason; only a never-seen repo-less path reports not-found.
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return err
	}
	if !hasGitRepo(projectPath) {
		return ErrProjectNotFound
	}
	if s.wal.ProjectCount(namespace, projectName) >= s.maxWALEntries {
		return ErrWriteDisabled
	}
	return nil
}

// atomicWriteFile writes data to a temp file in the same directory and renames
// it into place, so a reader never sees a partially-written file.
func atomicWriteFile(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-write-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// ListFiles returns a list of files in a project path (non-recursive).
// ListFiles returns the non-recursive listing of a project path: the entry
// names (directories carry a trailing "/") and a parallel map of each entry's
// working-tree modification time (os.Stat().ModTime()). The map is keyed by the
// same display name that appears in the returned slice. An entry that vanishes
// between the directory scan and its stat (fs.DirEntry.Info error) is omitted
// from both the slice and the map (§4.3 of the modified_at directive).
func (s *FSGitStorage) ListFiles(namespace, projectName, path string) ([]string, map[string]time.Time, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, nil, err
	}
	if s.State(namespace, projectName) == StateDangerous {
		return nil, nil, ErrProjectDangerous
	}
	searchPath := filepath.Join(projectPath, path)
	relSearch, err := filepath.Rel(projectPath, searchPath)
	if err != nil || (relSearch != "." && (strings.HasPrefix(relSearch, "..") || strings.HasPrefix(relSearch, "/"))) {
		return nil, nil, fmt.Errorf("invalid search path: %s", path)
	}

	// Listing is sourced from the catalog — the set of files Shoka manages — so
	// working-tree noise (.DS_Store, .claude/, …) never appears (§5.3). Each
	// entry's modified_at, by contrast, is the live working-tree mtime: this
	// keeps it byte-identical with read_summary and the shipped 2026-05-30
	// modified-at contract, whose tests are non-negotiable. (This refines §5.3,
	// which would have sourced modified_at from the catalog.)
	cat, err := s.catalogFor(namespace, projectName)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open catalog: %w", err)
	}
	catEntries, subdirs, err := cat.List(path)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list catalog: %w", err)
	}

	files := []string{}
	modTimes := make(map[string]time.Time, len(catEntries)+len(subdirs))
	add := func(display, name string) {
		info, serr := os.Stat(filepath.Join(searchPath, name))
		if serr != nil {
			// Catalog claims the entry but the working tree lacks it (invariant
			// violation) or it vanished mid-scan: omit it rather than surface a
			// phantom. The read path is what flags invariant violations.
			return
		}
		files = append(files, display)
		modTimes[display] = info.ModTime()
	}
	for _, e := range catEntries {
		add(e.Name, e.Name)
	}
	for _, d := range subdirs {
		add(d+"/", d)
	}
	return files, modTimes, nil
}

// GetHistory returns the commit history for a specific file (git-backed). The walk ends with
// ctx, and a call whose context has ended answers that and no history.
func (s *FSGitStorage) GetHistory(ctx context.Context, namespace, projectName, path string, limit int) ([]CommitInfo, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return nil, err
	}
	r, err := openForWalk(ctx, projectPath)
	if err != nil {
		return nil, err
	}
	if _, err := r.Head(); err != nil {
		// No commits yet (e.g. a write is still pending in the WAL). Not an error.
		return []CommitInfo{}, nil
	}
	logOptions := &git.LogOptions{Order: git.LogOrderCommitterTime}
	if path != "" {
		fullPath := filepath.Join(projectPath, path)
		rel, err := filepath.Rel(projectPath, fullPath)
		if filepath.IsAbs(path) || err != nil || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, "/") {
			return nil, fmt.Errorf("invalid file path: %s", path)
		}
		rel = filepath.ToSlash(rel)
		logOptions.FileName = &rel
	}
	cIter, err := r.Log(logOptions)
	if err != nil {
		return nil, fmt.Errorf("failed to get git log: %w", err)
	}
	defer cIter.Close()

	var history []CommitInfo
	for {
		if limit > 0 && len(history) >= limit {
			break
		}
		c, err := cIter.Next()
		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, fmt.Errorf("failed to get next commit: %w", err)
		}
		history = append(history, CommitInfo{
			Hash:       c.Hash.String(),
			Author:     c.Author.Name,
			Date:       c.Author.When,
			Message:    c.Message,
			Committer:  c.Committer.Name,
			CommitDate: c.Committer.When,
		})
	}
	// A walk its context ended may have ended quietly; what it gathered is not the history.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("failed to get git log: %w", err)
	}
	return history, nil
}

// LastCommitTimes lives in commit_times.go: it answers from the catalog's
// per-path commit-times record (backfilled from git once per project), with
// the original history walk kept as the fallback.

// ReadFileAtVersion reads the content of a file at a specific Git commit hash.
// This is the "past access" API; it is git-backed and isolated from the write
// path's lock manager.
func (s *FSGitStorage) ReadFileAtVersion(namespace, projectName, path, hash string) (string, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return "", err
	}
	_, rel, err := relWithin(projectPath, path)
	if err != nil {
		return "", err
	}
	r, err := git.PlainOpen(projectPath)
	if err != nil {
		return "", fmt.Errorf("failed to open git repository: %w", err)
	}
	full, err := resolveRef(r, hash)
	if err != nil {
		return "", err
	}
	commit, err := r.CommitObject(plumbing.NewHash(full))
	if err != nil {
		return "", fmt.Errorf("failed to get commit object: %w", err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return "", fmt.Errorf("failed to get tree: %w", err)
	}
	file, err := tree.File(rel)
	if err != nil {
		return "", fmt.Errorf("failed to get file from tree: %w", err)
	}
	content, err := file.Contents()
	if err != nil {
		return "", fmt.Errorf("failed to read file contents: %w", err)
	}
	return content, nil
}

// GetCurrentVersion returns the current etag (sha256 of the file's content), or
// "" if the file does not exist. It validates the path (rejecting traversal),
// takes no lock, and never touches git.
func (s *FSGitStorage) GetCurrentVersion(namespace, projectName, path string) (string, error) {
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return "", err
	}
	fullPath, _, err := relWithin(projectPath, path)
	if err != nil {
		return "", err
	}
	content, err := os.ReadFile(fullPath)
	if err != nil {
		return "", nil // absent → no version (mirrors the previous "" semantics)
	}
	return sha256Hex(content), nil
}

// LazyRescanCount returns the number of D1 lazy rescans run at checkWritable's
// corrupted branch (B-25 observability). It is 0 for a project that never went
// corrupted; it increments once when a stale-corrupted clean project is unblocked,
// and once per write attempt for a genuinely-corrupted project until recovery.
func (s *FSGitStorage) LazyRescanCount() int64 { return s.lazyRescans.Load() }

// --- WAL / worker observability (for get_server_info §8.6 and metrics §11) ---

// WALPending returns the number of WAL entries awaiting a git commit.
func (s *FSGitStorage) WALPending() int { return s.wal.PendingCount() }

// WALPendingBytes returns the summed size of pending WAL entries.
func (s *FSGitStorage) WALPendingBytes() int64 { return s.wal.PendingBytes() }

// WALWriteDisabled reports whether any project's pending changes have reached the threshold,
// at which that project's writes are refused.
func (s *FSGitStorage) WALWriteDisabled() bool { return s.wal.FullestCount() >= s.maxWALEntries }

// WALMaxEntries returns the configured write-disabled threshold.
func (s *FSGitStorage) WALMaxEntries() int { return s.maxWALEntries }

// WALOldestEntryAge returns the age of the oldest pending WAL entry.
func (s *FSGitStorage) WALOldestEntryAge() time.Duration { return s.wal.OldestEntryAge() }

// WorkerStats returns the background commit pool's stats.
func (s *FSGitStorage) WorkerStats() walworker.Stats { return s.pool.Stats() }

// CommitStats returns the cumulative successful and failed background-commit
// counts, for the shoka_wal_commits_total metric.
func (s *FSGitStorage) CommitStats() (success, failure int64) {
	st := s.pool.Stats()
	return st.CommitsTotal, st.CommitsFailed
}

// QuarantineStats returns the cumulative count of uncommitted changes of removed projects
// kept in lost+found (and removed from the WAL) and the count of those whose
// deposit failed, for the shoka_wal_quarantined_total /
// shoka_wal_quarantine_failed_total metrics. It reads the same pool stats as
// CommitStats; no walworker behaviour changes.
func (s *FSGitStorage) QuarantineStats() (quarantined, failed int64) {
	st := s.pool.Stats()
	return st.QuarantinedTotal, st.QuarantineFailed
}

// ProjectStates returns each tracked project ("namespace/project") mapped to its
// state string, for the shoka_project_state metric.
func (s *FSGitStorage) ProjectStates() map[string]string {
	src := s.AllStates()
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = string(v)
	}
	return out
}

// LockStats returns the file-lock manager's active leases and forced-release count.
func (s *FSGitStorage) LockStats() (activeLeases int, forcedReleases int64) {
	return len(s.locks.ActiveLeases()), s.locks.ForcedReleaseCount()
}

// WaitForWAL blocks until the WAL has drained (no pending entries) or timeout
// elapses. It returns true if the WAL drained. Intended for tests and for
// drift detection's "after the WAL has caught up" precondition.
//
// waits: wide, every commit of every project in the write-ahead log; because it is what a test
// or a harness that has written asks before it reads, and no product call makes it.
func (s *FSGitStorage) WaitForWAL(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if s.wal.PendingCount() == 0 {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(walPollInterval)
	}
}
