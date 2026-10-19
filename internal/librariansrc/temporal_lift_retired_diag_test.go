package librariansrc_test

// The gate that required a lift — retired 2026-08-25.
//
// This was TestLibrarianGate_TemporalScale, and it is here rather than in
// librarian_livegate_test.go because it is no longer part of the gate. The assertion is
// byte-for-byte what it was: retirement is a statement about WHERE it runs, not a
// weakening of what it checks.
//
// # What it was for
//
// Built on 2026-07-24 (`shoka/maintenance/reports/2026-07-24-redesign-temporal-selection-complete.md`
// §3) on a measured failure: a corrective document that sorts last drops out of a limit-20
// search at ≥19 same-vocabulary distractors, and with 25 SATURATED distractors — every one
// carrying the full query vocabulary, so no narrower query isolates the corrective —
// gpt-oss:20b issued 3 searches and 7 reads and never reached it, answering with the
// superseded state as current. Those measurements are sound. The case reproduces that
// corpus: 27 documents, the corrective 26th.
//
// # Why it is retired
//
// It passes only if something lifts that document past everything that outranks it, on the
// strength of its date alone. Its corpus is saturated precisely so that no relevance signal
// can find it, so the only mechanism that passes it is a date-weighted evaluation — a
// decay, a boost, a tier, or a seat handed to the newest by RANK rather than by tie.
//
// That mechanism was considered and REJECTED on 2026-08-25. It is domain optimisation: a
// worst case is one line long (a specification from January, forty status notes since that
// mention its subject in passing, and every recency mechanism puts this morning's note
// above the specification), and a corpus that is not a dated log has no reason to reward
// recency at all. Shoka holds both kinds in the same projects and the search has no way to
// know which it is serving.
//
//	The rejection, in full, with the worst case stated and what is used instead:
//	shoka/maintenance/reports/2026-08-25-recency-weighting-rejected.md
//
// What the path does instead is already implemented and shipped: it SAYS the seats
// overflowed (`truncated` — docs/contracts/mcp-v1.md#clause-search-truncated) and how alike
// the rows that were seated are (`spread` — #clause-search-spread), and the client changes
// its question. This case's own corpus is exactly the shape those two describe: twenty
// seats filled from documents saturated with one vocabulary, seven candidates never
// admitted. The mark and the figure ARE its answer.
//
// # What is NOT retired
//
// The TIE rule — two candidates the score cannot separate go to the newer. It fires only
// where the evaluation has already declined to choose, so it never moves a document past
// one that outranks it. It is pinned by TestLibrarianGate_TemporalSameDay (still a gate,
// next door) and by libbench's TestDroppingLand_TheTieGoesToTheNewerDocument. Nor are the
// two bounded recency PLACES retired: search.C.keptAdditions, which the same-day gate was
// measured to depend on, and search.C.reading.
//
// # Why this form
//
// The classification of internal/librariansrc's tests is the FILENAME — scripts/ci/go-test.sh
// builds its -run pattern from every non-`_diag_test.go` file — so a `_diag_test.go` name is
// how this repository says "not part of the gate", and it says it in the one place that
// decides. Nothing is deleted, so the reason survives where the next reader will look for
// it; nothing is skipped inside the gate, so no unmet precondition stands in for a pass.
//
// INERT unless SHOKA_TEMPORAL_LIFT is set. It needs the configured live backend, and it is
// EXPECTED TO FAIL: it asserts the lift this repository has decided not to perform. Run it
// to reproduce the 2026-07-24 measurement, not to learn whether anything is broken.
//
//	SHOKA_TEMPORAL_LIFT=1 go test ./internal/librariansrc/ \
//	  -run TestTemporalScaleRequiresALift -v -count=1 -timeout 20m

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"os"
	"sync/atomic"
	"testing"
)

// temporalScaleRan keeps the once-per-process guard the gate had, so a -count run of the
// retired case still triggers a single live pass.
var temporalScaleRan atomic.Bool

// TestTemporalScaleRequiresALift is the retired gate, unchanged in what it asserts: the
// distinct-date corrective document is truncated out of search, and the case passes only if
// something surfaces it on the strength of its date. See this file's header for why that is
// no longer something the path is asked to do.
func TestTemporalScaleRequiresALift(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTemporalScaleRequiresALift")()
	if os.Getenv("SHOKA_TEMPORAL_LIFT") != "1" {
		t.Skip("retired 2026-08-25: temporal-scale requires a date-weighted lift, which was rejected " +
			"(shoka/maintenance/reports/2026-08-25-recency-weighting-rejected.md). " +
			"Set SHOKA_TEMPORAL_LIFT=1 to reproduce the 2026-07-24 measurement; it is expected to fail.")
	}
	runTemporalGate(t, &temporalScaleRan, "temporal-scale")
}
