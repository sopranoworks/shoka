package storage

import (
	"fmt"
	"os"
	"testing"
	"time"
)

// Benchmarks for the LastCommitTimes source. This file touches only the
// public surface, so it runs unchanged against either implementation of the
// same call: a per-search history walk or the catalog record.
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
	// Warm-up: this runs the one-time backfill and sets the marker, so the
	// loop below measures the steady state. Deliberately outside the timer.
	if _, err := s.LastCommitTimes("ns", "proj", paths); err != nil {
		b.Fatal(err)
	}
	return s, paths
}

// BenchmarkLastCommitTimes_AllCommitted is the common case: every wanted path
// has a landed commit, so a history walk can stop once all are sighted.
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
// document is written. A history walk would run to EOF of the whole history
// on EVERY such call; with the catalog record it is one more point read that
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
// the drain's 5ms poll granularity and is not usable; the ALLOCATION figure
// is where the cost the record put adds to a landed write shows.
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
