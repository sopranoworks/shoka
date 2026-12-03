package catalog

import (
	"fmt"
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

	require.NoError(t, c.BackfillCommitTimes(map[string]time.Time{}, 0))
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
	}, 0))

	got, err := c.CommitTimes([]string{"a.md", "b.md"})
	require.NoError(t, err)
	require.True(t, got["a.md"].Equal(newer), "the land's stamp survives the backfill")
	require.True(t, got["b.md"].Equal(older), "an unstamped path takes the walk's value")
}

// A walk made before the record was dropped is of the history before: it is not
// written, and nothing is marked complete over it.
func TestCommitTimes_AWalkFromBeforeTheRecordWasDroppedIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitTimes_AWalkFromBeforeTheRecordWasDroppedIsRefused")()
	c := newTestCatalog(t)
	since, err := c.CommitTimesForgotten()
	require.NoError(t, err)
	require.NoError(t, c.ForgetCommitTimes()) // while the walk runs

	err = c.BackfillCommitTimes(map[string]time.Time{"a.md": time.Unix(1, 0)}, since)
	require.ErrorIs(t, err, ErrCommitTimesForgotten)
	done, err := c.CommitTimesComplete()
	require.NoError(t, err)
	require.False(t, done)
	got, err := c.CommitTimes([]string{"a.md"})
	require.NoError(t, err)
	require.Empty(t, got)

	since, err = c.CommitTimesForgotten()
	require.NoError(t, err)
	many := map[string]time.Time{}
	for i := 0; i < 2*commitTimesPerTx+1; i++ {
		many[fmt.Sprintf("f%04d.md", i)] = time.Unix(int64(i+1), 0)
	}
	require.NoError(t, c.BackfillCommitTimes(many, since))
	done, err = c.CommitTimesComplete()
	require.NoError(t, err)
	require.True(t, done)
	paths := make([]string, 0, len(many))
	for p := range many {
		paths = append(paths, p)
	}
	got, err = c.CommitTimes(paths)
	require.NoError(t, err)
	require.Len(t, got, len(many))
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
