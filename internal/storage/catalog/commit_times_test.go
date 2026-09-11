package catalog

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
	bolt "go.etcd.io/bbolt"
)

func newTestCatalog(t *testing.T) *Catalog {
	t.Helper()
	c, err := Create(filepath.Join(t.TempDir(), "@p.project.db"), "ns", "p")
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func TestCommitTimes_PutReadDrop(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitTimes_PutReadDrop")()
	c := newTestCatalog(t)
	t1 := time.Date(2026, 8, 17, 10, 0, 0, 12345, time.UTC)

	require.NoError(t, c.PutCommitTime("reports/a.md", t1))
	got, err := c.CommitTimes([]string{"reports/a.md", "missing.md"})
	require.NoError(t, err)
	require.Len(t, got, 1, "a missing key is absent from the result, not a zero value")
	require.True(t, got["reports/a.md"].Equal(t1), "nanosecond precision survives the round trip")

	require.NoError(t, c.DropCommitTime("reports/a.md"))
	got, err = c.CommitTimes([]string{"reports/a.md"})
	require.NoError(t, err)
	require.Empty(t, got)
	require.NoError(t, c.DropCommitTime("reports/a.md"), "drop is idempotent")
}

func TestCommitTimes_MarkerIsAbsentUntilBackfill(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitTimes_MarkerIsAbsentUntilBackfill")()
	c := newTestCatalog(t)
	done, err := c.CommitTimesComplete()
	require.NoError(t, err)
	require.False(t, done, "a fresh catalog has no completeness marker")

	require.NoError(t, c.BackfillCommitTimes(map[string]time.Time{}))
	done, err = c.CommitTimesComplete()
	require.NoError(t, err)
	require.True(t, done, "an empty history backfills the empty set and IS complete")
}

// The backfill's puts are if-absent: a commit that lands while the history walk
// runs stamps its own newer record, and the walk's older first-sighting must
// not overwrite it.
func TestCommitTimes_BackfillDoesNotOverwriteANewerStamp(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitTimes_BackfillDoesNotOverwriteANewerStamp")()
	c := newTestCatalog(t)
	older := time.Date(2026, 8, 16, 0, 0, 0, 0, time.UTC)
	newer := time.Date(2026, 8, 17, 0, 0, 0, 0, time.UTC)

	require.NoError(t, c.PutCommitTime("a.md", newer)) // the concurrent land
	require.NoError(t, c.BackfillCommitTimes(map[string]time.Time{
		"a.md": older, // the walk's first sighting, from before the land
		"b.md": older,
	}))

	got, err := c.CommitTimes([]string{"a.md", "b.md"})
	require.NoError(t, err)
	require.True(t, got["a.md"].Equal(newer), "the land's stamp survives the backfill")
	require.True(t, got["b.md"].Equal(older), "an unstamped path takes the walk's value")
}

// A corrupt stored value must degrade to the caller's slow-but-correct
// fallback (an error), never silently read as "no landed commit".
func TestCommitTimes_CorruptValueIsAnErrorNotAnAbsence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitTimes_CorruptValueIsAnErrorNotAnAbsence")()
	c := newTestCatalog(t)
	require.NoError(t, c.PutCommitTime("a.md", time.Now()))
	// Corrupt the record through the same bucket the reader uses.
	require.NoError(t, c.db.Update(func(tx *bolt.Tx) error {
		return tx.Bucket([]byte(commitTimesBucket)).Put([]byte("a.md"), []byte("not-a-time"))
	}))
	_, err := c.CommitTimes([]string{"a.md"})
	require.Error(t, err)
}

// The _commit_times bucket is not a directory: the walkers that iterate
// directory buckets must skip it, so records never surface as phantom files.
func TestCommitTimes_BucketIsInvisibleToDirectoryWalkers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitTimes_BucketIsInvisibleToDirectoryWalkers")()
	c := newTestCatalog(t)
	require.NoError(t, c.PutFile("real.md", FileEntry{Etag: "e", Size: 1, ModifiedAt: time.Now()}))
	require.NoError(t, c.PutCommitTime("real.md", time.Now()))
	require.NoError(t, c.PutCommitTime("ghost.md", time.Now())) // record without a FileEntry

	files, subdirs, err := c.List("")
	require.NoError(t, err)
	require.Len(t, files, 1)
	require.Equal(t, "real.md", files[0].Name)
	require.Empty(t, subdirs)

	st, err := c.Stats()
	require.NoError(t, err)
	require.Equal(t, 1, st.FileCount, "commit-time records are not files")
	require.Equal(t, 1, st.DirCount, "the _commit_times bucket is not a directory")

	// VerifyInvariant must not read a commit-time record as a FileEntry.
	violations, err := c.VerifyInvariant(t.TempDir())
	require.NoError(t, err)
	require.Len(t, violations, 1, "only the real entry is checked against the tree")
	require.Equal(t, "real.md", violations[0].Path)
}
