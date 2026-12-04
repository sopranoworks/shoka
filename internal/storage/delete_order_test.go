package storage

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oneFile is a project holding a.md, committed.
func oneFile(t *testing.T) (s *FSGitStorage, dir, project string) {
	t.Helper()
	dir = t.TempDir()
	s, err := NewFSGitStorageWithOptions(dir, Options{})
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "p"))
	_, err = s.Write(context.Background(), "", "ns", "p", "a.md", "one\n", nil)
	require.NoError(t, err)
	drain(t, s)
	return s, dir, filepath.Join(dir, "ns", "p")
}

func lsTree(t *testing.T, project string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", project, "ls-tree", "--name-only", "-r", "HEAD").CombinedOutput()
	require.NoError(t, err, string(out))
	return strings.TrimSpace(string(out))
}

// nothingRecorded asserts that the repository, the write-ahead log, the deleted-log and the catalog
// all still say a.md is there, and that it is.
func nothingRecorded(t *testing.T, s *FSGitStorage, project string, commits int) {
	t.Helper()
	drain(t, s)
	assert.Equal(t, "a.md", lsTree(t, project), "git ls-tree -r HEAD")
	history, err := s.GetHistory(context.Background(), "ns", "p", "", 100)
	require.NoError(t, err)
	assert.Len(t, history, commits, "commits")
	deleted, err := s.ListDeleted("ns", "p")
	require.NoError(t, err)
	assert.Empty(t, deleted, "deleted-log")
	content, _, err := s.ReadFileWithETag("ns", "p", "a.md")
	require.NoError(t, err)
	assert.Equal(t, "one\n", content)
	drift, err := s.DetectDrift("ns", "p")
	require.NoError(t, err)
	assert.Equal(t, StateHealthy, drift.State)
}

func commitsOf(t *testing.T, s *FSGitStorage) int {
	t.Helper()
	history, err := s.GetHistory(context.Background(), "ns", "p", "", 100)
	require.NoError(t, err)
	return len(history)
}

func TestDelete_ARemovalTheDiskRefusesIsNotRecorded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_ARemovalTheDiskRefusesIsNotRecorded")()
	s, _, project := oneFile(t)
	commits := commitsOf(t, s)
	s.removeFile = func(path string) error {
		return &os.PathError{Op: "remove", Path: path, Err: syscall.EACCES}
	}

	err := s.Delete(context.Background(), "", "ns", "p", "a.md", nil)

	assert.True(t, errors.Is(err, syscall.EACCES), "Delete = %v", err)
	assert.Zero(t, s.WALPending(), "write-ahead-log records")
	nothingRecorded(t, s, project, commits)
}

func TestDelete_ARemovalThatCannotBeRecordedIsUndone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_ARemovalThatCannotBeRecordedIsUndone")()
	s, dir, project := oneFile(t)
	commits := commitsOf(t, s)
	// The log stages every record in its .tmp directory; with a file in that place no record
	// can be appended.
	staging := filepath.Join(dir, ".shoka", "wal", ".tmp")
	require.NoError(t, os.Remove(staging))
	require.NoError(t, os.WriteFile(staging, nil, 0o644))

	err := s.Delete(context.Background(), "", "ns", "p", "a.md", nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "the file was not deleted")
	require.NoError(t, os.Remove(staging))
	require.NoError(t, os.Mkdir(staging, 0o755))
	nothingRecorded(t, s, project, commits)
}

// A caller that has given up changes nothing about what is owed the disk: the file goes back.
func TestDelete_ARemovalIsUndoneThoughTheCallerHasGone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_ARemovalIsUndoneThoughTheCallerHasGone")()
	s, dir, project := oneFile(t)
	commits := commitsOf(t, s)
	staging := filepath.Join(dir, ".shoka", "wal", ".tmp")
	require.NoError(t, os.Remove(staging))
	require.NoError(t, os.WriteFile(staging, nil, 0o644))
	ctx, cancel := context.WithCancel(context.Background())
	s.removeFile = func(path string) error {
		cancel()
		return os.Remove(path)
	}

	err := s.Delete(ctx, "", "ns", "p", "a.md", nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "the file was not deleted")
	require.NoError(t, os.Remove(staging))
	require.NoError(t, os.Mkdir(staging, 0o755))
	nothingRecorded(t, s, project, commits)
}

// Between the removal and the record the file is gone and the catalog still claims it. A read in
// that moment is "not found", not a broken invariant.
func TestDelete_AReadDuringADeleteIsNotAViolation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_AReadDuringADeleteIsNotAViolation")()
	s, _, _ := oneFile(t)
	var during error
	s.removeFile = func(path string) error {
		err := os.Remove(path)
		_, _, during = s.ReadFileWithETag("ns", "p", "a.md")
		return err
	}

	require.NoError(t, s.Delete(context.Background(), "", "ns", "p", "a.md", nil))

	assert.True(t, errors.Is(during, os.ErrNotExist), "the read = %v", during)
	assert.Zero(t, s.catInvariantViolations.Load(), "catalog invariant violations")
}

// A drift check that arrives in that moment waits for the delete, and finds nothing wrong.
func TestDelete_ADriftCheckDuringADeleteIsNotCorruption(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_ADriftCheckDuringADeleteIsNotCorruption")()
	s, _, _ := oneFile(t)
	type verdict struct {
		sum DriftSummary
		err error
	}
	checked := make(chan verdict, 1)
	var got *verdict
	s.removeFile = func(path string) error {
		err := os.Remove(path)
		go func() {
			sum, derr := s.DetectDrift("ns", "p")
			checked <- verdict{sum, derr}
		}()
		// The check either finishes inside the delete or is waiting for the file the delete
		// holds. Which one is observed, never assumed.
		// DERIVED: the interval paces the looking; nothing is decided by it.
		look := time.NewTicker(time.Millisecond)
		defer look.Stop()
		for got == nil && s.locks.Waiting() == 0 {
			select {
			case v := <-checked:
				got = &v
			case <-look.C:
			}
		}
		return err
	}

	require.NoError(t, s.Delete(context.Background(), "", "ns", "p", "a.md", nil))
	if got == nil {
		v := <-checked
		got = &v
	}

	require.NoError(t, got.err)
	assert.Equal(t, StateHealthy, got.sum.State)
	assert.Empty(t, got.sum.Deleted)
	assert.Equal(t, StateHealthy, s.State("ns", "p"))
}

// The two states a crash can leave between the steps of a delete, built on disk and started from.
func TestDelete_WhatACrashLeaves(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDelete_WhatACrashLeaves")()
	restart := func(t *testing.T, dir string) *FSGitStorage {
		s, err := NewFSGitStorageWithOptions(dir, Options{})
		require.NoError(t, err)
		t.Cleanup(func() { _ = s.Close() })
		s.StartupInit(context.Background())
		drain(t, s)
		return s
	}

	t.Run("removed, not yet recorded", func(t *testing.T) {
		s, dir, project := oneFile(t)
		commits := commitsOf(t, s)
		require.NoError(t, s.Close())
		require.NoError(t, os.Remove(filepath.Join(project, "a.md")))

		after := restart(t, dir)

		// The repository has recorded nothing; the project says that its tree differs from it,
		// and the operator accepts the removal or restores the file.
		assert.Equal(t, "a.md", lsTree(t, project))
		assert.Equal(t, commits, commitsOf(t, after))
		assert.Equal(t, StateCorrupted, after.State("ns", "p"))
		drift, err := after.DetectDrift("ns", "p")
		require.NoError(t, err)
		assert.Equal(t, []string{"a.md"}, drift.Deleted)
	})

	t.Run("recorded, catalog not yet told", func(t *testing.T) {
		s, dir, project := oneFile(t)
		require.NoError(t, s.Close())
		require.NoError(t, os.Remove(filepath.Join(project, "a.md")))
		log, err := wal.Open(dir)
		require.NoError(t, err)
		_, err = log.Append(wal.Entry{Namespace: "ns", Project: "p", Path: "a.md", Op: "delete", UserName: "u", UserEmail: "u@example.com"})
		require.NoError(t, err)

		after := restart(t, dir)

		assert.Empty(t, lsTree(t, project))
		assert.Equal(t, StateHealthy, after.State("ns", "p"))
		deleted, err := after.ListDeleted("ns", "p")
		require.NoError(t, err)
		require.Len(t, deleted, 1)
		assert.Equal(t, "a.md", deleted[0].Path)
	})
}
