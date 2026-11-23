//go:build devtool

// bench-datasets fills the benchmark dataset cache that the librarian gates read, and
// prints what it put there.
//
// # Why this exists as a command
//
// The downloaded-tier cases (the `mmlu-*` cases in internal/librariansrc/libbench) are
// built from real benchmark corpora — MMLU, QuALITY, legalbench — fetched from
// huggingface.co. `principles/gate-test-acceptance.md` §4 requires exactly that and forbids
// substituting generated text for it, so the data cannot live in the repository and cannot
// be manufactured locally.
//
// It used to be filled as a side effect: a gate ran, a case's Build reached the network,
// and the cache appeared. That made the corpus a function of whether the machine happened
// to have egress at the moment the sweep got there. Then it was filled only by this command
// and the gates only READ it, because the cache was under TMPDIR and was reaped — which made
// "could not run" the usual verdict after a reboot. Since 2026-11-04 the cache is in
// libbench.DatasetRoot(), which nothing clears, and the live row and the downloaded-haystack
// diagnostics fetch a missing one themselves (libbench.EnsureDatasets); this command is for
// filling it ahead of time.
//
// # Where it writes
//
// libbench.DatasetRoot(): ~/shoka-measurements/datasets, or SHOKA_DATASET_DIR. The tests find
// it by calling the same function, so nothing about TMPDIR matters.
//
//	go run -tags devtool ./tools/bench-datasets
//
// scripts/dev/fetch-bench-datasets.sh wraps this with the before/after listing; prefer it.
package main

import (
	"fmt"
	"os"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

func main() {
	fmt.Printf("dataset root=%s\n", libbench.DatasetRoot())
	for _, dir := range libbench.DatasetCacheDirs() {
		fmt.Printf("cache dir: %s\n", dir)
	}

	cachedBefore, whatBefore := libbench.DatasetCached()
	fmt.Printf("before: cached=%v — %s\n", cachedBefore, whatBefore)

	fetched, err := libbench.FetchDatasets()
	for _, f := range fetched {
		how := "already cached"
		if f.Downloaded {
			how = "downloaded"
		}
		fmt.Printf("  %-28s %4d rows  %-12s %s/%s.json\n", f.Name, f.Rows, how, f.Dir, f.Key)
	}
	if err != nil {
		// A partial cache is not a smaller corpus: what did not arrive is named and the
		// exit is non-zero, so a setup step that half-worked cannot be mistaken for one
		// that worked.
		fmt.Fprintf(os.Stderr, "FAILED: %v\n", err)
		os.Exit(1)
	}

	// The two datasets the question set adds (libbench/passages.go): the same rule, the same cache.
	for _, dir := range libbench.QuestionSetCacheDirs() {
		fmt.Printf("cache dir: %s\n", dir)
	}
	added, aerr := libbench.FetchQuestionSetDatasets()
	for _, f := range added {
		how := "already cached"
		if f.Downloaded {
			how = "downloaded"
		}
		fmt.Printf("  %-28s %4d rows  %-12s %s/%s.json\n", f.Name, f.Rows, how, f.Dir, f.Key)
	}
	if aerr != nil {
		fmt.Fprintf(os.Stderr, "FAILED: %v\n", aerr)
		os.Exit(1)
	}

	cachedAfter, whatAfter := libbench.DatasetCached()
	fmt.Printf("after:  cached=%v — %s\n", cachedAfter, whatAfter)
	if !cachedAfter {
		fmt.Fprintln(os.Stderr, "FAILED: every dataset reported full, and DatasetCached still says no")
		os.Exit(1)
	}
	qsCached, qsWhat := libbench.QuestionSetCached()
	fmt.Printf("question set: cached=%v — %s\n", qsCached, qsWhat)
	if !qsCached {
		fmt.Fprintln(os.Stderr, "FAILED: every dataset reported full, and QuestionSetCached still says no")
		os.Exit(1)
	}
}
