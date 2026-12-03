package storage

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// driftDuring runs a drift check at the moment f is called and returns once the check has either
// finished or is waiting for the file the change under way holds. Which of the two is observed,
// never assumed. The result arrives on the channel.
func driftDuring(s *FSGitStorage) <-chan DriftSummary {
	checked := make(chan DriftSummary, 1)
	out := make(chan DriftSummary, 1)
	go func() {
		sum, err := s.DetectDrift("ns", "p")
		if err != nil {
			sum.State = ProjectState("error: " + err.Error())
		}
		checked <- sum
	}()
	// DERIVED: the interval paces the looking; nothing is decided by it.
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	for s.locks.Waiting() == 0 {
		select {
		case v := <-checked:
			out <- v
			return out
		case <-look.C:
		}
	}
	go func() { out <- <-checked }()
	return out
}

// Between a change on disk and the catalog being told of it, the two differ. A drift check that
// arrives then waits for that file; a read does not count the difference as a broken catalog.
func TestDrift_AChangeUnderWayIsNotCorruption(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDrift_AChangeUnderWayIsNotCorruption")()
	ctx := context.Background()
	changes := map[string]func(s *FSGitStorage) error{
		"write": func(s *FSGitStorage) error {
			_, err := s.Write(ctx, "", "ns", "p", "a.md", "three\n", nil)
			return err
		},
		"move": func(s *FSGitStorage) error {
			_, _, err := s.Move(ctx, "", "ns", "p", "a.md", "b.md", nil)
			return err
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			s, _, _ := writtenProject(t)
			var verdict <-chan DriftSummary
			var read error
			s.appendRecord = func(e wal.Entry) (uint64, error) {
				if name == "move" {
					_, _, read = s.ReadFileWithETag("ns", "p", "a.md")
				}
				// Before the record: the disk has changed and neither the log nor the catalog
				// knows it.
				verdict = driftDuring(s)
				return s.wal.Append(e)
			}

			require.NoError(t, change(s))
			got := <-verdict

			assert.Equal(t, StateHealthy, got.State, "drift %+v", got)
			assert.Equal(t, StateHealthy, s.State("ns", "p"))
			if name == "move" {
				assert.True(t, errors.Is(read, os.ErrNotExist), "the read = %v", read)
			}
			assert.Zero(t, s.catInvariantViolations.Load(), "catalog invariant violations")
		})
	}
}
