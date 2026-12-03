package storage

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A write was answered and its commit has not landed when its project is deleted, moved or renamed.
// The change to the project lets the commit land first: it goes into the repository, which then
// moves or goes with it, and nothing is left for a repository that is no longer there.
func TestAnAnsweredWriteLandsBeforeItsProjectIsDeletedOrMoved(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnAnsweredWriteLandsBeforeItsProjectIsDeletedOrMoved")()
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(s *FSGitStorage) error
		now    string // where the project is afterwards; empty when it is gone
	}{
		{"delete_project", func(s *FSGitStorage) error { return s.DeleteProject(ctx, "ns", "p") }, ""},
		{"move_project", func(s *FSGitStorage) error { return s.MoveProject(ctx, "ns", "p", "other") }, "other/p"},
		{"rename_project", func(s *FSGitStorage) error { return s.RenameProject(ctx, "ns", "p", "q") }, "ns/q"},
		{"rename_namespace", func(s *FSGitStorage) error { return s.RenameNamespace(ctx, "ns", "nt") }, "nt/p"},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, dir, _ := oneFile(t)
			_, err := s.CreateNamespace("other")
			require.NoError(t, err)

			gate := make(chan struct{})
			hold := func(wal.Entry) { <-gate }
			s.holdCommit.Store(&hold)
			_, err = s.Write(ctx, "", "ns", "p", "a.md", "two\n", nil)
			require.NoError(t, err)

			done := make(chan error, 1)
			go func() { done <- c.change(s) }()
			// The change either waits for the commit or has run past it. Which is observed; the
			// ticker only paces the looking.
			// DERIVED: the interval paces the looking; nothing is decided by it.
			look := time.NewTicker(time.Millisecond)
			defer look.Stop()
			var finished bool
			var changeErr error
			for !finished && s.barrierWaiting.Load() == 0 {
				select {
				case changeErr = <-done:
					finished = true
				case <-look.C:
				}
			}
			close(gate)
			if !finished {
				changeErr = <-done
			}
			require.NoError(t, changeErr)
			require.True(t, s.WaitForWAL(WALDrainCeiling))

			assert.False(t, finished, "the change ran to its end with the write's commit still held")
			lost, err := filepath.Glob(filepath.Join(dir, "*", ".shoka-lostfound", "*", "*", "*"))
			require.NoError(t, err)
			assert.Empty(t, lost, "lost+found")
			if c.now != "" {
				content, ok := headContent(t, filepath.Join(dir, filepath.FromSlash(c.now)), "a.md")
				assert.True(t, ok)
				assert.Equal(t, "two\n", content, "HEAD where the project went")
				ns, name := splitProjectKeyLocal(c.now)
				drift, err := s.DetectDrift(ns, name)
				require.NoError(t, err)
				assert.Equal(t, StateHealthy, drift.State, "%+v", drift)
			}
		})
	}
}
