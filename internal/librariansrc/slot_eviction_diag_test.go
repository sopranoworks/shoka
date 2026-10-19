package librariansrc_test

// Which document does the slot throw out? (2026-08-07)
//
// The promotion has always been reported — which document wins the recency slot — and the
// EVICTION never has. It is fixed at `readN-1`, the lowest-ranked auto-read slot, whoever
// happens to be standing there. This prints both, for the queries the loop actually issues
// on the Order-ID question, together with the fact the fix turns on: whether the document
// being thrown out is itself the newest inside the top N — the very hit the promotion's own
// comparison used as its bar.
//
// Deterministic and model-free apart from the embedder the corpus needs for cosines.
//
//	SHOKA_EVICT=1 SHOKA_DIAG_DATA=/path/to/copy \
//	  go test ./internal/librariansrc/ -run TestSlotEvictionDiag -v -count=1 -timeout 20m

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// evictionQueries are the queries the two 2026-08-07 cold batches actually issued, taken
// from their call traces. `rohrpost Order ID` is issued by BOTH; the second query is where
// they part.
var evictionQueries = []string{
	"rohrpost Order ID",        // both batches, 20 times each
	"rohrpost Order ID format", // the batch that answered CORRECTLY (9 of 10)
	"Order-ID mint",            // the batch that answered from the SUPERSEDED report (10 of 10)
}

// theCorrective is the document that settles the Order-ID question.
const theCorrective = "reports/2026-07-22-unify-order-id-minting-complete.md"

// oldRulePromotes is recencySlotSwap's promotion decision — unchanged by this work, and
// reproduced here so the diagnostic can report the eviction the production function does
// not return.
func oldRulePromotes(hits []librarian.Hit, readN int) (promoted, topBest int) {
	topBest = 0
	for i := 1; i < readN; i++ {
		if librarian.HitLater(hits[i], hits[topBest]) {
			topBest = i
		}
	}
	top, measured := search.SlotSimilarityTop(slotRows(hits))
	promoted = -1
	for i := readN; i < len(hits); i++ {
		if !search.SlotEligible(slotRow(hits[i]), top, measured) {
			continue
		}
		if promoted < 0 || librarian.HitLater(hits[i], hits[promoted]) {
			promoted = i
		}
	}
	if promoted < 0 || !librarian.HitLater(hits[promoted], hits[topBest]) {
		return -1, topBest
	}
	return promoted, topBest
}

func simOf(h librarian.Hit) string {
	if h.Similarity == nil {
		return "-"
	}
	return fmt.Sprintf("%.3f", *h.Similarity)
}

func TestSlotEvictionDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotEvictionDiag")()
	if os.Getenv("SHOKA_EVICT") == "" {
		t.Skip("SHOKA_EVICT unset — retrieval diagnostic, not part of the gate")
	}
	s, c, _, _ := slotDiagCorpus(t)
	defer s.Close()

	for _, q := range evictionQueries {
		hits, err := c.Search(context.Background(), q, 10)
		require.NoError(t, err)
		readN := slotAutoReadN
		if readN > len(hits) {
			readN = len(hits)
		}
		promoted, topBest := oldRulePromotes(hits, readN)

		t.Logf("\n===== query %q =====", q)
		correctiveRank := -1
		for i, h := range hits {
			mark := "  "
			switch {
			case i == promoted:
				mark = "->" // promoted into the slot
			case i == readN-1:
				mark = "XX" // evicted: the slot lands here
			case i == topBest:
				mark = "* " // the newest inside the top N — the promotion's own bar
			}
			if h.Path == theCorrective {
				correctiveRank = i
				mark += "CORRECTIVE"
			}
			t.Logf("  %s %2d %-10s sim=%-6s %s", mark, i+1, librarian.DateLabel(h), simOf(h), h.Path)
		}
		if promoted < 0 {
			t.Logf("  slot DECLINES")
			t.Logf("  corrective rank=%d, auto-read=%v", correctiveRank+1,
				correctiveRank >= 0 && correctiveRank < readN)
			continue
		}
		t.Logf("  promotes rank %d (%s, %s)",
			promoted+1, librarian.DateLabel(hits[promoted]), hits[promoted].Path)

		// BEFORE: the seat was fixed at readN-1, whoever stood there.
		oldSeat := readN - 1
		t.Logf("  BEFORE  evicts seat %d = rank %d (%s, %s); that hit IS the newest inside the top %d: %v",
			oldSeat+1, oldSeat+1, librarian.DateLabel(hits[oldSeat]), hits[oldSeat].Path,
			readN, topBest == oldSeat)
		t.Logf("          auto-read: %s | corrective=%v",
			strings.Join(seatSet(hits, readN, oldSeat, promoted), " | "),
			containsPath(seatSet(hits, readN, oldSeat, promoted), theCorrective))

		// AFTER: the shipped chooser — the temporally oldest, never index 0.
		newSeat := search.SlotEvictee(readN, slotLater(hits))
		t.Logf("  AFTER   evicts seat %d = rank %d (%s, %s); that hit IS the newest inside the top %d: %v",
			newSeat+1, newSeat+1, librarian.DateLabel(hits[newSeat]), hits[newSeat].Path,
			readN, topBest == newSeat)
		t.Logf("          auto-read: %s | corrective=%v",
			strings.Join(seatSet(hits, readN, newSeat, promoted), " | "),
			containsPath(seatSet(hits, readN, newSeat, promoted), theCorrective))
	}
}

// TestSlotEvictionCountsDiag runs the same before/after over ea17ca4's twelve queries and
// counts what actually moved. The PROMOTION decision is untouched by this change, so
// on-query/off-query counts cannot move and are reported by TestSlotConstraintDiag; what
// moves is how often the promotion throws out the newest hit inside the top N.
func TestSlotEvictionCountsDiag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSlotEvictionCountsDiag")()
	if os.Getenv("SHOKA_EVICT") == "" {
		t.Skip("SHOKA_EVICT unset — retrieval diagnostic, not part of the gate")
	}
	s, c, _, _ := slotDiagCorpus(t)
	defer s.Close()

	queries := append(append([]string{}, slotQueries...), evictionQueries...)
	fired, oldEvictsNewest, newEvictsNewest, seatChanged := 0, 0, 0, 0
	for _, q := range queries {
		hits, err := c.Search(context.Background(), q, 10)
		require.NoError(t, err)
		readN := slotAutoReadN
		if readN > len(hits) {
			readN = len(hits)
		}
		promoted, topBest := oldRulePromotes(hits, readN)
		if promoted < 0 {
			continue
		}
		fired++
		oldSeat, newSeat := readN-1, search.SlotEvictee(readN, slotLater(hits))
		if topBest == oldSeat {
			oldEvictsNewest++
		}
		if topBest == newSeat {
			newEvictsNewest++
		}
		if oldSeat != newSeat {
			seatChanged++
			t.Logf("  seat moved: %-34q  %d -> %d   out: %s -> %s",
				q, oldSeat+1, newSeat+1, hits[oldSeat].Path, hits[newSeat].Path)
		}
	}
	t.Logf("\n=== over %d queries: %d promotions fired ===", len(queries), fired)
	t.Logf("   evicted the NEWEST hit inside the top N:  before %d, after %d", oldEvictsNewest, newEvictsNewest)
	t.Logf("   seat changed:                             %d of %d", seatChanged, fired)
}

// seatSet renders the auto-read set that results from promoting `promoted` into `seat`.
func seatSet(hits []librarian.Hit, readN, seat, promoted int) []string {
	out := make([]string, 0, readN)
	for i := 0; i < readN; i++ {
		p := hits[i].Path
		if i == seat {
			p = hits[promoted].Path
		}
		out = append(out, p)
	}
	return out
}

func containsPath(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}
