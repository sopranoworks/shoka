package storage

import (
	"context"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// anothersCommitHeld is a store of two projects with ns/aaa's commit held: ns/aaa comes first in
// every listing, so a pass that waited for it before going on would reach nothing else.
func anothersCommitHeld(t *testing.T) (s *FSGitStorage, release func()) {
	t.Helper()
	s, _ = newStore(t, Options{})
	for _, p := range []string{"aaa", "zzz"} {
		require.NoError(t, s.CreateProject("ns", p))
		_, err := s.Write(context.Background(), "", "ns", p, "first.md", "first\n", nil)
		require.NoError(t, err)
	}
	drain(t, s)
	gate := make(chan struct{})
	hold := func(e wal.Entry) {
		if e.Project == "aaa" {
			<-gate
		}
	}
	s.holdCommit.Store(&hold)
	_, err := s.Write(context.Background(), "", "ns", "aaa", "held.md", "held\n", nil)
	require.NoError(t, err)
	var once sync.Once
	release = func() { once.Do(func() { close(gate) }) }
	t.Cleanup(release)
	return s, release
}

// DERIVED: a hang bound only, far under the 30s and 2m the passes give their own projects' commits.
const notWaitingForAnother = 10 * time.Second

// A snapshot of one project does not wait for another project's commit.
func TestDrain_AOneProjectSnapshotDoesNotWaitForAnothersCommit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDrain_AOneProjectSnapshotDoesNotWaitForAnothersCommit")()
	s, release := anothersCommitHeld(t)
	done := make(chan error, 1)
	go func() { done <- s.SnapshotProject(context.Background(), "ns", "zzz", io.Discard) }()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(notWaitingForAnother):
		release()
		<-done
		t.Fatal("the snapshot of ns/zzz waited for ns/aaa's commit")
	}
}

// Each store pass gives a project its turn when that project's commits have landed: another's
// held commit delays only the other's turn, which still comes.
func TestDrain_AStorePassDoesNotHoldEveryProjectForOnesCommit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDrain_AStorePassDoesNotHoldEveryProjectForOnesCommit")()
	for name, pass := range map[string]func(*FSGitStorage){
		"drift scan":       (*FSGitStorage).scanAllProjects,
		"index sweep":      (*FSGitStorage).reconcileAllIndexes,
		"lost+found sweep": (*FSGitStorage).sweepAllProjects,
	} {
		t.Run(name, func(t *testing.T) {
			s, release := anothersCommitHeld(t)
			turns := make(chan string, 1024)
			hook := func(_, _, project, _ string) {
				select {
				case turns <- project:
				default:
				}
			}
			s.passStep.Store(&hook)
			done := make(chan struct{})
			go func() { defer close(done); pass(s) }()
			select {
			case p := <-turns:
				require.Equal(t, "zzz", p)
			case <-time.After(notWaitingForAnother):
				release()
				<-done
				t.Fatal("ns/zzz had no turn while ns/aaa's commit was held")
			}
			release()
			<-done
			require.Contains(t, drainTurns(turns), "aaa", "ns/aaa's turn")
		})
	}
}

func drainTurns(c chan string) (seen []string) {
	for {
		select {
		case p := <-c:
			seen = append(seen, p)
		default:
			return seen
		}
	}
}
