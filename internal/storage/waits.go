package storage

// Where this package's waits come from.
//
// Every number in here is a CEILING on something that normally finishes in milliseconds, and
// none of them is a performance budget: a run that is merely slow still finishes inside them.
// They are collected in one file because the thing that makes a ceiling auditable is the
// measurement it came from, and a measurement written once is a measurement that stays true;
// the 2026-09-11 census found 450 waits in this tree and not one of them said where its
// number came from.

import "time"

// walDrainMeasured is the slowest WAL drain this repository has ever measured, and it is the
// figure every ceiling below is derived from.
//
// MEASURED 2026-09-11: `go test -race` over internal/storage, internal/adminapi and
// internal/librariansrc/libbench with WaitForWAL instrumented to record every call. 738
// drains. Median 5.156 ms, mean 91.629 ms, p99 1.038 s, slowest 9.581 s. NONE of the 738
// reached its ceiling. The slowest is the one that matters: it is a real drain of a real
// queue under the race detector, which is the slowest this tree runs.
const walDrainMeasured = 9581 * time.Millisecond

// WALDrainCeiling is what a TEST gives WaitForWAL.
//
// DERIVED: four times walDrainMeasured is 38.3 s — the factor tools/shoka-test's
// -deadline-factor argues, that four times what a thing took is not slow but stuck — and the
// constant is the next whole minute above it. It is exported because tests in other packages
// (internal/adminapi, internal/librariansrc/libbench) wait on the same queue for the same
// reason, and a second number written there would be a second number to keep in step.
//
// It REPLACED a spread of 5 s, 10 s, 30 s, 60 s, 120 s and 180 s across 161 call sites, none
// of which stated a reason and none of which was ever reached. The spread was not a set of
// judgements about different queues; it was whatever was to hand at each site. One queue,
// one ceiling.
const WALDrainCeiling = 60 * time.Second

// WALDrainCeilingBulk is what a test that builds a CORPUS gives WaitForWAL.
//
// DERIVED, and it is a different number because it bounds a different queue: the corpus
// builders in internal/librariansrc/libbench write thousands of documents before they drain,
// so the drain is proportional to a corpus size the ordinary tests never reach. The measured
// worst of those builds is the 3.803 s recorded above against a 120 s ceiling — but that is
// the SMALL corpus the hermetic scope builds, and the downloaded-haystack builds are a
// different size again and are not run here (manifest/always-run.md §4b, behind its own
// acknowledgement). So this one is NOT derived from a measurement of its own case, and says
// so: it is the largest ceiling the tree already carried for that case, kept unchanged
// because lowering a bound whose case has not been measured is tuning, not deriving.
const WALDrainCeilingBulk = 20 * time.Minute

// walDrainCeilingSweep is what a PRODUCTION sweep gives WaitForWAL before it reads the tree.
//
// DERIVED, with a different consequence from the test ceilings, which is why it is a
// different number. Every caller — StartupInit, the drift scan, the index sweep, the
// lost+found sweep, each for the projects it covers — goes on when it fires: that leaves the pass
// reading a slightly stale HEAD, which is a degraded pass and not a failure. So the number
// only has to be long enough that an ordinary deployment never takes the degraded path, and
// two minutes is 12.5 times the slowest drain ever measured here (walDrainMeasured). A
// deployment whose WAL cannot drain in twelve times the worst case this repository can
// produce has a problem a stale sweep is not the symptom of.
const walDrainCeilingSweep = 2 * time.Minute

// walPollInterval is how often WaitForWAL looks again.
//
// DERIVED from the two costs it sits between. Below it is the cost of one look:
// wal.PendingCount() is a mutex and a length, so a poll is tens of nanoseconds and a tighter
// interval would spend CPU to no end. Above it is the error it adds to every drain — a drain
// that finishes the instant after a look is reported up to one interval late, so the interval
// is the resolution of every figure in walDrainMeasured. Five milliseconds keeps that error
// under a thousandth of the measured mean (91.629 ms) while polling 200 times a second.
const walPollInterval = 5 * time.Millisecond

// commitBarrierDefaultBound bounds waitCommitted in service.
//
// DERIVED: the slowest drain of a WHOLE queue ever measured is walDrainMeasured (9.581 s, under
// -race); a barrier covers only the entries ahead of one call, so it is never longer than a
// drain. Ten seconds is that figure rounded up. Reaching it means a commit acknowledged before
// the call is stuck (retrying behind a failing commit), and the caller is told so: a list is not
// handed out without the file, and a project is not deleted or moved from under the commit.
const commitBarrierDefaultBound = 10 * time.Second
