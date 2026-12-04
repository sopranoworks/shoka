package storage

// A project whose commits cannot land: what waits for it, what does not, and the one thing that
// gives its answered changes up.

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/internal/storage/walworker"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// CONFIGURED: the pool's own backoff, shortened so many attempts are made in a test.
func quickRetries() Options {
	return Options{WALWorker: walworker.Config{BackoffInitial: time.Millisecond, BackoffMax: time.Millisecond}}
}

// uncommittable writes answered.md in ns/proj and leaves it unable to be committed, because the
// part of the repository named is gone. heal puts it back.
func uncommittable(t *testing.T, s *FSGitStorage, dir, part string) (heal func()) {
	t.Helper()
	held := make(chan struct{})
	hold := func(wal.Entry) { <-held }
	s.holdCommit.Store(&hold)
	_, err := s.Write(context.Background(), "", "ns", "proj", "answered.md", "answered\n", nil)
	require.NoError(t, err)
	broken := filepath.Join(dir, "ns", "proj", part)
	aside := filepath.Join(t.TempDir(), "aside")
	require.NoError(t, os.Rename(broken, aside))
	if part != ".git" {
		require.NoError(t, os.WriteFile(broken, []byte("not a directory"), 0o644))
	}
	close(held)
	comes(t, func() bool { _, bad := s.pool.Failing("ns", "proj"); return bad }, "the commit did not fail")
	return func() {
		if part != ".git" {
			require.NoError(t, os.Remove(broken))
		}
		require.NoError(t, os.Rename(aside, broken))
	}
}

func projectWithOneCommit(t *testing.T, s *FSGitStorage) {
	t.Helper()
	require.NoError(t, s.CreateProject("ns", "proj"))
	_, err := s.Write(context.Background(), "", "ns", "proj", "first.md", "first\n", nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
}

// A delete of such a project is done, answers how many changes had never been committed, and
// keeps them in lost+found.
func TestStuck_ADeleteKeepsWhatWasNeverCommitted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStuck_ADeleteKeepsWhatWasNeverCommitted")()
	s, dir := newStore(t, quickRetries())
	projectWithOneCommit(t, s)
	uncommittable(t, s, dir, filepath.Join(".git", "objects"))

	uncommitted, err := s.DeleteProjectOutcome(context.Background(), "ns", "proj")
	require.NoError(t, err)
	assert.Equal(t, 1, uncommitted)
	assert.NotEmpty(t, lostCopies(t, dir, "answered\n"))
	assert.Zero(t, s.WALPending())
	_, still := s.pool.Failing("ns", "proj")
	assert.False(t, still)
	assert.NoDirExists(t, filepath.Join(dir, "ns", "proj"))
}

// A move or a rename of such a project is refused at once, naming the fault, and is done once
// the fault has cleared and the change has landed.
func TestStuck_AMoveIsRefusedWithTheCause(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStuck_AMoveIsRefusedWithTheCause")()
	s, dir := newStore(t, quickRetries())
	s.commitBarrierBound = time.Hour // a refusal that waited for the bound would not come back
	projectWithOneCommit(t, s)
	heal := uncommittable(t, s, dir, filepath.Join(".git", "objects"))

	refused := make(chan error, 2)
	go func() {
		refused <- s.RenameProject(context.Background(), "ns", "proj", "other")
		refused <- s.RenameNamespace(context.Background(), "ns", "elsewhere")
	}()
	for i := 0; i < 2; i++ {
		select {
		case err := <-refused:
			require.Error(t, err)
			assert.Contains(t, err.Error(), "commits are failing")
		case <-time.After(10 * time.Second): // DERIVED: a hang bound only, the refusal reads a map
			t.Fatal("the refusal waited")
		}
	}
	// So is its list of deleted files, which cannot answer for what has not landed.
	_, err := s.ListDeleted("ns", "proj")
	assert.ErrorContains(t, err, "commits are failing")
	heal()
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))
	require.NoError(t, s.RenameProject(context.Background(), "ns", "proj", "other"))
	head, inHead := headContent(t, filepath.Join(dir, "ns", "other"), "answered.md")
	assert.True(t, inHead && head == "answered\n")
}

// Dropping the record of a project whose directory is gone gives its changes up with it.
func TestStuck_DropMissingKeepsWhatWasNeverCommitted(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStuck_DropMissingKeepsWhatWasNeverCommitted")()
	s, dir := newStore(t, quickRetries())
	projectWithOneCommit(t, s)
	held := make(chan struct{})
	hold := func(wal.Entry) { <-held }
	s.holdCommit.Store(&hold)
	_, err := s.Write(context.Background(), "", "ns", "proj", "answered.md", "answered\n", nil)
	require.NoError(t, err)
	require.NoError(t, os.Rename(filepath.Join(dir, "ns", "proj"), filepath.Join(t.TempDir(), "gone")))
	close(held)
	comes(t, func() bool { _, bad := s.pool.Failing("ns", "proj"); return bad }, "the commit did not fail")

	dropped, uncommitted, err := s.DropMissingProject("ns", "proj")
	require.NoError(t, err)
	assert.True(t, dropped)
	assert.Equal(t, 1, uncommitted)
	assert.NotEmpty(t, lostCopies(t, dir, "answered\n"))
	assert.Zero(t, s.WALPending())
}

// A restart while the fault stands: startup does not wait for what cannot land, a directory
// whose repository is gone is not moved away from under its pending changes, and they land when
// the fault clears.
func TestStuck_ARestartKeepsWhatIsPending(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStuck_ARestartKeepsWhatIsPending")()
	for _, part := range []string{filepath.Join(".git", "objects"), ".git"} {
		t.Run(part, func(t *testing.T) {
			s, dir := newStore(t, quickRetries())
			projectWithOneCommit(t, s)
			heal := uncommittable(t, s, dir, part)
			require.NoError(t, s.Close())

			again, err := NewFSGitStorageWithOptions(dir, quickRetries())
			require.NoError(t, err)
			t.Cleanup(func() { _ = again.Close() })
			started := make(chan struct{})
			go func() { again.StartupInit(context.Background()); again.relocWG.Wait(); close(started) }()
			select {
			case <-started:
			case <-time.After(60 * time.Second): // DERIVED: a hang bound only, half the drain bound startup would wait out
				t.Fatal("startup waited for a commit that cannot land")
			}
			assert.Equal(t, 1, again.WALPending())
			assert.FileExists(t, filepath.Join(dir, "ns", "proj", "answered.md"), "the project was moved away")
			assert.Empty(t, lostCopies(t, dir, "answered\n"))

			heal()
			require.True(t, again.WaitForWAL(walDrainCeilingSweep), "the log did not drain once the fault cleared")
			head, inHead := headContent(t, filepath.Join(dir, "ns", "proj"), "answered.md")
			assert.True(t, inHead && head == "answered\n", "in HEAD: %v %q", inHead, head)
		})
	}
}
