package storage

import (
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// The AFTER shim: this file is the only part of the benchmark that differs between
// 8cb435c and the reverted tip. bench_revert_test.go is byte-identical at both.
//
// Two things are gone. lexicalHalf no longer takes a candidate filter, so the closure
// below binds one argument fewer. And BenchmarkIndexedPathsScan_Revert, which lived
// here at 8cb435c, has no subject any more — IndexedPaths does not exist.

// benchLexicalHalfFunc binds the arguments that differ between the two commits. st is
// kept in the signature so bench_revert_test.go does not have to change; after the
// revert nothing in the lexical half consults the vector index.
func benchLexicalHalfFunc(s *FSGitStorage, st *vectorindex.Store) func(string, int) (map[string]float64, []lexicalHit, TermCoverage) {
	_ = st
	return func(q string, limit int) (map[string]float64, []lexicalHit, TermCoverage) {
		return s.lexicalHalf("ns", "proj", q, limit)
	}
}
