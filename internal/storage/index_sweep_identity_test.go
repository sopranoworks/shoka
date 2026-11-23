package storage

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/storage/index"
	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// referenceFingerprint is the index ReplaceAll builds from the working tree — the repair as
// it was before it was made incremental — fingerprinted.
func referenceFingerprint(t *testing.T, s *FSGitStorage, ns, proj, head string) string {
	t.Helper()
	pp, err := s.getProjectPath(ns, proj)
	require.NoError(t, err)
	records, lex, werr := workingTreeIndexRecords(pp, func(rel string) recency.Order { return s.orderOf(ns, proj, rel) })
	require.NoError(t, werr)
	ref, cerr := index.Create(filepath.Join(t.TempDir(), "ref.index.db"), ns, proj, recency.KeyLen)
	require.NoError(t, cerr)
	defer ref.Close()
	require.NoError(t, ref.ReplaceAll(records, lex, head))
	fp, ferr := ref.Fingerprint()
	require.NoError(t, ferr)
	return fp
}

func identityProject(t *testing.T) *FSGitStorage {
	t.Helper()
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	for p, c := range map[string]string{
		"a.md":                "# Alpha\n\nthe quick brown fox, see [b](b.md)\n",
		"b.md":                "bravo bravo bravo and 日本語のテキストです。形態素解析\n",
		"dir/2026-11-02-c.md": "dated note about caching\n",
		"dir/empty.md":        "",
		"z.txt":               "plain text\twith\ttabs and ÄÖÜ upper-case\n",
	} {
		_, err := s.Write(ctx, "sess", "ns", "proj", p, c, nil)
		require.NoError(t, err)
	}
	drain(t, s)
	return s
}

// The index the per-document repair produces is, key for key and byte for byte, the one
// ReplaceAll produced from the same tree — from nothing, and from an index that is wrong in
// each way a repair exists for.
func TestIndexSweep_TheRepairProducesWhatReplaceAllProduced(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexSweep_TheRepairProducesWhatReplaceAllProduced")()

	t.Run("from nothing", func(t *testing.T) {
		s := identityProject(t)
		evictIndexHandle(s, "ns", "proj")
		s.removeIndexFile("ns", "proj")
		s.reconcileIndex("ns", "proj")
		head, _ := s.headCommit("ns", "proj")
		got, err := openIndexRO(t, s, "ns", "proj").Fingerprint()
		require.NoError(t, err)
		require.Equal(t, referenceFingerprint(t, s, "ns", "proj", head), got)
	})

	t.Run("from an index that is stale in every way", func(t *testing.T) {
		s := identityProject(t)
		ctx := context.Background()
		pp, _ := s.getProjectPath("ns", "proj")
		// A file changed behind the index's back, one removed behind it, one added behind
		// it, and one whose ordering key and statistics are gone.
		require.NoError(t, os.WriteFile(filepath.Join(pp, "a.md"), []byte("# Alpha changed\n\nentirely different words\n"), 0o644))
		require.NoError(t, os.Remove(filepath.Join(pp, "z.txt")))
		require.NoError(t, os.WriteFile(filepath.Join(pp, "new.md"), []byte("never indexed\n"), 0o644))
		ix := openIndexRO(t, s, "ns", "proj")
		require.NoError(t, ix.LexSetOrder("b.md", recency.At(time.Unix(1_000_000_000, 0).UTC()).Key()))
		require.NoError(t, ix.DeleteRecord("dir/empty.md"))
		require.NoError(t, ix.SetMeta(index.MetaLexN, "999")) // a diverged counter
		_ = ctx
		s.reconcileIndex("ns", "proj")
		head, _ := s.headCommit("ns", "proj")
		got, err := ix.Fingerprint()
		require.NoError(t, err)
		require.Equal(t, referenceFingerprint(t, s, "ns", "proj", head), got)
	})
}
