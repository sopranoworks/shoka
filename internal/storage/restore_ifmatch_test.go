package storage

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func historyLen(t *testing.T, s *FSGitStorage, path string) int {
	t.Helper()
	h, err := s.GetHistory(context.Background(), "ns", "proj", path, 0)
	require.NoError(t, err)
	return len(h)
}

// TestRestoreFileToVersion_IfMatch_StaleConflict: a supplied if_match that no longer
// matches (and a write WOULD occur) is rejected with a *VersionConflictError, and NO
// commit is made (§3.2).
func TestRestoreFileToVersion_IfMatch_StaleConflict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_IfMatch_StaleConflict")()
	s := newTestStorage(t)
	ctx := context.Background()
	v1 := writeCommitted(t, s, "a.md", "V1")
	_ = writeCommitted(t, s, "a.md", "V2") // current content is V2
	before := historyLen(t, s, "a.md")

	stale := sha256Hex([]byte("V1")) // != current etag (which is sha256("V2"))
	_, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "a.md", v1, &stale)
	require.Error(t, err)
	var vce *VersionConflictError
	require.True(t, errors.As(err, &vce), "stale if_match must be a *VersionConflictError, got %v", err)
	assert.False(t, changed)
	s.WaitForWAL(WALDrainCeiling)
	assert.Equal(t, before, historyLen(t, s, "a.md"), "a rejected conditional restore must make NO commit")
	cur, _, _ := s.ReadFileWithETag("ns", "proj", "a.md")
	assert.Equal(t, "V2", cur, "content unchanged after the conflict")
}

// TestRestoreFileToVersion_IfMatch_FreshSucceeds: the current etag lets the restore land.
func TestRestoreFileToVersion_IfMatch_FreshSucceeds(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_IfMatch_FreshSucceeds")()
	s := newTestStorage(t)
	ctx := context.Background()
	v1 := writeCommitted(t, s, "a.md", "V1")
	_ = writeCommitted(t, s, "a.md", "V2")
	_, cur, _ := s.ReadFileWithETag("ns", "proj", "a.md") // current (fresh) etag

	_, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "a.md", v1, &cur)
	require.NoError(t, err)
	assert.True(t, changed)
	s.WaitForWAL(WALDrainCeiling)
	got, _, _ := s.ReadFileWithETag("ns", "proj", "a.md")
	assert.Equal(t, "V1", got)
}

// TestRestoreFileToVersion_IfMatch_NoOpIgnoresStale is the §0 decision, made explicit:
// when the content ALREADY matches the requested version, the restore is a no-op and
// succeeds REGARDLESS of a stale if_match — because no overwrite occurs, so there is
// nothing for if_match to guard.
func TestRestoreFileToVersion_IfMatch_NoOpIgnoresStale(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_IfMatch_NoOpIgnoresStale")()
	s := newTestStorage(t)
	ctx := context.Background()
	v1 := writeCommitted(t, s, "a.md", "V1") // current content == V1 already
	before := historyLen(t, s, "a.md")

	stale := sha256Hex([]byte("not-the-current-etag"))
	etag, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "a.md", v1, &stale)
	require.NoError(t, err, "a no-op restore must succeed even with a stale if_match (no overwrite to guard)")
	assert.False(t, changed, "already at that version → no_change")
	assert.NotEmpty(t, etag)
	s.WaitForWAL(WALDrainCeiling)
	assert.Equal(t, before, historyLen(t, s, "a.md"), "no-op makes no commit")
}

// TestRestoreFileToVersion_IfMatch_RaceCleanConflict is the behavior this directive
// exists to enable (§3.5): where an unconditional restore would SILENTLY overwrite a
// concurrent write, a conditional one now loses cleanly with a conflict.
func TestRestoreFileToVersion_IfMatch_RaceCleanConflict(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRestoreFileToVersion_IfMatch_RaceCleanConflict")()
	// Deterministic form: the concurrent write has already landed, so the restore's
	// if_match is stale — it must conflict and write nothing, rather than clobber.
	{
		s := newTestStorage(t)
		ctx := context.Background()
		orig := writeCommitted(t, s, "r.md", "ORIGINAL")
		_, staleEtag, _ := s.ReadFileWithETag("ns", "proj", "r.md") // etag of ORIGINAL
		_ = writeCommitted(t, s, "r.md", "EDITED")                  // concurrent write wins
		before := historyLen(t, s, "r.md")

		_, changed, err := s.RestoreFileToVersion(ctx, "", "ns", "proj", "r.md", orig, &staleEtag)
		var vce *VersionConflictError
		require.True(t, errors.As(err, &vce), "restore must lose cleanly with a conflict, got %v", err)
		assert.False(t, changed)
		s.WaitForWAL(WALDrainCeiling)
		assert.Equal(t, before, historyLen(t, s, "r.md"), "the losing restore must NOT overwrite (no commit)")
		cur, _, _ := s.ReadFileWithETag("ns", "proj", "r.md")
		assert.Equal(t, "EDITED", cur, "the concurrent write survives; the restore did not clobber it")
	}

	// Concurrent form (run under -race): restore(if_match=E) racing a blind write. The
	// restore result is always either success or a clean *VersionConflictError — never a
	// panic, race, or silent torn state.
	{
		s := newTestStorage(t)
		ctx := context.Background()
		orig := writeCommitted(t, s, "c.md", "ORIGINAL")
		_, eOrig, _ := s.ReadFileWithETag("ns", "proj", "c.md")
		var wg sync.WaitGroup
		var restoreErr, writeErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			_, _, restoreErr = s.RestoreFileToVersion(ctx, "", "ns", "proj", "c.md", orig, &eOrig)
		}()
		go func() {
			defer wg.Done()
			_, writeErr = s.Write(ctx, "", "ns", "proj", "c.md", "CONCURRENT", nil)
		}()
		wg.Wait()
		s.WaitForWAL(WALDrainCeiling)
		if restoreErr != nil {
			var vce *VersionConflictError
			assert.True(t, errors.As(restoreErr, &vce), "restore may only fail with a conflict, got %v", restoreErr)
		}
		assert.NoError(t, writeErr)
	}
}

// TestReviveFile_IfMatch: the empty-content etag asserts "still deleted"; a wrong or
// re-created target conflicts instead of overwriting.
func TestReviveFile_IfMatch(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReviveFile_IfMatch")()
	ctx := context.Background()
	s := newDeletedLogStorage(t, DeletedLogOptions{})
	mustWrite(t, s, "a.md", "alpha")
	drainWAL(t, s)
	require.NoError(t, s.DeleteFile("ns", "proj", "a.md"))
	drainWAL(t, s)

	emptyEtag := sha256Hex(nil)

	// (a) a NON-absent if_match on a still-deleted file → conflict (current etag is empty).
	wrong := sha256Hex([]byte("nope"))
	err := s.ReviveFile(ctx, "ns", "proj", "a.md", "", &wrong)
	var vce *VersionConflictError
	require.True(t, errors.As(err, &vce), "wrong if_match must conflict, got %v", err)
	assert.Equal(t, emptyEtag, vce.Current, "current etag of a deleted file is the empty-content etag")

	// (b) the empty-content etag asserts 'still deleted' → revive succeeds.
	require.NoError(t, s.ReviveFile(ctx, "ns", "proj", "a.md", "", &emptyEtag))
	drainWAL(t, s)
	got, _, rerr := s.ReadFileWithETag("ns", "proj", "a.md")
	require.NoError(t, rerr, "file must be back after a conditional revive")
	assert.Equal(t, "alpha", got)

	// (c) if the file is NOT deleted (present), the empty-content etag conflicts —
	// a concurrent re-creation cannot be silently clobbered by a revive.
	err = s.ReviveFile(ctx, "ns", "proj", "a.md", "", &emptyEtag)
	require.True(t, errors.As(err, &vce), "reviving a present file with the 'still deleted' etag must conflict, got %v", err)
}
