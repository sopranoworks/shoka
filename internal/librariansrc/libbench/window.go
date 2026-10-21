package libbench

import (
	"context"
	"fmt"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The two windows a trial can run at (2026-10-22). One field of the arm, `window`, selects
// between them; no model's name is read to decide.
const (
	// WindowFloor is the default and what every figure before 2026-10-22 was taken at: the
	// harness neither declares nor derives a window, so the loop budgets against the floor of
	// a fingerprint it was never given. Every model runs under the same constraint, and the
	// condensation path is exercised — the arm for COMPARISON and DEBUGGING.
	WindowFloor = "floor"
	// WindowOwn is the window the product would use for the arm's model: the declared
	// `context_tokens` when the arm states one, else what Librarian.DeriveWindow derives —
	// installed the way internal/libconfig's installLoop installs it. The arm for measuring
	// PERFORMANCE with the room the model really has.
	WindowOwn = "own"
)

// WindowKind is the arm's window, defaulted: empty is the floor.
func (c Config) WindowKind() string {
	if c.Window == "" {
		return WindowFloor
	}
	return c.Window
}

// ValidateWindow refuses a window the harness does not know, and a declared value on an arm
// that would ignore it. A silently ignored `context_tokens` under `floor` would be a figure
// labelled by a setting that did not apply.
func (c Config) ValidateWindow() error {
	switch c.WindowKind() {
	case WindowFloor:
		if c.ContextTokens != 0 {
			return fmt.Errorf("config %q: context_tokens is declared but window is %q, which would ignore it; "+
				"say window: %s", c.Name, WindowFloor, WindowOwn)
		}
	case WindowOwn:
		if c.ContextTokens < 0 {
			return fmt.Errorf("config %q: context_tokens %d is negative", c.Name, c.ContextTokens)
		}
	default:
		return fmt.Errorf("config %q: window %q is neither %q nor %q", c.Name, c.Window, WindowFloor, WindowOwn)
	}
	return nil
}

// installWindow gives lib the window the arm selects. Under the floor it does nothing at all,
// which is what keeps every earlier figure's meaning. Under `own` it makes the three calls the
// server's installLoop makes, in its order — the declared override and the model, the
// fingerprint, then the product's own derivation (which asks nothing when a window is
// declared). The derivation is lib's, not this package's: no request is issued here.
func installWindow(ctx context.Context, lib *librarian.Librarian, c Config) {
	if c.WindowKind() != WindowOwn {
		return
	}
	lib.SetContextWindow(c.ContextTokens, c.Model)
	lib.SetFingerprint(librarian.Fingerprint{Provider: c.Provider, BaseURL: c.BaseURL, Model: c.Model})
	lib.DeriveWindow(ctx)
}
