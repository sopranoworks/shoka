package main

import (
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/storage"
)

// classifierStatusProvider returns a status closure for the Settings → Classifier
// panel that reads the LIVE vector-index config from storage — the config the
// vector worker is actually using — rather than a captured startup config. This
// is what makes "Reload from config file" reflect a changed classifier endpoint:
// after a reload swaps the vector config (see classifierReloadHook), this reports
// the new provider/model/base URL. Sourcing status from the same place the worker
// embeds from means the panel can never claim an endpoint the server is not using.
func classifierStatusProvider(s *storage.FSGitStorage) func() *libstatus.ClassifierStatus {
	return func() *libstatus.ClassifierStatus {
		vs := s.VectorStatus()
		if !vs.Configured {
			return &libstatus.ClassifierStatus{Enabled: false}
		}
		return &libstatus.ClassifierStatus{
			Enabled:      true,
			Provider:     vs.Provider,
			Model:        vs.Model,
			BaseURL:      vs.BaseURL,
			ProjectCount: s.VectorProjectCount(),
		}
	}
}

// classifierReloadHook stood here and is gone (2026-08-28). It built the classifier's
// embedder and swapped the vector config on a reload — one of four write paths, each
// installing a different subset of what a librarian configuration determines. Installing
// is internal/libconfig.Owner's now, and there is one of it.
