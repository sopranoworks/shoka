package storage

// RETIRED 2026-12-04: TestCarryCostMeasurement, the measurement harness of the 2026-08-18
// directive "What it costs to carry the text".
//
// Its "real" corpus was a live Shoka data directory, written here as a path and reached behind
// an environment variable. No test reads outside the repository, whatever gates it, and the
// repository's test configuration (internal/librariansrc/testdata) names endpoints and models,
// no store. It asserted no behaviour: it printed the sizes of what each search stage would
// carry, for a design question that has been decided. Its figures are in that directive's
// report; the harness is in git history.
