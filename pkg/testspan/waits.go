package testspan

// The one measurement every in-process wait in this repository is derived from.
//
// The 2026-09-11 census found 450 waits in this tree and not one of them said where its
// number came from. Most of them are not waits at all in the sense that matters — they are
// CEILINGS on something that happens in microseconds, put there so that a test which has
// stopped fails instead of hanging. A ceiling like that is auditable the moment the reader
// can compare it with what the thing actually takes, and that comparison needs a number.
// This is that number, measured once, so that a derivation elsewhere can cite it instead of
// asserting a new guess.

import "time"

// InProcessLatency is the worst time this machine took to start a goroutine and see it
// finish, under the race detector.
//
// MEASURED 2026-09-11, n=2000 of each, `go test -race`:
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
