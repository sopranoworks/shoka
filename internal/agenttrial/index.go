package agenttrial

// The index (directive section 1: "Shoka's side as configured now"). A store is opened over the
// throwaway data directory and the product's own owner (internal/libconfig.Owner) applies the SAME
// configuration file the server is started with: the embedder, the vector index and the ranking judge are
// installed by the code the server runs, from the same values. The index is built here once, before the
// server starts, so that the server finds it complete and a run never waits on, or races, an index build;
// the same call opens the store again after the run to ask a search what the librarian's model asked it.

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/libconfig"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
)

// Configured opens a store over base and applies the configuration file to it, as the server does.
func Configured(ctx context.Context, cfgPath, base string, log *slog.Logger) (*storage.FSGitStorage, error) {
	return configured(ctx, cfgPath, base, log, false)
}

// ConfiguredFused is Configured with no ranking judge: the same embedder and index, and the fused order
// as the answer. It is how the candidate pool is read without the judge's view of it.
func ConfiguredFused(ctx context.Context, cfgPath, base string, log *slog.Logger) (*storage.FSGitStorage, error) {
	return configured(ctx, cfgPath, base, log, true)
}

func configured(ctx context.Context, cfgPath, base string, log *slog.Logger, noJudge bool) (*storage.FSGitStorage, error) {
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return nil, err
	}
	if noJudge {
		cfg.Librarian.RerankProvider, cfg.Librarian.RerankURL, cfg.Librarian.RerankModel = "", "", ""
	}
	s, err := storage.NewFSGitStorage(base)
	if err != nil {
		return nil, err
	}
	owner := libconfig.New(cfgPath, nil, s, nil, log)
	st := owner.Apply(ctx, cfg)
	if len(st.Failures) > 0 {
		_ = s.Close()
		return nil, fmt.Errorf("the configuration did not apply: %v", st.Failures)
	}
	return s, nil
}

// BuildIndex waits for the vector index of every project to be complete, and reports how many documents
// each left unindexed (zero is the whole project).
func BuildIndex(ctx context.Context, s *storage.FSGitStorage, projects [][2]string, logf func(string, ...any)) error {
	for _, p := range projects {
		t0 := time.Now()
		unindexed, err := s.WaitVectorReady(ctx, p[0], p[1])
		logf("index %s/%s ready after %s: unindexed=%d err=%v", p[0], p[1], time.Since(t0).Round(time.Second), unindexed, err)
		if err != nil {
			return fmt.Errorf("index %s/%s: %w", p[0], p[1], err)
		}
		if unindexed != 0 {
			return fmt.Errorf("index %s/%s left %d documents unindexed", p[0], p[1], unindexed)
		}
	}
	return nil
}

// storeWriter writes a set's corpus into a project of a store, one commit per document, and drains the
// write-ahead log after each round, as the bench's own writer does.
type storeWriter struct {
	s    *storage.FSGitStorage
	ns   string
	proj string
	n    int
}

func (w *storeWriter) Write(path, content string) error {
	if _, err := w.s.WriteFileVersioned(w.ns, w.proj, path, content, ""); err != nil {
		return err
	}
	w.n++
	return nil
}
func (w *storeWriter) Count() int { return w.n }

// Sync drains the write-ahead log so the documents so far are committed.
func (w *storeWriter) Sync() bool { return w.s.WaitForWAL(storage.WALDrainCeiling) }

var _ libbench.CorpusWriter = (*storeWriter)(nil)

// WriteSet builds a saved set's corpus into a new project, exactly as the set's own Build writes it.
func WriteSet(ctx context.Context, s *storage.FSGitStorage, ns, project string, set libbench.SetCase) (int, error) {
	if err := s.CreateProject(ns, project); err != nil {
		return 0, err
	}
	w := &storeWriter{s: s, ns: ns, proj: project}
	if err := set.Build(ctx, w); err != nil {
		return w.n, err
	}
	if !w.Sync() {
		return w.n, fmt.Errorf("the write-ahead log did not drain after building %s/%s", ns, project)
	}
	return w.n, nil
}
