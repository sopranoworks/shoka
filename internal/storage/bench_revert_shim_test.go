package storage

import (
	"github.com/sopranoworks/shoka/internal/storage/vectorindex"
)

// benchLexicalHalfFunc binds lexicalHalf's arguments. st is kept in the signature
// for bench_revert_test.go; nothing in the lexical half consults the vector index.
func benchLexicalHalfFunc(s *FSGitStorage, st *vectorindex.Store) func(string, int) (map[string]float64, []lexicalHit, TermCoverage) {
	_ = st
	return func(q string, limit int) (map[string]float64, []lexicalHit, TermCoverage) {
		return s.lexicalHalf("ns", "proj", q, limit)
	}
}
