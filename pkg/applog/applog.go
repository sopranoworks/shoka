// Package applog is the shared structured-logging construction for the Shoka
// family of services (Shoka, GitCote, and — once it grows a config file —
// Rohrpost). It owns the logging MECHANISM every service duplicated: build an
// slog.Logger at a configured level/format, writing either to stderr (the
// historical default) or to a bounded, lumberjack-backed file whose on-disk
// footprint is capped by size + retention with shared 100MB/7/30 defaults, plus
// an optional at-least-daily rotation trigger.
//
// A logging failure (e.g. a closed sink) is swallowed by slog and never affects
// callers. What genuinely varies per service — the log path and level — is
// parameterised; the rotation defaults are this package's own sensible defaults,
// overridable per field.
package applog

import (
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// New returns a *slog.Logger writing to w at the given level/format. Empty level
// means "info"; empty format means "text". Invalid values return an error.
func New(level, format string, w io.Writer) (*slog.Logger, error) {
	var lvl slog.Level
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "", "info":
		lvl = slog.LevelInfo
	case "debug":
		lvl = slog.LevelDebug
	case "warn":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("invalid log level %q (want error|warn|info|debug)", level)
	}

	opts := &slog.HandlerOptions{Level: lvl}
	var h slog.Handler
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "text":
		h = slog.NewTextHandler(w, opts)
	case "json":
		h = slog.NewJSONHandler(w, opts)
	default:
		return nil, fmt.Errorf("invalid log format %q (want text|json)", format)
	}
	return slog.New(h), nil
}
