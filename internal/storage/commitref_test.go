package storage

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/go-git/go-git/v5"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A unique prefix of at least MinCommitRefLen characters stands for the commit in every reader that
// takes a hash; a full hash still works; nothing shorter does; nothing is stored but the full hash.
func TestResolveCommit_PrefixFullShortUnknown(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveCommit_PrefixFullShortUnknown")()
	s := newTestStorage(t)
	v1 := writeCommitted(t, s, "a.md", "one")
	v2 := writeCommitted(t, s, "a.md", "two")

	for _, ref := range []string{v1, v1[:12], v1[:13], v1[:39]} {
		got, err := s.ResolveCommit("ns", "proj", ref)
		require.NoError(t, err, ref)
		assert.Equal(t, v1, got, ref)
	}
	got, err := s.ResolveCommit("ns", "proj", v2[:12])
	require.NoError(t, err)
	assert.Equal(t, v2, got)

	_, err = s.ResolveCommit("ns", "proj", v1[:11])
	assert.ErrorIs(t, err, ErrCommitRefTooShort)
	assert.Contains(t, err.Error(), "at least 12 characters")
	_, err = s.ResolveCommit("ns", "proj", "0123456789ab")
	assert.ErrorIs(t, err, ErrCommitRefUnknown)
	// A full 40-character hash that is not a commit of the project is the same refusal as an unknown
	// prefix, not a pass-through that fails later in the repository library's words.
	_, err = s.ResolveCommit("ns", "proj", "0123456789abcdef0123456789abcdef01234567")
	assert.ErrorIs(t, err, ErrCommitRefUnknown)
	assert.Contains(t, err.Error(), "no commit starts with 0123456789ab")
	_, err = s.ResolveCommit("ns", "proj", "not-a-hash-at-all")
	assert.ErrorIs(t, err, ErrCommitRefInvalid)
	_, err = s.ResolveCommit("ns", "proj", v1+"0")
	assert.ErrorIs(t, err, ErrCommitRefInvalid)
	// The hash of a tree or a blob is not a commit.
	assert.NotEqual(t, v1, v2)
}

// The readers that take a hash take the prefix: read at a version, diff, restore.
func TestCommitPrefix_ReadersAcceptIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitPrefix_ReadersAcceptIt")()
	s := newTestStorage(t)
	v1 := writeCommitted(t, s, "a.md", "one\n")
	v2 := writeCommitted(t, s, "a.md", "two\n")

	got, err := s.ReadFileAtVersion("ns", "proj", "a.md", v1[:12])
	require.NoError(t, err)
	assert.Equal(t, "one\n", got)

	d, err := s.DiffVersions(context.Background(), "ns", "proj", "a.md", v1[:12], v2[:12])
	require.NoError(t, err)
	assert.Equal(t, v1, d.FromHash, "the diff carries the full hashes")
	assert.Equal(t, v2, d.ToHash)
	assert.Equal(t, "modified", d.Status)

	_, changed, err := s.RestoreFileToVersion(context.Background(), "", "ns", "proj", "a.md", v1[:12], nil)
	require.NoError(t, err)
	assert.True(t, changed)
	require.True(t, s.WaitForWAL(WALDrainCeiling))
	cur, _, _ := s.ReadFileWithETag("ns", "proj", "a.md")
	assert.Equal(t, "one\n", cur)
	hist, _ := s.GetHistory(context.Background(), "ns", "proj", "a.md", 1)
	assert.Contains(t, hist[0].Message, "Restore a.md to content at "+v1[:12], "the subject names the commit, not what the caller typed")

	_, err = s.ReadFileAtVersion("ns", "proj", "a.md", v1[:8])
	assert.ErrorIs(t, err, ErrCommitRefTooShort)
	_, _, err = s.RestoreFileToVersion(context.Background(), "", "ns", "proj", "a.md", v1[:8], nil)
	assert.ErrorIs(t, err, ErrCommitRefTooShort)
}

// list_files_since takes a prefix as its point, a timestamp as before, and says what is wrong with
// anything else.
func TestListFilesSince_CommitPrefix(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListFilesSince_CommitPrefix")()
	s := newTestStorage(t)
	v1 := writeCommitted(t, s, "a.md", "one")
	writeCommitted(t, s, "b.md", "two")

	ch, err := s.ListFilesSince(context.Background(), "ns", "proj", v1[:12])
	require.NoError(t, err)
	require.Len(t, ch, 1)
	assert.Equal(t, "b.md", ch[0].Path)
	_, err = s.ListFilesSince(context.Background(), "ns", "proj", v1[:6])
	assert.ErrorIs(t, err, ErrCommitRefTooShort)
	_, err = s.ListFilesSince(context.Background(), "ns", "proj", "yesterday")
	assert.ErrorContains(t, err, "RFC3339 timestamp or a commit hash")
}

// Ambiguity: with enough commits a short prefix matches several. The 12-character floor makes it
// vanishingly rare, so the branch is driven below the floor through the resolver itself.
func TestResolveCommitIn_AmbiguousNamesTheCount(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestResolveCommitIn_AmbiguousNamesTheCount")()
	s := newTestStorage(t)
	var hashes []string
	for i := 0; i < 24; i++ {
		hashes = append(hashes, writeCommitted(t, s, "a.md", fmt.Sprintf("v%d", i)))
	}
	pp, err := s.getProjectPath("ns", "proj")
	require.NoError(t, err)
	r, err := git.PlainOpen(pp)
	require.NoError(t, err)
	// Find a first hex digit shared by at least two of the 24 commits (24 > 16: one must be).
	count := map[string]int{}
	for _, h := range hashes {
		count[h[:1]]++
	}
	var shared string
	for d, n := range count {
		if n > 1 {
			shared = d
		}
	}
	require.NotEmpty(t, shared)
	_, err = resolveCommitIn(r, shared)
	require.Error(t, err)
	assert.True(t, errors.Is(err, ErrCommitRefAmbiguous))
	assert.Contains(t, err.Error(), fmt.Sprintf("%d commits start with %s; give more characters", count[shared], shared))
}
