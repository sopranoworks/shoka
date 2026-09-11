package testspan

// The one measurement every in-process wait in this repository is derived from.
//
// Most waits in the tests are not waits at all in the sense that matters — they are
// CEILINGS on something that happens in microseconds, put there so that a test which has
// stopped fails instead of hanging. A ceiling like that is auditable the moment the reader
// can compare it with what the thing actually takes, and that comparison needs a number.
// This is that number, measured once, so that a derivation elsewhere can cite it instead of
// asserting a new guess.

import "time"

// MEASURED, n=2000 of each, `go test -race`:
//
//	goroutine start -> finish (WaitGroup):        mean 3.651µs, max 80.898µs
//	goroutine start -> unbuffered channel handoff: mean 3.374µs, max 79.444µs
//
// The constant is the worst of the two, rounded up to the next microsecond. It is the floor
// under every in-process wait in this tree: a test that starts a goroutine and then waits for
// it is waiting for THIS, and any ceiling on that wait is some multiple of it. The multiple
// is what a derivation states.
//
// It is deliberately the MAX and not the mean. A ceiling sized on a mean fires on the tail,
// and the tail is what a loaded CI machine is made of.
const InProcessLatency = 81 * time.Microsecond
