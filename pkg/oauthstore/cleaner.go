package oauthstore

import (
	"context"
	"log/slog"
	"time"
)

// CleanerConfig configures the OAuth dead-series cleaner sweep (the 2026-06-15
// authz/lifecycle foundation). It mirrors the storage sweep workers' config shape
// (Enabled gate + Interval tick). There is NO grace: a series is swept as soon as
// its refresh is past expiry (B-71 Stage 5 removed the grace window — expiry ⇒
// immediately sweepable, matching GitHub PATs).
type CleanerConfig struct {
	Enabled  bool          // gate; false starts no goroutine
	Interval time.Duration // tick cadence; <=0 disables the sweep even if Enabled
	Logger   *slog.Logger  // sweep log; nil → slog.Default()
}

// StartCleaner launches the periodic OAuth dead-series cleaner: a single goroutine
// driven by a time.Ticker, stopped on ctx cancellation. With Enabled=false or
// Interval<=0 it starts NO goroutine AND runs no sweep. Unlike the storage sweep
// workers (StartSnapshotSweep), it runs ONE sweep synchronously at boot BEFORE the
// ticker loop: the ticker's first tick is a full Interval (default 1h) away, so a
// server restarting more often than the interval would otherwise never sweep and
// already-dead series would linger for days. The boot sweep purges them on every
// start. Each subsequent tick runs one DeleteDeadSeries(now); an error is logged
// and the next tick retries. The OAuth store accumulates dead series forever
// otherwise (no other GC exists), so this is on by default in config.
//
// Both the boot sweep and every tick delete ONLY fully-dead series (refresh past
// expiry — no grace) via DeleteDeadSeries; a refresh-live or live token is never
// touched. The boot sweep is under the same Enabled/Interval guard as the loop — a
// disabled cleaner runs no sweep at all.
func (s *Store) StartCleaner(ctx context.Context, cfg CleanerConfig) {
	if s == nil || s.db == nil || !cfg.Enabled || cfg.Interval <= 0 {
		return
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	sweep := func() {
		deleted, err := s.DeleteDeadSeries(time.Now())
		if err != nil {
			logger.LogAttrs(ctx, slog.LevelWarn, "oauth cleaner cycle failed",
				slog.Any("error", err))
		} else if deleted > 0 {
			logger.LogAttrs(ctx, slog.LevelInfo, "oauth cleaner removed dead series",
				slog.Int("deleted", deleted))
		}
	}
	// Boot sweep: purge already-dead series immediately, before the first tick is
	// an Interval away. Synchronous so a freshly-started server has GC'd dead series
	// by the time StartCleaner returns (and so restarts always sweep).
	sweep()
	// pass: held by TestScopeRewrite_ASeriesIsDoneBeforeTheNextIsTaken
	go func() {
		// CONFIGURED: `storage.oauth_cleaner.interval`, resolved to 1h by internal/config's
		// applyDefaults. It is the RESOLUTION of dead-series removal, not a bound: a series
		// whose refresh token has expired is already unusable, and the sweep only reclaims
		// the row. The boot sweep above means a restart never waits for a tick, so the
		// interval decides nothing but how long a dead row lingers in a store nobody reads
		// it from.
		t := time.NewTicker(cfg.Interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				sweep()
			}
		}
	}()
}
