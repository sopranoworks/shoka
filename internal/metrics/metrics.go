// Package metrics exposes Shoka's storage-redesign metrics in Prometheus text
// exposition format. The collector reads live values from a Source (the storage
// layer) on each scrape, so gauges are always current and counters never
// double-count. The HTTP endpoint is wired in cmd/shoka: off by default,
// loopback-only when enabled, mirroring the pprof endpoint.
package metrics

import (
	"net/http"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// Source provides the live values the collector exports. The storage layer
// implements it.
type Source interface {
	WALPending() int
	WALPendingBytes() int64
	WALOldestEntryAge() time.Duration
	WALMaxEntries() int
	WALWriteDisabled() bool
	CommitStats() (success, failure int64)
	LockStats() (activeLeases int, forcedReleases int64)
	ProjectStates() map[string]string // "namespace/project" -> "healthy|corrupted|dangerous"

	// Catalog metrics (the 2026-05-30 catalog directive §10).
	CatalogCounters() (updateFailedWrite, updateFailedDelete, invariantViolations, rebuildMissing, rebuildCorrupt, rebuildSchema, rebuildUnreadable int64)
	CatalogFileCounts() map[string][2]int // "namespace/project" -> {files, dirs}

	// Class-A wiring (the 2026-06-05 M1 directive): counters that already exist on
	// the storage layer, now exported.
	QuarantineStats() (quarantined, failed int64) // WAL-entry quarantine (D3)
	IndexCounters() (updateFailedWrite, updateFailedDelete, rebuilds int64)
	IndexRebuildCounters() (stale, recreated int64) // reason-split rebuilds (I1)
	LazyRescanCount() int64                         // D1/B-25 self-extinguishing cost

	// Class-B wiring (the 2026-06-05 M2 directive): the index line — subsystems
	// that had no counter before. All storage-reachable (no bridge).
	IndexSweepRuns() int64                             // index repair-sweep passes (I1)
	IndexHealthStates() map[string]bool                // "namespace/project" -> index healthy (I1)
	SearchFastpathStats() (fastpath, fallback int64)   // I2 content-search engage/fallback
	FixLinksKickStats() (enqueued, dropped int64)      // I3 post-move link repairs recorded vs not recorded
	FixLinksWriteStats() (rewrites, conflicts int64)   // I3 referrer rewrites vs if_match conflicts
	FixLinksReferrerLookups() (index, truthscan int64) // I3 referrer source: index vs truth-scan

	// lost+found worker (the 2026-06-05 M3 directive): storage-reachable (no bridge).
	LostFoundSweeps() int64                                 // sweep passes (initial + each tick)
	LostFoundActions() (disposed, moved int64)              // per-file action: disposed vs moved
	LostFoundProjectsSkipped() (corrupted, dangerous int64) // healthy-only-gate skips by state

	// Vector worker (the 2026-07-30 enablement + health directive): counters that
	// already existed as internal atomics, now exported so an operator can tell
	// "nothing to embed" from "every embed is failing" from "not running because
	// disabled" — see §4.3 of the design. Storage-reachable (no bridge).
	VectorCounters() (enqueued, dropped, embedded, failedEmbed, failedDelete, rebuilds int64)
	VectorSweepRuns() int64
	VectorSweepAborts() int64
	VectorEmbedSkippedGone() int64
	VectorConfigured() bool // false ⇒ the worker is not running (embedding disabled)
}

// SubsystemHealthSource is the bridge capability for per-subsystem health kinds
// (the 2026-07-30 directive). It is deliberately GENERAL: the map is
// subsystem-name → health kind, so the librarian, the embedding role and any future
// subsystem travel the same metric family rather than each growing a bespoke
// counter. cmd/shoka supplies an adapter over the cached status snapshot — reading
// it originates NO probe, so scraping never triggers an LLM call.
//
// Like every other bridge capability this returns names and enum kinds ONLY —
// never a base_url, token, or any secret — so no secret can reach a metric label
// by construction.
type SubsystemHealthSource interface {
	SubsystemHealth() map[string]string // "librarian"|"embedding"|… -> "ready"|"unreachable"|"disabled"|…
}

// NotifyDropSource is the bridge capability for the UI manager's slow-subscriber
// drop counter. ui.Manager satisfies it via NotifyDrops() with no change. It is
// one of the optional "extra" sources Handler accepts beyond the storage Source;
// the collector type-asserts each extra to the capabilities it knows. Every
// bridge capability returns counts only — never an identity, token, or secret —
// so no secret can reach a metric label by construction (the 2026-06-05 M1
// directive's structural protection, carried into M3's OAuth extra).
type NotifyDropSource interface {
	NotifyDrops() int64
}

// OAuthSource is the bridge capability for the OAuth authorization server's
// connection/token counts (the 2026-06-05 M3 directive). oauthstore.Store
// satisfies it. Like NotifyDropSource it is an optional "extra" Handler accepts
// beyond the storage Source, type-asserted by the collector. Every method returns
// a COUNT or the active-connection gauge ONLY — never a series id, token, refresh,
// code, PKCE verifier, principal, or client domain — so no OAuth secret or
// identity can reach a metric label by construction (the M1 structural protection,
// here type-enforcing the directive's OAuth HARD RULE).
//
// Nil-safety note: the oauth store is nil when OAuth is disabled. A nil
// *oauthstore.Store must NOT be boxed into an extra — a typed-nil interface is
// non-nil and would slip past the extras-loop nil guard, then panic in Collect.
// cmd/shoka appends the store to the extras slice only when it is non-nil, so a
// disabled server simply emits no OAuth families (see Handler's callers).
type OAuthSource interface {
	OAuthActiveConnections() int64 // gauge: len(Store.List()), live series
	OAuthTokensIssued() int64      // counter: first-issue token pairs (new connections)
	OAuthRevocations() int64       // counter: series revoked
}

var projectStateLabels = []string{"healthy", "corrupted", "dangerous"}

type collector struct {
	src Source

	// notifyDropSrc is the optional bridge extra for the notify slow-subscriber
	// drop counter (nil when no such extra was supplied — e.g. tests or a build
	// that wires only storage). Resolved from Handler's variadic extras.
	notifyDropSrc NotifyDropSource

	// oauthSrc is the optional bridge extra for the OAuth authorization server's
	// connection/token counts (nil when OAuth is disabled or not wired). Resolved
	// from Handler's variadic extras; the OAuth families are emitted only when set.
	oauthSrc OAuthSource

	walPending       *prometheus.Desc
	walPendingBytes  *prometheus.Desc
	walOldestAge     *prometheus.Desc
	walMaxEntries    *prometheus.Desc
	walWriteDisabled *prometheus.Desc
	commitsTotal     *prometheus.Desc
	activeLeases     *prometheus.Desc
	forcedReleases   *prometheus.Desc
	projectState     *prometheus.Desc

	catalogRebuild      *prometheus.Desc
	catalogInvariant    *prometheus.Desc
	catalogUpdateFailed *prometheus.Desc
	catalogFiles        *prometheus.Desc
	catalogDirs         *prometheus.Desc

	// Class-A families (the 2026-06-05 M1 directive).
	walQuarantined      *prometheus.Desc
	walQuarantineFailed *prometheus.Desc
	indexUpdateFailed   *prometheus.Desc
	indexRebuilds       *prometheus.Desc
	lazyRescans         *prometheus.Desc
	notifyDrops         *prometheus.Desc // emitted only when notifyDropSrc != nil

	// Class-B index-line families (the 2026-06-05 M2 directive).
	indexSweepRuns         *prometheus.Desc
	indexHealthy           *prometheus.Desc
	searchFastpath         *prometheus.Desc
	fixlinksKicks          *prometheus.Desc
	fixlinksRewrites       *prometheus.Desc
	fixlinksConflicts      *prometheus.Desc
	fixlinksReferrerLookup *prometheus.Desc

	// lost+found worker families (the 2026-06-05 M3 directive).
	lostfoundSweeps          *prometheus.Desc
	lostfoundActions         *prometheus.Desc
	lostfoundProjectsSkipped *prometheus.Desc

	// OAuth families (the 2026-06-05 M3 directive), emitted only when oauthSrc != nil.
	oauthActiveConnections *prometheus.Desc
	oauthTokensIssued      *prometheus.Desc
	oauthRevocations       *prometheus.Desc

	// General health/error families (the 2026-07-30 enablement + health directive).
	// These are subsystem-LABELLED on purpose: they are the shared route for any
	// subsystem's health and anomalies, not a librarian-specific counter.
	subsystemHealth  *prometheus.Desc // emitted only when healthSrc != nil
	subsystemErrors  *prometheus.Desc
	vectorWorkerStat *prometheus.Desc
	vectorEmbeds     *prometheus.Desc
	vectorSweepRuns  *prometheus.Desc

	// healthSrc is the optional bridge extra for per-subsystem health kinds.
	healthSrc SubsystemHealthSource
}

func newCollector(src Source, extras ...any) *collector {
	c := &collector{
		src:                 src,
		walPending:          prometheus.NewDesc("shoka_wal_pending_entries", "WAL entries awaiting a background git commit.", nil, nil),
		walPendingBytes:     prometheus.NewDesc("shoka_wal_pending_bytes", "Summed content size of pending WAL entries.", nil, nil),
		walOldestAge:        prometheus.NewDesc("shoka_wal_oldest_entry_age_seconds", "Age of the oldest pending WAL entry, in seconds.", nil, nil),
		walMaxEntries:       prometheus.NewDesc("shoka_wal_max_entries", "Configured WAL write-disabled threshold.", nil, nil),
		walWriteDisabled:    prometheus.NewDesc("shoka_wal_write_disabled", "1 when some project's writes are disabled because its share of the WAL is full, else 0.", nil, nil),
		commitsTotal:        prometheus.NewDesc("shoka_wal_commits_total", "Background git commits by result.", []string{"result"}, nil),
		activeLeases:        prometheus.NewDesc("shoka_filelock_active_leases", "Currently-held file locks.", nil, nil),
		forcedReleases:      prometheus.NewDesc("shoka_filelock_forced_release_total", "Stale file-lock leases reaped.", nil, nil),
		projectState:        prometheus.NewDesc("shoka_project_state", "Per-project state (1 for the current state, 0 otherwise).", []string{"namespace", "project", "state"}, nil),
		catalogRebuild:      prometheus.NewDesc("shoka_catalog_rebuild_total", "Per-project catalogs rebuilt at startup, by reason.", []string{"reason"}, nil),
		catalogInvariant:    prometheus.NewDesc("shoka_catalog_invariant_violations_total", "Times read_file found a path in the catalog but not in the working tree.", nil, nil),
		catalogUpdateFailed: prometheus.NewDesc("shoka_catalog_update_failed_total", "Catalog updates that failed on an otherwise-successful operation, by operation.", []string{"operation"}, nil),
		catalogFiles:        prometheus.NewDesc("shoka_catalog_files", "Files recorded in each project's catalog.", []string{"namespace", "project"}, nil),
		catalogDirs:         prometheus.NewDesc("shoka_catalog_dirs", "Directory buckets in each project's catalog.", []string{"namespace", "project"}, nil),

		walQuarantined:      prometheus.NewDesc("shoka_wal_quarantined_total", "Uncommitted changes of removed projects, kept in lost+found and removed from the WAL.", nil, nil),
		walQuarantineFailed: prometheus.NewDesc("shoka_wal_quarantine_failed_total", "Such changes whose lost+found deposit failed (entry kept).", nil, nil),
		indexUpdateFailed:   prometheus.NewDesc("shoka_index_update_failed_total", "Best-effort incremental index updates that failed, by operation.", []string{"operation"}, nil),
		indexRebuilds:       prometheus.NewDesc("shoka_index_rebuilds_total", "Repair-sweep index rebuilds, by reason.", []string{"reason"}, nil),
		lazyRescans:         prometheus.NewDesc("shoka_lazy_rescans_total", "D1 lazy-rescan-on-corrupted-hit invocations (self-extinguishing cost).", nil, nil),
		notifyDrops:         prometheus.NewDesc("shoka_notify_subscriber_drops_total", "Notify events dropped because a subscriber's buffer was full.", nil, nil),

		indexSweepRuns: prometheus.NewDesc("shoka_index_sweep_runs_total", "Index repair-sweep reconcile passes (a pass that rebuilds nothing still counts).", nil, nil),
		indexHealthy:   prometheus.NewDesc("shoka_index_healthy", "1 when a project's derivative index is open and current with HEAD, else 0.", []string{"namespace", "project"}, nil),
		searchFastpath: prometheus.NewDesc("shoka_search_fastpath_total", "Content-search queries by index outcome: fastpath narrowed reads, fallback read every file.", []string{"outcome"}, nil),

		fixlinksKicks:          prometheus.NewDesc("shoka_fixlinks_kicks_total", "Post-move link repairs by outcome: enqueued (recorded until made), or dropped because they could not be recorded (lost).", []string{"outcome"}, nil),
		fixlinksRewrites:       prometheus.NewDesc("shoka_fixlinks_rewrites_total", "Successful fix_links referrer rewrites (if_match writes that repaired a link).", nil, nil),
		fixlinksConflicts:      prometheus.NewDesc("shoka_fixlinks_conflicts_total", "fix_links rewrites that hit an if_match conflict and backed off (never clobbered).", nil, nil),
		fixlinksReferrerLookup: prometheus.NewDesc("shoka_fixlinks_referrer_lookups_total", "fix_links referrer lookups by source: index (healthy) or truthscan (fallback).", []string{"source"}, nil),

		lostfoundSweeps:          prometheus.NewDesc("shoka_lostfound_sweeps_total", "lost+found worker sweep passes (a pass that disposes/moves nothing still counts).", nil, nil),
		lostfoundActions:         prometheus.NewDesc("shoka_lostfound_actions_total", "Untracked files acted on by the lost+found sweep, by action: disposed (matched shoka.disposable) or moved (relocated to lost+found).", []string{"action"}, nil),
		lostfoundProjectsSkipped: prometheus.NewDesc("shoka_lostfound_projects_skipped_total", "Projects the lost+found sweep declined to act on, by non-healthy state: corrupted or dangerous.", []string{"state"}, nil),

		oauthActiveConnections: prometheus.NewDesc("shoka_oauth_active_connections", "Live OAuth token series (active connections) in the authorization-server store.", nil, nil),
		oauthTokensIssued:      prometheus.NewDesc("shoka_oauth_tokens_issued_total", "OAuth access+refresh pairs first-issued to new connections (rotations are not counted).", nil, nil),
		oauthRevocations:       prometheus.NewDesc("shoka_oauth_revocations_total", "OAuth token series revoked.", nil, nil),

		subsystemHealth: prometheus.NewDesc("shoka_subsystem_health",
			"Current health of a subsystem (1 for the subsystem's current kind, 0 for the others). Kinds: ready, model_not_found, auth_failed, unreachable, misconfigured, disabled, unknown. Read from the cached status — scraping originates no backend call.",
			[]string{"subsystem", "kind"}, nil),
		subsystemErrors: prometheus.NewDesc("shoka_subsystem_errors_total",
			"Anomalies by subsystem and kind — the general error route (not specific to any one subsystem).",
			[]string{"subsystem", "kind"}, nil),
		vectorWorkerStat: prometheus.NewDesc("shoka_vector_worker_state",
			"1 for the vector worker's current state, 0 otherwise: running (embedding active) or disabled.",
			[]string{"state"}, nil),
		vectorEmbeds: prometheus.NewDesc("shoka_vector_embeds_total",
			"Successful file embeds. Flat while errors climb ⇒ the embedding backend is failing; flat with no errors ⇒ simply nothing to embed.", nil, nil),
		vectorSweepRuns: prometheus.NewDesc("shoka_vector_sweep_runs_total",
			"Vector reconcile sweep passes (a pass that embeds nothing still counts), so a live-but-idle worker is distinguishable from a stopped one.", nil, nil),
	}

	// Resolve optional bridge extras by capability. An extra that satisfies a
	// capability interface is wired; anything else is ignored. nil/absent extras
	// are safe — the corresponding family is simply not emitted (see Collect).
	for _, e := range extras {
		if e == nil {
			continue
		}
		if nd, ok := e.(NotifyDropSource); ok {
			c.notifyDropSrc = nd
		}
		if os, ok := e.(OAuthSource); ok {
			c.oauthSrc = os
		}
		if hs, ok := e.(SubsystemHealthSource); ok {
			c.healthSrc = hs
		}
	}
	return c
}

// subsystemHealthKinds is the closed label set for shoka_subsystem_health. Every
// kind is emitted for every reported subsystem (1 for the current one, 0 for the
// rest) so a query never sees a label vanish when health changes — the standard
// Prometheus enum-gauge shape, matching projectStateLabels above.
var subsystemHealthKinds = []string{
	"ready", "model_not_found", "auth_failed", "unreachable", "misconfigured", "disabled", "unknown",
}

func (c *collector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.walPending
	ch <- c.walPendingBytes
	ch <- c.walOldestAge
	ch <- c.walMaxEntries
	ch <- c.walWriteDisabled
	ch <- c.commitsTotal
	ch <- c.activeLeases
	ch <- c.forcedReleases
	ch <- c.projectState
	ch <- c.catalogRebuild
	ch <- c.catalogInvariant
	ch <- c.catalogUpdateFailed
	ch <- c.catalogFiles
	ch <- c.catalogDirs
	ch <- c.walQuarantined
	ch <- c.walQuarantineFailed
	ch <- c.indexUpdateFailed
	ch <- c.indexRebuilds
	ch <- c.lazyRescans
	ch <- c.notifyDrops
	ch <- c.indexSweepRuns
	ch <- c.indexHealthy
	ch <- c.searchFastpath
	ch <- c.fixlinksKicks
	ch <- c.fixlinksRewrites
	ch <- c.fixlinksConflicts
	ch <- c.fixlinksReferrerLookup
	ch <- c.lostfoundSweeps
	ch <- c.lostfoundActions
	ch <- c.lostfoundProjectsSkipped
	ch <- c.oauthActiveConnections
	ch <- c.oauthTokensIssued
	ch <- c.oauthRevocations
	ch <- c.subsystemHealth
	ch <- c.subsystemErrors
	ch <- c.vectorWorkerStat
	ch <- c.vectorEmbeds
	ch <- c.vectorSweepRuns
}

func (c *collector) Collect(ch chan<- prometheus.Metric) {
	g := func(d *prometheus.Desc, v float64) { ch <- prometheus.MustNewConstMetric(d, prometheus.GaugeValue, v) }

	g(c.walPending, float64(c.src.WALPending()))
	g(c.walPendingBytes, float64(c.src.WALPendingBytes()))
	g(c.walOldestAge, c.src.WALOldestEntryAge().Seconds())
	g(c.walMaxEntries, float64(c.src.WALMaxEntries()))
	g(c.walWriteDisabled, boolToFloat(c.src.WALWriteDisabled()))

	success, failure := c.src.CommitStats()
	ch <- prometheus.MustNewConstMetric(c.commitsTotal, prometheus.CounterValue, float64(success), "success")
	ch <- prometheus.MustNewConstMetric(c.commitsTotal, prometheus.CounterValue, float64(failure), "failure")

	leases, forced := c.src.LockStats()
	g(c.activeLeases, float64(leases))
	ch <- prometheus.MustNewConstMetric(c.forcedReleases, prometheus.CounterValue, float64(forced))

	for key, state := range c.src.ProjectStates() {
		ns, project := splitProjectKey(key)
		for _, label := range projectStateLabels {
			v := 0.0
			if label == state {
				v = 1.0
			}
			ch <- prometheus.MustNewConstMetric(c.projectState, prometheus.GaugeValue, v, ns, project, label)
		}
	}

	cnt := func(d *prometheus.Desc, v int64, labels ...string) {
		ch <- prometheus.MustNewConstMetric(d, prometheus.CounterValue, float64(v), labels...)
	}
	uw, ud, iv, rm, rc, rs, ru := c.src.CatalogCounters()
	cnt(c.catalogInvariant, iv)
	cnt(c.catalogUpdateFailed, uw, "write")
	cnt(c.catalogUpdateFailed, ud, "delete")
	cnt(c.catalogRebuild, rm, "missing")
	cnt(c.catalogRebuild, rc, "corrupt")
	cnt(c.catalogRebuild, rs, "schema_mismatch")
	cnt(c.catalogRebuild, ru, "unreadable")

	for key, fd := range c.src.CatalogFileCounts() {
		ns, project := splitProjectKey(key)
		ch <- prometheus.MustNewConstMetric(c.catalogFiles, prometheus.GaugeValue, float64(fd[0]), ns, project)
		ch <- prometheus.MustNewConstMetric(c.catalogDirs, prometheus.GaugeValue, float64(fd[1]), ns, project)
	}

	// Class-A families (the 2026-06-05 M1 directive).
	quarantined, quarantineFailed := c.src.QuarantineStats()
	cnt(c.walQuarantined, quarantined)
	cnt(c.walQuarantineFailed, quarantineFailed)

	idxFailWrite, idxFailDelete, _ := c.src.IndexCounters()
	cnt(c.indexUpdateFailed, idxFailWrite, "write")
	cnt(c.indexUpdateFailed, idxFailDelete, "delete")

	// One reason-labelled rebuild family at the single increment site; the bare
	// aggregate from IndexCounters() is deliberately not exported (no double-count).
	rebuildStale, rebuildRecreated := c.src.IndexRebuildCounters()
	cnt(c.indexRebuilds, rebuildStale, "stale")
	cnt(c.indexRebuilds, rebuildRecreated, "recreated")

	cnt(c.lazyRescans, c.src.LazyRescanCount())

	// Class-B index-line families (the 2026-06-05 M2 directive).
	cnt(c.indexSweepRuns, c.src.IndexSweepRuns())
	for key, healthy := range c.src.IndexHealthStates() {
		ns, project := splitProjectKey(key)
		ch <- prometheus.MustNewConstMetric(c.indexHealthy, prometheus.GaugeValue, boolToFloat(healthy), ns, project)
	}
	searchFast, searchFall := c.src.SearchFastpathStats()
	cnt(c.searchFastpath, searchFast, "fastpath")
	cnt(c.searchFastpath, searchFall, "fallback")

	fixEnqueued, fixDropped := c.src.FixLinksKickStats()
	cnt(c.fixlinksKicks, fixEnqueued, "enqueued")
	cnt(c.fixlinksKicks, fixDropped, "dropped")
	fixRewrites, fixConflicts := c.src.FixLinksWriteStats()
	cnt(c.fixlinksRewrites, fixRewrites)
	cnt(c.fixlinksConflicts, fixConflicts)
	fixLookupIndex, fixLookupTruthscan := c.src.FixLinksReferrerLookups()
	cnt(c.fixlinksReferrerLookup, fixLookupIndex, "index")
	cnt(c.fixlinksReferrerLookup, fixLookupTruthscan, "truthscan")

	// lost+found worker families (the 2026-06-05 M3 directive). Storage-reachable.
	cnt(c.lostfoundSweeps, c.src.LostFoundSweeps())
	lfDisposed, lfMoved := c.src.LostFoundActions()
	cnt(c.lostfoundActions, lfDisposed, "disposed")
	cnt(c.lostfoundActions, lfMoved, "moved")
	lfCorrupted, lfDangerous := c.src.LostFoundProjectsSkipped()
	cnt(c.lostfoundProjectsSkipped, lfCorrupted, "corrupted")
	cnt(c.lostfoundProjectsSkipped, lfDangerous, "dangerous")

	// Bridge extra: emitted only when a notify-drop source was supplied.
	if c.notifyDropSrc != nil {
		cnt(c.notifyDrops, c.notifyDropSrc.NotifyDrops())
	}

	// Bridge extra: OAuth families, emitted only when an OAuth source was supplied
	// (OAuth disabled → nil extra → no OAuth families). Counts/gauge only — no
	// secret or identity reaches a label by construction (OAuthSource type-enforced).
	if c.oauthSrc != nil {
		g(c.oauthActiveConnections, float64(c.oauthSrc.OAuthActiveConnections()))
		cnt(c.oauthTokensIssued, c.oauthSrc.OAuthTokensIssued())
		cnt(c.oauthRevocations, c.oauthSrc.OAuthRevocations())
	}

	// General health/error surface (the 2026-07-30 directive). The vector worker is
	// the first producer on the shared error route; other subsystems add their own
	// {subsystem,kind} pairs here without a new family.
	_, vecDropped, vecEmbedded, vecFailedEmbed, vecFailedDelete, _ := c.src.VectorCounters()
	running := c.src.VectorConfigured()
	for _, st := range []struct {
		label string
		on    bool
	}{{"running", running}, {"disabled", !running}} {
		ch <- prometheus.MustNewConstMetric(c.vectorWorkerStat, prometheus.GaugeValue, boolToFloat(st.on), st.label)
	}
	cnt(c.vectorEmbeds, vecEmbedded)
	cnt(c.vectorSweepRuns, c.src.VectorSweepRuns())
	vecErr := func(kind string, v int64) {
		ch <- prometheus.MustNewConstMetric(c.subsystemErrors, prometheus.CounterValue, float64(v), "vector_worker", kind)
	}
	vecErr("embed_failed", vecFailedEmbed)
	vecErr("delete_failed", vecFailedDelete)
	// This counter is process-wide, with no namespace or project label (open.md
	// item DK): cardinality here is one label pair per {subsystem,kind}, and a
	// project label would multiply it by every project a deployment holds. The
	// channel that says WHICH project's sweep stopped is the log line
	// ("vector sweep: the endpoint has stopped serving...",
	// internal/storage/vector_worker.go), not this scrape.
	vecErr("sweep_abort", c.src.VectorSweepAborts())
	vecErr("enqueue_dropped", vecDropped)
	vecErr("embed_skipped_gone", c.src.VectorEmbedSkippedGone())

	// Bridge extra: per-subsystem health, emitted only when a health source was
	// supplied. Reads a CACHED snapshot — a scrape never originates a backend call.
	if c.healthSrc != nil {
		for subsystem, kind := range c.healthSrc.SubsystemHealth() {
			for _, k := range subsystemHealthKinds {
				ch <- prometheus.MustNewConstMetric(c.subsystemHealth, prometheus.GaugeValue,
					boolToFloat(k == kind), subsystem, k)
			}
		}
	}
}

// Handler returns an http.Handler serving /metrics for the given storage source,
// backed by a private registry (no default Go/process collectors). The variadic
// extras are optional secondary sources beyond storage (the collector bridge):
// each is type-asserted to the capability interfaces the collector knows (e.g.
// NotifyDropSource), and anything that matches none is ignored. A nil or absent
// extra is safe — the corresponding family is simply not emitted. This is the one
// bridge the storage-only Source needs to see beyond itself; M3 adds OAuth by
// passing the oauth store as another extra, with no change to this signature.
func Handler(src Source, extras ...any) http.Handler {
	reg := prometheus.NewRegistry()
	reg.MustRegister(newCollector(src, extras...))
	return promhttp.HandlerFor(reg, promhttp.HandlerOpts{})
}

func boolToFloat(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func splitProjectKey(key string) (namespace, project string) {
	if i := strings.IndexByte(key, '/'); i >= 0 {
		return key[:i], key[i+1:]
	}
	return "", key
}
