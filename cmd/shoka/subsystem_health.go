package main

import (
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/storage"
)

// subsystemHealthAdapter reports each subsystem's current health kind for the
// GENERAL shoka_subsystem_health metric family (the 2026-07-30 directive). It
// reads only CACHED state — the librarian's last status snapshot and the live
// vector config — so a Prometheus scrape never originates an LLM or embedding
// call. It carries names and enum kinds only, never an endpoint or a secret.
type subsystemHealthAdapter struct {
	checker           *libstatus.Checker
	store             *storage.FSGitStorage
	librarianActive   bool
	classifierEnabled bool
}

func newSubsystemHealthAdapter(cfg *config.Config, checker *libstatus.Checker, s *storage.FSGitStorage) *subsystemHealthAdapter {
	return &subsystemHealthAdapter{
		checker:           checker,
		store:             s,
		librarianActive:   cfg.Librarian.LibrarianActive(),
		classifierEnabled: cfg.Librarian.Classifier.Enabled,
	}
}

// SubsystemHealth satisfies metrics.SubsystemHealthSource.
//
// "disabled" is a first-class kind: an operator alerting on "not ready" must be
// able to tell a capability that is switched off from one that is broken. For the
// classifier there is no cached probe result to read after startup, so its kind is
// derived from whether the vector index is actually live — the same signal the
// Settings panel uses.
func (a *subsystemHealthAdapter) SubsystemHealth() map[string]string {
	out := make(map[string]string, 2)

	if !a.librarianActive {
		out["librarian"] = "disabled"
	} else {
		kind := a.checker.Get().Kind
		if kind == "" {
			kind = "unknown"
		}
		out["librarian"] = kind
	}

	switch {
	case !a.classifierEnabled:
		out["classifier"] = "disabled"
	case a.store.VectorStatus().Configured:
		// The embedder was built and the vector config is live. For a DECLARED
		// classifier this also means the startup embed probe passed.
		out["classifier"] = "ready"
	default:
		// Enabled in config but no live vector config — the embedder could not be
		// built (see the startup log); it is misconfigured rather than merely off.
		out["classifier"] = "misconfigured"
	}
	return out
}
