package librariansrc_test

// The slot rule, where it lives.
//
// SlotSimilarityTop, SlotEligible and SlotEvictee were pkg/librarian's; they are
// internal/storage/search's now, because the DECISION they serve moved there — a rule that
// chooses read places has to see which rows the judge promoted, and a librarian.Hit does
// not carry that and must not (2026-08-22 §2b).
//
// The diagnostics below evaluate the SHIPPED rule rather than a copy of it, which is the
// whole reason those three are exported. What they need is the two-line translation from
// what a diagnostic holds (librarian.Hit) to what the rule reads (search.Match) — one
// number and a path.

import (
	"github.com/sopranoworks/shoka/internal/storage/search"
	"github.com/sopranoworks/shoka/pkg/librarian"
)

// slotRow is a hit as the rule reads it: its path and the one number eligibility turns on.
func slotRow(h librarian.Hit) search.Match {
	return search.Match{Path: h.Path, Similarity: h.Similarity}
}

// slotRows is slotRow over a result set.
func slotRows(hits []librarian.Hit) []search.Match {
	out := make([]search.Match, 0, len(hits))
	for _, h := range hits {
		out = append(out, slotRow(h))
	}
	return out
}

// slotLater is the strict "is a later than b" the rule takes, over a diagnostic's own
// hits. The production caller passes the CORPUS's order (search.Corpus.Compare); a
// diagnostic holding rows and not candidates passes the librarian's, which is the same
// rule read through the other end (pkg/doctime).
func slotLater(hits []librarian.Hit) func(a, b int) bool {
	return func(a, b int) bool { return librarian.HitLater(hits[a], hits[b]) }
}
