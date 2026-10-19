package storage

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the multi-second `time.After` in every select is a HANG bound on an in-process
// handoff: a sweep goroutine reaching a channel, whose worst measured latency here is
// testspan.InProcessLatency (81µs under -race), after at most one WAL drain, whose worst
// measured value is storage.walDrainMeasured (9.581s, from 738 instrumented drains on
// 2026-09-11). It cannot be reached by a slow pass, only by one that stopped, and no
// recorded run has reached it.
//
// NOT A CEILING — a sub-second `time.After` that follows a negative check is how long the
// test is willing to say the thing did NOT happen. That number is part of the subject.

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// newCommitTimesFixture is newTestStorage with the base dir exposed, so tests
// can reach the sibling DB files and the project's git directory.
func newCommitTimesFixture(t *testing.T) (*FSGitStorage, string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "shoka-committimes-*")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	require.NoError(t, s.CreateProject("ns", "proj"))
	return s, dir
}

// requireSameInstants compares two path→time maps by INSTANT (time.Time.Equal),
// not by require.Equal, which reflect-compares zone data: the walk carries the
// decoded commit's zone offset while the record stores UTC — same instant,
// different location.
func requireSameInstants(t *testing.T, want, got map[string]time.Time) {
	t.Helper()
	require.Len(t, got, len(want))
	for p, w := range want {
		g, ok := got[p]
		require.True(t, ok, "missing %s", p)
		require.True(t, g.Equal(w), "%s: %v != %v", p, g, w)
	}
}

// headCommitDate returns the committer time of the project's newest commit.
func headCommitDate(t *testing.T, s *FSGitStorage) time.Time {
	t.Helper()
	hist, err := s.GetHistory("ns", "proj", "", 1)
	require.NoError(t, err)
	require.NotEmpty(t, hist)
	return hist[0].CommitDate
}

// The commit-land hook records the landed commit's instant, and it is the SAME
// instant the git signature carries — one now, two copies, exact equality.
func TestCommitLandRecordsThePathsInstant(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCommitLandRecordsThePathsInstant")()
	s, _ := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)

	cat := s.catalogForRead("ns", "proj")
	require.NotNil(t, cat)
	got, err := cat.CommitTimes([]string{"a.md"})
	require.NoError(t, err)
	require.Contains(t, got, "a.md")
	require.True(t, got["a.md"].Equal(headCommitDate(t, s)),
		"the record and the commit signature are copies of one instant")

	// The marker is set by the reader's backfill, not by the land hook.
	done, err := cat.CommitTimesComplete()
	require.NoError(t, err)
	require.False(t, done)
	_, err = s.LastCommitTimes("ns", "proj", []string{"a.md"})
	require.NoError(t, err)
	done, err = cat.CommitTimesComplete()
	require.NoError(t, err)
	require.True(t, done, "the first read backfills and marks complete")
}

// The record answers exactly what the walk answers, for live paths — the
// record-vs-walk equality the whole change rests on. The fixture exercises
// write, rewrite, move and a never-committed path.
func TestLastCommitTimesMatchesTheWalkOnLivePaths(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLastCommitTimesMatchesTheWalkOnLivePaths")()
	s, dir := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)
	_, err = s.WriteFileVersioned("ns", "proj", "b.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)
	_, err = s.WriteFileVersioned("ns", "proj", "a.md", "v2", "")
	require.NoError(t, err)
	drain(t, s)
	_, _, err = s.Move(context.Background(), "", "ns", "proj", "b.md", "sub/c.md", nil)
	require.NoError(t, err)
	drain(t, s)

	paths := []string{"a.md", "sub/c.md", "never-committed.md"}
	rec, err := s.LastCommitTimes("ns", "proj", paths)
	require.NoError(t, err)
	walk, err := walkLastCommitTimes(filepath.Join(dir, "ns", "proj"), paths)
	require.NoError(t, err)
	requireSameInstants(t, walk, rec)
	require.NotContains(t, rec, "never-committed.md")
	require.Contains(t, rec, "sub/c.md",
		"a moved document keeps its recency signal (the Stats-based walk lost it)")
	require.Len(t, rec, 2)
}

// Under a present marker the answer needs no git at all: with the project's
// .git renamed away, present paths still answer from the record and a
// never-committed path is absent — with no walk, because no walk is possible.
func TestMarkedProjectAnswersWithoutGit(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMarkedProjectAnswersWithoutGit")()
	s, dir := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)
	want, err := s.LastCommitTimes("ns", "proj", []string{"a.md"}) // backfills + marks
	require.NoError(t, err)
	require.Contains(t, want, "a.md")

	gitDir := filepath.Join(dir, "ns", "proj", ".git")
	require.NoError(t, os.Rename(gitDir, gitDir+"-off"))
	t.Cleanup(func() { _ = os.Rename(gitDir+"-off", gitDir) })

	got, err := s.LastCommitTimes("ns", "proj", []string{"a.md", "pending.md"})
	require.NoError(t, err)
	require.True(t, got["a.md"].Equal(want["a.md"]))
	require.NotContains(t, got, "pending.md",
		"a path with no landed commit is absent — a bucket miss, not an EOF walk")
}

// A delete drops the record; a move retires the source and stamps the
// destination with the move commit's instant.
func TestDeleteDropsAndMoveRedirectsTheRecord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeleteDropsAndMoveRedirectsTheRecord")()
	s, _ := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)

	_, _, err = s.Move(context.Background(), "", "ns", "proj", "a.md", "b.md", nil)
	require.NoError(t, err)
	drain(t, s)
	cat := s.catalogForRead("ns", "proj")
	require.NotNil(t, cat)
	got, err := cat.CommitTimes([]string{"a.md", "b.md"})
	require.NoError(t, err)
	require.NotContains(t, got, "a.md", "the move retired the source's record")
	require.True(t, got["b.md"].Equal(headCommitDate(t, s)), "the destination carries the move commit's instant")

	require.NoError(t, s.DeleteFile("ns", "proj", "b.md"))
	drain(t, s)
	got, err = cat.CommitTimes([]string{"b.md"})
	require.NoError(t, err)
	require.NotContains(t, got, "b.md", "the delete dropped the record")
}

// An identical rewrite lands no commit (commitEntry's newTree == baseTree
// early return), so the recorded instant must not move.
func TestIdenticalRewriteLeavesTheInstantUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIdenticalRewriteLeavesTheInstantUnchanged")()
	s, _ := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "same", "")
	require.NoError(t, err)
	drain(t, s)
	first, err := s.LastCommitTimes("ns", "proj", []string{"a.md"})
	require.NoError(t, err)

	_, err = s.WriteFileVersioned("ns", "proj", "a.md", "same", "")
	require.NoError(t, err)
	drain(t, s)
	hist, err := s.GetHistory("ns", "proj", "", 0)
	require.NoError(t, err)
	require.Len(t, hist, 1, "an identical rewrite lands no commit")
	again, err := s.LastCommitTimes("ns", "proj", []string{"a.md"})
	require.NoError(t, err)
	require.True(t, again["a.md"].Equal(first["a.md"]))
}

// The backfill classifies with commitTreeChanges: a path whose NEWEST touching
// commit removed it is decided-but-not-recorded, so the rebuilt record covers
// live paths — the same shape the land hook maintains.
func TestBackfillSkipsPathsWhoseNewestTouchRemovedThem(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBackfillSkipsPathsWhoseNewestTouchRemovedThem")()
	s, dir := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "gone.md", "v1", "")
	require.NoError(t, err)
	_, err = s.WriteFileVersioned("ns", "proj", "kept.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)
	require.NoError(t, s.DeleteFile("ns", "proj", "gone.md"))
	drain(t, s)
	require.NoError(t, s.Close())

	// Remove the catalog so a fresh store must backfill from history alone.
	// StartupInit is the documented rebuild path: it recreates the missing
	// catalog from git HEAD — WITHOUT the completeness marker, which only the
	// reader's backfill sets.
	require.NoError(t, os.Remove(filepath.Join(dir, "ns", "@proj.project.db")))
	s2, err := NewFSGitStorage(dir)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })
	s2.StartupInit(context.Background())

	got, err := s2.LastCommitTimes("ns", "proj", []string{"kept.md", "gone.md"})
	require.NoError(t, err)
	require.Contains(t, got, "kept.md")
	require.NotContains(t, got, "gone.md", "a deleted path gets no record from the backfill")
	cat := s2.catalogForRead("ns", "proj")
	require.NotNil(t, cat)
	done, err := cat.CommitTimesComplete()
	require.NoError(t, err)
	require.True(t, done)
}

// The recovery commit — the second commit funnel — is covered without a hook:
// finishRecovery rebuilds the catalog, the rebuild loses the completeness
// marker, and the next read backfills from git, deriving the recovery
// commit's instant. This pins that mechanism end to end.
func TestRecoveryCommitIsCovered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRecoveryCommitIsCovered")()
	s, dir := newCommitTimesFixture(t)
	_, err := s.WriteFileVersioned("ns", "proj", "a.md", "v1", "")
	require.NoError(t, err)
	drain(t, s)
	_, err = s.LastCommitTimes("ns", "proj", []string{"a.md"}) // marker set pre-recovery
	require.NoError(t, err)

	// Drift: hand-edit the tracked file outside Shoka's write path.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ns", "proj", "a.md"), []byte("drifted"), 0o644))
	hash, err := s.RepairTrackedChanges(context.Background(), "ns", "proj")
	require.NoError(t, err)
	require.NotEmpty(t, hash, "the drift must actually produce a recovery commit")

	// The recovery rebuilt the catalog: the marker is gone, so the record is
	// not trusted stale — the next read re-derives it, recovery commit included.
	cat := s.catalogForRead("ns", "proj")
	require.NotNil(t, cat)
	done, err := cat.CommitTimesComplete()
	require.NoError(t, err)
	require.False(t, done, "the rebuild dropped the marker; nothing trusts a wiped record")

	got, err := s.LastCommitTimes("ns", "proj", []string{"a.md"})
	require.NoError(t, err)
	require.True(t, got["a.md"].Equal(headCommitDate(t, s)),
		"the backfilled record carries the recovery commit's instant")
}

// The §7 ordering assertion: a search orders identically whether the instant
// came from the record or from a walk. The fixture is built so DATES decide —
// every document carries no filename date (so DateLabel falls back to the
// commit day) and every commit lands on the same day, so the shipped
// comparator's same-day tie-break (Hit.Modified) is the only ordering signal.
// The orderings compared are produced by the SHIPPED rules — HitLater,
// TemporalRanks, and the keep-the-newest reservation the ranking applies
// (search.C.keptAdditions, mirrored here over hits because this test's subject
// is the two SOURCES agreeing and not where the rule lives) — fed once from the
// record and once from the walk.
func TestSearchOrdersIdenticallyFromRecordAndWalk(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSearchOrdersIdenticallyFromRecordAndWalk")()
	s, dir := newCommitTimesFixture(t)
	paths := []string{"alpha.md", "beta.md", "gamma.md", "delta.md"}
	for _, p := range paths {
		_, err := s.WriteFileVersioned("ns", "proj", p, "shared subject matter", "")
		require.NoError(t, err)
		drain(t, s)
		// Git persists signature times at SECOND precision, so distinct
		// instants require distinct seconds: wait out the landed commit's
		// second before the next write. Bounded at ~1s per file.
		landed := headCommitDate(t, s)
		for !time.Now().Truncate(time.Second).After(landed.Truncate(time.Second)) {
			time.Sleep(25 * time.Millisecond)
		}
	}

	rec, err := s.LastCommitTimes("ns", "proj", paths)
	require.NoError(t, err)
	walk, err := walkLastCommitTimes(filepath.Join(dir, "ns", "proj"), paths)
	require.NoError(t, err)

	orderingOf := func(times map[string]time.Time) ([]string, []int, []string) {
		hits := make([]librarian.Hit, 0, len(paths))
		for _, p := range paths {
			hits = append(hits, librarian.Hit{Path: p, Snippet: "s", Modified: times[p]})
		}
		// The dates must actually decide: every hit is dated, all on one day.
		for _, h := range hits {
			require.NotEmpty(t, librarian.DateLabel(h))
			require.Equal(t, librarian.DateLabel(hits[0]), librarian.DateLabel(h))
		}
		sorted := append([]librarian.Hit(nil), hits...)
		sort.SliceStable(sorted, func(i, j int) bool { return librarian.HitLater(sorted[i], sorted[j]) })
		var order []string
		for _, h := range sorted {
			order = append(order, h.Path)
		}
		ranks, dated := librarian.TemporalRanks(hits)
		require.Equal(t, len(paths), dated)
		var kept []string
		for _, h := range keepNewest(hits, 2) {
			kept = append(kept, h.Path)
		}
		return order, ranks, kept
	}

	recOrder, recRanks, recKept := orderingOf(rec)
	walkOrder, walkRanks, walkKept := orderingOf(walk)
	require.Equal(t, walkOrder, recOrder, "the temporal order is identical from either source")
	require.Equal(t, walkRanks, recRanks, "the temporal ranks are identical from either source")
	require.Equal(t, walkKept, recKept, "the truncation guarantee keeps the same newest hit")
	// And the ordering is real: four distinct instants give four distinct ranks.
	require.ElementsMatch(t, []int{1, 2, 3, 4}, recRanks)
}

// keepNewest is the reservation the ranking applies at the answer's cut, over hits: the
// first limit-1 in the order given, plus the newest across the WHOLE set. It is written
// here because this test compares two SOURCES of the same instant and needs one rule
// applied to both; the rule itself lives in search.C.keptAdditions, over candidates, and
// this is not a second implementation of it that anything ships.
func keepNewest(all []librarian.Hit, limit int) []librarian.Hit {
	if limit <= 0 || len(all) <= limit {
		return all
	}
	newest := 0
	for i := 1; i < len(all); i++ {
		if librarian.HitLater(all[i], all[newest]) {
			newest = i
		}
	}
	kept := append([]librarian.Hit(nil), all[:limit-1]...)
	if newest >= limit-1 {
		return append(kept, all[newest])
	}
	return append(kept, all[limit-1])
}
