// Package testspan is how a test reports the time inside the block its claim lives in.
//
// # WHY IT EXISTS
//
// `go test`'s own figure is a process lifetime. `ok  …/tests  35.514s` is a compile, a
// binary start, every server the package launched, every wait it performed, and the work —
// with nothing separating them. Two such figures taken under different invocations cannot
// be compared, and a figure that moves does not say what moved. The record this branch
// keeps is full of exactly that comparison.
//
// The orchestrator that runs the tests cannot see inside a test binary, so the measurement
// has to come from the tests themselves. This is the mechanism, and it LIVES IN THE TREE:
// it is not an overlay, not a scratchpad instrument, and not something a session builds and
// deletes. Every run records.
//
// # WHAT A SPAN IS
//
// A span is one named interval with a KIND, and the kind is what makes the collected
// figures readable:
//
//   - Assert   the block the test's claim lives in. THIS is what the orchestrator sums
//     into `real`, and it is the only kind that does.
//   - Fixture  building the thing the claim is made against.
//   - Launch   starting a process or a server.
//   - Teardown stopping one.
//   - Trip     one round trip to an endpoint: request written -> first byte -> last byte.
//
// Nothing here decides which kind a block is; the test does, because the test is what makes
// the claim. Moving a wait inside an Assert span does not improve any ratio — it hides one.
//
// # WHERE A SPAN GOES
//
// Two sinks, both always on, for two different failure modes:
//
//  1. the test's own output, one line per span with the Prefix below. It needs no
//     environment, so a span is recorded even when a test is run by hand. `go test -json`
//     carries it as an Output event.
//  2. the file named by SHOKA_SPAN_FILE, opened O_APPEND and written one whole line per
//     span with a single Write. This is the sink that SURVIVES A KILLED UNIT: whatever a
//     test recorded before its process was killed at a deadline is already on disk, where
//     the buffered test log is not.
//
// NOTHING HERE NAMES A MODEL, AN ENDPOINT OR A CREDENTIAL, and a round trip records the
// request's method and path only — never its host, never a header.
package testspan

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"
)

// Prefix marks a span line in a test's output. It is deliberately ugly and deliberately
// stable: the orchestrator reads it, and a reader scanning a log should not mistake it for
// prose.
const Prefix = "SHOKA_SPAN "

// FileEnv names the append-only sink. The orchestrator sets it per unit; a test run by hand
// with it unset still records to its own output.
const FileEnv = "SHOKA_SPAN_FILE"

// RepeatEnv names how many times a DECLARED CORE is run in this process. It is set by the
// orchestrator and read per call, and a process nobody set it in runs every core once — which
// is why an ordinary `go test` of an instrumented package behaves exactly as it did before.
const RepeatEnv = "SHOKA_SPAN_REPEAT"

// Kind is what a span is a span OF. See the package comment: only Assert is summed into the
// work a run actually did.
type Kind string

const (
	Assert   Kind = "assert"
	Fixture  Kind = "fixture"
	Launch   Kind = "launch"
	Teardown Kind = "teardown"
	Trip     Kind = "roundtrip"
)

// Span is one recorded interval. The JSON field names are the wire and are stable.
type Span struct {
	Test string `json:"test"`
	Kind Kind   `json:"kind"`
	Name string `json:"name"`
	NS   int64  `json:"ns"`
	// FirstByteNS is set on a Trip: the time from the request being written to the first
	// response byte. NS is then the whole trip, to the last byte.
	FirstByteNS int64 `json:"first_byte_ns,omitempty"`
	// Note carries an outcome where a duration alone would be misread — "err", "kill",
	// a status code. It is never a host and never a value from a configuration.
	Note   string `json:"note,omitempty"`
	UnixNS int64  `json:"unix_ns"`
	// Iter and Iters are set only on the span of a DECLARED CORE (see Repeatable): which
	// iteration this was, and how many the process was asked for. They are what lets a
	// record say "failed 1 of 30" rather than "failed", which are different facts.
	Iter  int `json:"iter,omitempty"`
	Iters int `json:"iters,omitempty"`
}

var (
	writeMu sync.Mutex
	sinks   = map[string]*os.File{} // by path: the variable is read per span, not once
)

// sink returns the append-only file for whatever FileEnv names right now, or nil when it
// names nothing or the file cannot be opened. The path is read per span rather than once
// per process so that the variable means what it says at the moment a span is written.
//
// A sink that cannot be opened is NOT an error a test fails on: the other sink is still
// recording, and a measurement apparatus must not be able to fail a subject.
func sink() *os.File {
	p := os.Getenv(FileEnv)
	if p == "" {
		return nil
	}
	writeMu.Lock()
	defer writeMu.Unlock()
	if f, ok := sinks[p]; ok {
		return f
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		sinks[p] = nil
		return nil
	}
	sinks[p] = f
	return f
}

// Emit writes one span to both sinks. It is the only place either sink is written.
func Emit(tb testing.TB, s Span) {
	tb.Helper()
	if s.Test == "" {
		s.Test = tb.Name()
	}
	if s.UnixNS == 0 {
		s.UnixNS = time.Now().UnixNano()
	}
	b, err := json.Marshal(s)
	if err != nil {
		return
	}
	tb.Logf("%s%s", Prefix, b)
	if f := sink(); f != nil {
		line := append(append(make([]byte, 0, len(b)+1), b...), '\n')
		writeMu.Lock()
		_, _ = f.Write(line) // one Write: O_APPEND makes it atomic against other writers
		writeMu.Unlock()
	}
}

// Record files a span whose duration was measured elsewhere.
func Record(tb testing.TB, kind Kind, name string, d time.Duration, note string) {
	tb.Helper()
	Emit(tb, Span{Kind: kind, Name: name, NS: d.Nanoseconds(), Note: note})
}

// Open starts a span and returns the function that closes it. Written for `defer`:
//
//	defer testspan.Open(t, testspan.Teardown, "server stop")()
func Open(tb testing.TB, kind Kind, name string) func() {
	start := time.Now()
	return func() {
		Record(tb, kind, name, time.Since(start), "")
	}
}

// Measure runs fn and records how long it took. The returned duration is the same figure
// the span carries, for a caller that also wants to assert on it.
// The span is recorded in a defer, so a block that ends in t.Fatal — which unwinds through
// runtime.Goexit — still reports what it had spent. A measurement apparatus that only
// records on the happy path measures the wrong half.
func Measure(tb testing.TB, kind Kind, name string, fn func()) (d time.Duration) {
	start := time.Now()
	defer func() {
		d = time.Since(start)
		Record(tb, kind, name, d, "")
	}()
	fn()
	return
}

// --- repetition --------------------------------------------------------------
//
// TWO KINDS OF REPETITION EXIST AND NEITHER SUBSTITUTES FOR THE OTHER.
//
// Repeating the PROCESS catches what happens once per process: TestMain, init(), a lazily
// built singleton, the state a first run leaves on disk, the order packages initialise in.
// That is the orchestrator's to do, by running a unit's argv again, and nothing here can
// reach it: a block repeated inside one process has already paid all of those once.
//
// Repeating the CORE catches what varies INSIDE one process: an ordering between goroutines,
// a map iteration, a structure two goroutines touch. That is this, and it is here rather
// than in the orchestrator for one reason — THE ORCHESTRATOR CANNOT DECIDE IT. A test that
// starts a server, builds an index or writes to disk leaves state behind, so its second
// iteration runs against the first's leavings and is not the same trial. Only the test knows
// whether its core is a derivation or a deposit, so the test says, and the orchestrator
// believes it.
//
// THE DEFAULT IS NOT REPEATABLE. A test that has said nothing has promised nothing, and
// repeating it on a guess is how a flake becomes a false red.

// Repetitions is how many times a declared core runs in this process: RepeatEnv's value, or
// one. Anything that is not a number above zero is one, because a repetition count nobody
// can read is not a reason to run something a random number of times.
func Repetitions() int {
	v := os.Getenv(RepeatEnv)
	if v == "" {
		return 1
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return 1
	}
	return n
}

// Repeatable IS the declaration: a test that calls it says this block is its core and that
// the block can be run again in the same process without the second run reading the first
// one's leavings.
//
// It is not a second apparatus. The block is an Assert span exactly as testspan.Open makes
// one — same kind, same name, same sinks — and a process that was not asked to repeat runs
// it once and records one span, which is what an ordinary `go test` of the package does. The
// only thing that changes is that the span carries WHICH ITERATION it was, so a record can
// say how many of how many failed.
//
// What goes inside it is the CORE and not necessarily the whole function. A test that builds
// a store and then exercises it under writers declares the exercise, leaves the build
// outside, and gets thirty trials of the concurrent part against one fixture:
//
//	st := newStore(t)
//	testspan.Repeatable(t, "sweep while a writer commits", func() { ... })
//
// A WRONG DECLARATION IS A DEFECT TO FIND, NOT A THING TO TRUST. A core that does leave
// state behind announces itself: iteration 1 passes and iteration k does not. That is why
// every iteration is recorded separately and why a failing iteration does not stop the
// others — "failed 30 of 30" is a flake or a break, "passed 1 then failed 29" is this
// declaration being wrong, and a record that collapsed them into "failed" could say neither.
func Repeatable(tb testing.TB, name string, fn func()) {
	tb.Helper()
	n := Repetitions()
	for i := 1; i <= n; i++ {
		iterate(tb, name, i, n, fn)
	}
}

// iterate runs one iteration and records it whatever happens to it.
//
// The span is written from a defer, so a core that ends in t.Fatal — which unwinds through
// runtime.Goexit — still reports what it had spent and is marked as the iteration that did
// not finish. The iterations after it never run, because Goexit ends the test's goroutine,
// and the record says so rather than implying they passed.
func iterate(tb testing.TB, name string, i, n int, fn func()) {
	tb.Helper()
	failedBefore := tb.Failed()
	start := time.Now()
	finished := false
	defer func() {
		note := ""
		switch {
		case !finished:
			// t.Fatal, t.FailNow or a panic. The remaining iterations do not run.
			note = fmt.Sprintf("fatal on iteration %d of %d", i, n)
		case tb.Failed() && !failedBefore:
			note = fmt.Sprintf("failed on iteration %d of %d", i, n)
		}
		Emit(tb, Span{Kind: Assert, Name: name, NS: time.Since(start).Nanoseconds(),
			Note: note, Iter: i, Iters: n})
	}()
	fn()
	finished = true
}

// Transport wraps base so every request through it records a Trip span: request written ->
// first byte, and request written -> last byte. label distinguishes one caller's trips from
// another's; the span's name is label plus the request's METHOD and PATH, never its host.
//
// The last byte is when the response body reaches EOF or is closed, so a caller that never
// reads a body records a trip that ends at the Close.
func Transport(tb testing.TB, label string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return roundTripper{tb: tb, label: label, base: base}
}

// Client is an http.Client whose every round trip is recorded. It exists because the
// alternative at a call site is http.DefaultClient, which is a package-level global shared
// with everything else in the process: wrapping THAT would instrument a client the test did
// not build and would outlive the test that wrapped it.
func Client(tb testing.TB, label string) *http.Client {
	return &http.Client{Transport: Transport(tb, label, nil)}
}

type roundTripper struct {
	tb    testing.TB
	label string
	base  http.RoundTripper
}

func (rt roundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	var wrote, first time.Time
	trace := &httptrace.ClientTrace{
		WroteRequest:         func(httptrace.WroteRequestInfo) { wrote = time.Now() },
		GotFirstResponseByte: func() { first = time.Now() },
	}
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), trace))
	start := time.Now()
	resp, err := rt.base.RoundTrip(req)
	name := rt.label + " " + req.Method + " " + req.URL.Path
	if wrote.IsZero() {
		wrote = start
	}
	if err != nil {
		Emit(rt.tb, Span{Kind: Trip, Name: name, NS: time.Since(wrote).Nanoseconds(), Note: "err"})
		return resp, err
	}
	var fb int64
	if !first.IsZero() {
		fb = first.Sub(wrote).Nanoseconds()
	}
	resp.Body = &tripBody{ReadCloser: resp.Body, tb: rt.tb, name: name, wrote: wrote, firstNS: fb, status: resp.Status}
	return resp, nil
}

// tripBody closes the trip when the body is done — at EOF or at Close, whichever is first.
type tripBody struct {
	io.ReadCloser
	tb      testing.TB
	name    string
	wrote   time.Time
	firstNS int64
	status  string
	once    sync.Once
}

func (b *tripBody) done() {
	b.once.Do(func() {
		Emit(b.tb, Span{Kind: Trip, Name: b.name, NS: time.Since(b.wrote).Nanoseconds(),
			FirstByteNS: b.firstNS, Note: b.status})
	})
}

func (b *tripBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.done()
	}
	return n, err
}

func (b *tripBody) Close() error {
	b.done()
	return b.ReadCloser.Close()
}
