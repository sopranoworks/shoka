package librariansrc_test

// The check that requires a lift, which is not part of the gate.
//
// This was TestLibrarianGate_TemporalScale, and it is here rather than in
// librarian_livegate_test.go because it is no longer part of the gate. The assertion is
// byte-for-byte what it was: retirement is a statement about WHERE it runs, not a
// weakening of what it checks.
//
// # What it checks
//
// The case reproduces
// that corpus: 27 documents, the corrective 26th.
//
// # Why it is retired
//
// It passes only if something lifts that document past everything that outranks it, on the
// strength of its date alone. Its corpus is saturated precisely so that no relevance signal
// can find it, so the only mechanism that passes it is a date-weighted evaluation — a
// decay, a boost, a tier, or a seat handed to the newest by RANK rather than by tie.
//
// Shoka does not use that mechanism. It is domain optimisation: a
// worst case is one line long (a specification from January, forty status notes since that
// mention its subject in passing, and every recency mechanism puts this morning's note
// above the specification), and a corpus that is not a dated log has no reason to reward
// recency at all. Shoka holds both kinds in the same projects and the search has no way to
// know which it is serving.
//
//	Date weighting is right for a dated operational log, wrong for a
//	specification, a codebase or a set of papers, and the search cannot tell which it is serving.
//
// What the path does instead is already implemented and shipped: it SAYS the seats
// overflowed (`truncated` — docs/contracts/mcp-v1.md#clause-search-truncated) and how alike
// the rows that were seated are (`spread` — #clause-search-spread), and the client changes
// its question. This case's own corpus is exactly the shape those two describe: twenty
// seats filled from documents saturated with one vocabulary, seven candidates never
// admitted. The mark and the figure ARE its answer.
//
// # What the path does keep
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
// EXPECTED TO FAIL: it asserts a lift the path does not perform. Run it
// to reproduce the measurement, not to learn whether anything is broken.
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
		t.Skip("retired: temporal-scale requires a date-weighted lift, which was rejected. " +
			"Set SHOKA_TEMPORAL_LIFT=1 to reproduce the measurement; it is expected to fail.")
	}
	runTemporalGate(t, &temporalScaleRan, "temporal-scale")
}
