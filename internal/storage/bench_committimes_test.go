package storage

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// Benchmarks for the LastCommitTimes source (the 2026-08-15
// record-the-commit-time directive). This file is byte-identical across the
// campaign's columns and touches only the public surface, so at the base
// column it measures the per-search history walk and at the tip the catalog
// record — the same call, two implementations.
//
// benchCommitTimesFiles is sized so the walk has real history to traverse
// (one commit per file), and benchCommitTimesWanted models a search's hit
// list (populateModified asks for every hit path at once).
const (
	benchCommitTimesFiles  = 60
	benchCommitTimesWanted = 20
)

func setupCommitTimesBench(b *testing.B) (*FSGitStorage, []string) {
	b.Helper()
	dir, err := os.MkdirTemp("", "shoka-bench-committimes-*")
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { os.RemoveAll(dir) })
	s, err := NewFSGitStorage(dir)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	if err := s.CreateProject("ns", "proj"); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < benchCommitTimesFiles; i++ {
		if _, err := s.WriteFileVersioned("ns", "proj", fmt.Sprintf("doc-%03d.md", i),
			fmt.Sprintf("document %03d body", i), ""); err != nil {
			b.Fatal(err)
		}
	}
	if !s.WaitForWAL(60 * time.Second) {
		b.Fatal("WAL did not drain")
	}
	paths := make([]string, 0, benchCommitTimesWanted)
	for i := 0; i < benchCommitTimesWanted; i++ {
		paths = append(paths, fmt.Sprintf("doc-%03d.md", i*3))
	}
	// Warm-up: at the tip this runs the one-time backfill and sets the marker,
	// so the loop below measures the steady state; at the base it is one walk
	// like any other. Symmetric, deliberately outside the timer.
	if _, err := s.LastCommitTimes("ns", "proj", paths); err != nil {
		b.Fatal(err)
	}
	return s, paths
}

// BenchmarkLastCommitTimes_AllCommitted is the common case: every wanted path
// has a landed commit, so the base column's walk early-stops once all are
// sighted.
func BenchmarkLastCommitTimes_AllCommitted(b *testing.B) {
	s, paths := setupCommitTimesBench(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := s.LastCommitTimes("ns", "proj", paths)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) != len(paths) {
			b.Fatalf("got %d of %d", len(out), len(paths))
		}
	}
}

// BenchmarkLastCommitTimes_OnePending adds one wanted path with no landed
// commit — the write-still-pending shape every search hits right after a new
// document is written. At the base column this drives the walk to EOF of the
// whole history on EVERY call; at the tip it is one more point read that
// misses.
func BenchmarkLastCommitTimes_OnePending(b *testing.B) {
	s, paths := setupCommitTimesBench(b)
	paths = append(paths, "not-yet-committed.md")
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out, err := s.LastCommitTimes("ns", "proj", paths)
		if err != nil {
			b.Fatal(err)
		}
		if len(out) != len(paths)-1 {
			b.Fatalf("got %d of %d", len(out), len(paths)-1)
		}
	}
}

// BenchmarkWriteLand_CommitTimeCost is the write path with the land hook
// included: one write plus a full WAL drain per op. Its ns/op is dominated by
// the drain's 5ms poll granularity and is not usable (the IndexPut precedent);
// the ALLOCATION delta between columns is the isolated cost the tip's record
// put adds to a landed write.
func BenchmarkWriteLand_CommitTimeCost(b *testing.B) {
	s, _ := setupCommitTimesBench(b)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := s.WriteFileVersioned("ns", "proj", "hot.md",
			fmt.Sprintf("revision %d", i), ""); err != nil {
			b.Fatal(err)
		}
		if !s.WaitForWAL(10 * time.Second) {
			b.Fatal("WAL did not drain")
		}
	}
}
