package storage

import (
	"context"
	"errors"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeCommitted writes content and blocks until the background worker has committed
// it, returning the resulting commit hash for that path (newest first in history).
func writeCommitted(t *testing.T, s *FSGitStorage, path, content string) string {
	t.Helper()
	_, err := s.Write(context.Background(), "", "ns", "proj", path, content, nil)
	require.NoError(t, err)
	require.True(t, s.WaitForWAL(WALDrainCeiling), "WAL must drain")
	hist, err := s.GetHistory(context.Background(), "ns", "proj", path, 0)
	require.NoError(t, err)
	require.NotEmpty(t, hist)
	return hist[0].Hash // newest commit = the one just made
}

// TestRestoreFileToVersion_LiveEarlierVersion: restoring a live file to an earlier
// version makes a NEW commit; history shows original + intervening + restore, with
// nothing rewritten (§4.1).
func TestRestoreFileToVersion_LiveEarlierVersion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_LiveEarlierVersion")()
	s := newTestStorage(t)
	ctx := context.Background()

	v1 := writeCommitted(t, s, "a.md", "content v1")
	v2 := writeCommitted(t, s, "a.md", "content v2")
	v3 := writeCommitted(t, s, "a.md", "content v3")
	require.NotEqual(t, v1, v3)

	histBefore, _ := s.GetHistory(context.Background(), "ns", "proj", "a.md", 0)
	require.Len(t, histBefore, 3)

	etag, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "a.md", v1, nil)
	require.NoError(t, err)
	assert.True(t, changed, "restoring to a different version must write")
	assert.NotEmpty(t, etag)
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	cur, _, err := s.ReadFileWithETag("ns", "proj", "a.md")
	require.NoError(t, err)
	assert.Equal(t, "content v1", cur, "current content must equal the restored version")

	// History intact: the three originals are still present, plus the restore on top.
	histAfter, _ := s.GetHistory(context.Background(), "ns", "proj", "a.md", 0)
	require.Len(t, histAfter, 4, "restore must be a NEW commit, nothing rewritten")
	assert.Equal(t, v3, histAfter[1].Hash, "intervening commit v3 unchanged")
	assert.Equal(t, v2, histAfter[2].Hash, "intervening commit v2 unchanged")
	assert.Equal(t, v1, histAfter[3].Hash, "original commit v1 unchanged")
	// §3.4: the restore commit's subject identifies the source version.
	assert.Contains(t, histAfter[0].Message, "Restore a.md to content at "+v1[:12],
		"restore commit message must identify the source version")
	_ = v2
}

// TestRestoreFileToVersion_NoOp: restoring to the version that already matches HEAD's
// content performs no write and makes no new commit (§4.2).
func TestRestoreFileToVersion_NoOp(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_NoOp")()
	s := newTestStorage(t)
	ctx := context.Background()

	_ = writeCommitted(t, s, "a.md", "content v1")
	v2 := writeCommitted(t, s, "a.md", "content v2") // current content == v2

	histBefore, _ := s.GetHistory(context.Background(), "ns", "proj", "a.md", 0)
	nBefore := len(histBefore)

	etag, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "a.md", v2, nil)
	require.NoError(t, err)
	assert.False(t, changed, "restoring to the already-current version must be a no-op")
	assert.NotEmpty(t, etag, "no-op still returns the current etag")
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	histAfter, _ := s.GetHistory(context.Background(), "ns", "proj", "a.md", 0)
	assert.Len(t, histAfter, nBefore, "the no-op must create NO new commit")
}

// TestRestoreFileToVersion_UndeletesDeletedFile: a currently-deleted file is restored
// (un-deleted) forward-only when a version is specified — where the two tools' cases
// meet (§3.3 / §4.3).
func TestRestoreFileToVersion_UndeletesDeletedFile(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_UndeletesDeletedFile")()
	s := newTestStorage(t)
	ctx := context.Background()

	v1 := writeCommitted(t, s, "gone.md", "the content before deletion")
	require.NoError(t, s.Delete(ctx, "", "ns", "proj", "gone.md", nil))
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	_, _, rerr := s.ReadFileWithETag("ns", "proj", "gone.md")
	require.Error(t, rerr, "precondition: file is deleted")

	_, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "gone.md", v1, nil)
	require.NoError(t, err)
	assert.True(t, changed, "restoring a deleted file must write (un-delete)")
	require.True(t, s.WaitForWAL(WALDrainCeiling))

	cur, _, err := s.ReadFileWithETag("ns", "proj", "gone.md")
	require.NoError(t, err, "file must be readable again after restore")
	assert.Equal(t, "the content before deletion", cur)
}

// TestRestoreFileToVersion_EdgeErrors: distinguishable errors for a missing commit
// and a path that did not exist at the commit (§3.3 / §4.4).
func TestRestoreFileToVersion_EdgeErrors(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_EdgeErrors")()
	s := newTestStorage(t)
	ctx := context.Background()

	good := writeCommitted(t, s, "exists.md", "hi")

	// (a) commit does not exist.
	_, _, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "exists.md",
		"0000000000000000000000000000000000000000", nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRestoreCommitNotFound), "missing commit must be ErrRestoreCommitNotFound, got: %v", err)

	// (b) path did not exist at that (valid) commit.
	_, _, err = s.RestoreFileToVersion(ctx, "", "ns", "proj", "never-existed.md", good, nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrRestorePathNotAtCommit), "absent-at-commit must be ErrRestorePathNotAtCommit, got: %v", err)

	// The two are distinguishable.
	assert.False(t, errors.Is(err, ErrRestoreCommitNotFound))
}

// TestRestoreFileToVersion_RoundTrip: A → B → A accumulates history cleanly and the
// content is correct at each step (§4.5).
func TestRestoreFileToVersion_RoundTrip(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_RoundTrip")()
	s := newTestStorage(t)
	ctx := context.Background()

	vA := writeCommitted(t, s, "rt.md", "state A")
	vB := writeCommitted(t, s, "rt.md", "state B") // current == B

	// restore to A
	_, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "rt.md", vA, nil)
	require.NoError(t, err)
	assert.True(t, changed)
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	cur, _, _ := s.ReadFileWithETag("ns", "proj", "rt.md")
	assert.Equal(t, "state A", cur)

	// restore to B
	_, changed, err = s.RestoreFileToVersion(ctx, "", "ns", "proj", "rt.md", vB, nil)
	require.NoError(t, err)
	assert.True(t, changed)
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	cur, _, _ = s.ReadFileWithETag("ns", "proj", "rt.md")
	assert.Equal(t, "state B", cur)

	// back to A
	_, changed, err = s.RestoreFileToVersion(ctx, "", "ns", "proj", "rt.md", vA, nil)
	require.NoError(t, err)
	assert.True(t, changed)
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	cur, _, _ = s.ReadFileWithETag("ns", "proj", "rt.md")
	assert.Equal(t, "state A", cur)

	// 2 originals + 3 restores = 5 commits, nothing rewritten.
	hist, _ := s.GetHistory(context.Background(), "ns", "proj", "rt.md", 0)
	assert.Len(t, hist, 5, "history accumulates forward-only")
}
