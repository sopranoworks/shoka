package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libstatus"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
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

// classifierReloadHook returns the onClassifierReload callback the librarian
// config-reloader runs after a successful llm-block swap. It rebuilds the
// embedder and swaps the storage vector config to match the RELOADED config
// (newCfg) — provider, base URL and model all taken from newCfg, so the recorded
// vector config and the running embedder agree and neither drifts to the startup
// values. When the classifier is disabled in the reloaded config, the vector
// index is deactivated. newEmbedder is injected for testing (production passes
// llm.NewEmbedder).
func classifierReloadHook(
	s *storage.FSGitStorage,
	logger *slog.Logger,
	newEmbedder func(llm.LLMConfig) (llm.Embedder, error),
) func(context.Context, *config.Config) {
	return func(reloadCtx context.Context, newCfg *config.Config) {
		cc := newCfg.Librarian.Classifier
		if !cc.Enabled {
			s.SetVectorConfig(nil)
			logger.Info("vector index: deactivated on reload (classifier disabled)")
			return
		}
		provider := cc.ResolvedProvider(newCfg.Librarian.Provider)
		baseURL := cc.ResolvedBaseURL(newCfg.Librarian.BaseURL)
		vecEmbedder, err := newEmbedder(llm.LLMConfig{
			Provider: provider,
			BaseURL:  baseURL,
			Model:    cc.EmbeddingModel,
		})
		if err != nil {
			logger.Error("vector index: reload embedder failed", "error", err)
			s.SetVectorConfig(nil)
			return
		}
		s.SetVectorConfig(&storage.VectorIndexConfig{
			Embedder:       vecEmbedder,
			Model:          cc.EmbeddingModel,
			Provider:       provider,
			BaseURL:        baseURL,
			MaxInputTokens: cc.MaxInputTokens,
			MinSimilarity:  cc.MinSimilarity,
			EndpointKind:   cc.EndpointKind,
			ModelIdentity:  cc.ModelIdentity,
		})
		s.StartVectorWorker(reloadCtx, 5*time.Minute)
		logger.Info("vector index: reloaded", "provider", provider, "model", cc.EmbeddingModel)
	}
}
