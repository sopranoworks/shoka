package main

import (
	"github.com/sopranoworks/shoka/internal/libconfig"
)

// subsystemHealthAdapter reports each subsystem's current health kind for the
// GENERAL shoka_subsystem_health metric family (the 2026-07-30 directive). It
// reads only CACHED state - the owner's configuration and the live vector config — so a Prometheus scrape never originates an LLM or embedding
// call. It carries names and enum kinds only, never an endpoint or a secret.
//
// It used to hold a captured config and the store as well, and answer "is this
// capability switched off" from them. Both are the librarian configuration's owner's,
// and a captured config is the shape that made a "Reload from config file" invisible to
// every surface that had taken its own copy.
type subsystemHealthAdapter struct {
	owner *libconfig.Owner
}

func newSubsystemHealthAdapter(owner *libconfig.Owner) *subsystemHealthAdapter {
	return &subsystemHealthAdapter{owner: owner}
}

// SubsystemHealth satisfies metrics.SubsystemHealthSource.
//
// "disabled" is a first-class kind: an operator alerting on "not ready" must be
// able to tell a capability that is switched off from one that is broken. For the
// classifier there is no cached probe result to read after startup, so its kind is
// derived from whether the vector index is actually live — the same signal the
// Settings panel uses, read from the same snapshot.
func (a *subsystemHealthAdapter) SubsystemHealth() map[string]string {
	st := a.owner.State()
	snap := a.owner.Status()
	out := make(map[string]string, 2)

	// ask_the_librarian is semantic search and has no backend of its own to be unwell: it is
	// switched off, or it is ready. What can be unwell is the two roles it searches with, and
	// the classifier is reported below.
	if !st.LibrarianConfigured {
		out["librarian"] = "disabled"
	} else {
		out["librarian"] = "ready"
	}

	switch {
	case !st.ClassifierDeclared:
		out["classifier"] = "disabled"
	case snap.Classifier != nil && snap.Classifier.Enabled:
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
