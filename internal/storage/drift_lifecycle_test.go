package storage

import (
	"context"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A drift check held between two files does not stop its project being deleted or moved, and
// leaves nothing under the name the project had: no catalog and no verdict.
func TestDrift_AProjectThatGoesDuringACheckLeavesNothingBehind(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDrift_AProjectThatGoesDuringACheckLeavesNothingBehind")()
	ctx := context.Background()
	changes := map[string]func(s *FSGitStorage) error{
		"delete_project": func(s *FSGitStorage) error { return s.DeleteProject(ctx, "ns", "p") },
		"move_project": func(s *FSGitStorage) error {
			if _, err := s.CreateNamespace("other"); err != nil {
				return err
			}
			return s.MoveProject(ctx, "ns", "p", "other")
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			s, _, _ := oneFile(t)
			held, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			hook := func(stage, _, _, _ string) {
				if stage == "drift.verify" {
					once.Do(func() { close(held); <-release })
				}
			}
			s.passStep.Store(&hook)
			checked := make(chan error, 1)
			go func() {
				_, err := s.DetectDrift("ns", "p")
				checked <- err
			}()
			<-held

			require.NoError(t, change(s))
			close(release)

			assert.ErrorIs(t, <-checked, ErrProjectNotFound)
			assert.NoFileExists(t, s.catalogPath("ns", "p"))
			s.stateMu.Lock()
			_, has := s.states[projectKey("ns", "p")]
			s.stateMu.Unlock()
			assert.False(t, has, "a verdict was recorded under the old name")
		})
	}
}
