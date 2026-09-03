package livegate

// The residency evidence, both ways round (2026-09-03, open.md item M).
//
// # What M was
//
// `residencyUnchanged` exists to be the EVIDENCE that a gate did not evict what the
// deployment is serving. Against the backend this branch runs it compared the empty list
// with the empty list on every row of every run and could not fail: `livecfg.ResidentNames`
// returned a nil slice for "no such route" exactly as for "holding nothing", so an
// unanswered question and an answer of none were the same value.
//
// The prior question — what does residency evidence add that the configuration does not
// already guarantee — has an answer, which is why the rung was not simply withdrawn. The
// configuration decides WHICH MODEL is asked. It decides nothing about what the endpoint is
// HOLDING at the moment of the run: the named model can have been evicted since the last
// one, and asking for it then LOADS it, evicting whatever the operator was serving. That is
// the case, and no configuration prevents it.
//
// What cannot be had is a backend-neutral way to ask. Residency is a vendor extension; the
// API these gates speak has no concept of it, and `/v1/models` answers a different question
// (what an endpoint will serve, not what it has loaded). So no route is added here. What is
// fixed is the SILENCE: an endpoint that will not answer now says so, and a run over it
// reports that it produced no residency evidence rather than passing a check it never made.
//
// # Nothing here contacts anything
//
// Two `httptest` servers on loopback, started and stopped by the test: one that states
// residency and one that does not. No model, no backend, no deployment, no environment
// variable read or set.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeResidency is a reporter that records instead of failing, so both branches of
// [ResidencyUnchanged] can be observed. `testing.TB` cannot be implemented outside the
// testing package, which is why [ResidencyReporter] is the narrow interface it is.
type fakeResidency struct {
	logs     []string
	errs     []string
	cleanups []func()
}

func (f *fakeResidency) Helper() {}
func (f *fakeResidency) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}
func (f *fakeResidency) Errorf(format string, args ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, args...))
}
func (f *fakeResidency) Cleanup(fn func()) { f.cleanups = append(f.cleanups, fn) }

// exit runs the registered cleanups, which is what `go test` does on every exit path of a
// test including a failing one — the reason the after-reading is a cleanup and not a line.
func (f *fakeResidency) exit() {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
	f.cleanups = nil
}

func (f *fakeResidency) said(fragment string) bool {
	for _, l := range f.logs {
		if strings.Contains(l, fragment) {
			return true
		}
	}
	return false
}

// psServer is an endpoint that STATES residency: it answers the reading with whatever the
// held set is at the moment it is asked, so a test can change it between the before-reading
// and the after-reading exactly as an eviction would.
func psServer(t *testing.T, held *atomic.Pointer[[]string]) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ps" {
			http.NotFound(w, r)
			return
		}
		var b strings.Builder
		b.WriteString(`{"models":[`)
		for i, name := range *held.Load() {
			if i > 0 {
				b.WriteString(",")
			}
			fmt.Fprintf(&b, `{"model":%q,"name":%q}`, name, name)
		}
		b.WriteString(`]}`)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(b.String()))
	}))
	t.Cleanup(s.Close)
	return s
}

// silentServer is an endpoint that states NO residency — every route but the one it serves
// is a 404, which is what an OpenAI-compatible server that is not ollama does with this
// reading. It is not "an endpoint that is broken"; it is the ordinary case.
func silentServer(t *testing.T) *httptest.Server {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

func heldSet(names ...string) *atomic.Pointer[[]string] {
	p := &atomic.Pointer[[]string]{}
	p.Store(&names)
	return p
}

// TestResidencyUnchangedFailsWhenTheHeldSetChanges is the first half of what M asks to be
// proved: a gate that fails when the endpoint's held-model set changes under it, with no
// product's route written into the rule — the route is `livecfg`'s and is the one that was
// already there.
func TestResidencyUnchangedFailsWhenTheHeldSetChanges(t *testing.T) {
	held := heldSet("alpha", "beta")
	srv := psServer(t, held)

	f := &fakeResidency{}
	ResidencyUnchanged(f, srv.URL+"/v1")
	require(t, len(f.errs) == 0, "the before-reading must not fail anything: %v", f.errs)
	require(t, f.said("RESIDENT BEFORE"), "the before-reading is reported: %v", f.logs)

	// Something loads a model while the gate is running, evicting nothing — the set is
	// simply not what it was, which is the whole of what this evidence claims to notice.
	after := []string{"alpha", "gamma"}
	held.Store(&after)
	f.exit()

	require(t, len(f.errs) == 1, "a changed held set must fail exactly once: %v", f.errs)
	require(t, strings.Contains(f.errs[0], "is not what it was before this gate ran"),
		"the failure says what changed: %s", f.errs[0])
	require(t, strings.Contains(f.errs[0], "beta") && strings.Contains(f.errs[0], "gamma"),
		"the failure quotes both readings: %s", f.errs[0])
}

// TestResidencyUnchangedPassesWhenTheHeldSetDoesNot is the complement, and it is what stops
// the check above being satisfiable by something that always fails.
func TestResidencyUnchangedPassesWhenTheHeldSetDoesNot(t *testing.T) {
	srv := psServer(t, heldSet("alpha", "beta"))

	f := &fakeResidency{}
	ResidencyUnchanged(f, srv.URL+"/v1")
	f.exit()

	require(t, len(f.errs) == 0, "an unchanged held set is the passing case: %v", f.errs)
	require(t, f.said("RESIDENT BEFORE") && f.said("RESIDENT AFTER"),
		"both readings are reported, which is what makes the pass evidence: %v", f.logs)
}

// TestResidencyIsNotEstablishedWhenTheEndpointDoesNotStateIt is M itself: against an
// endpoint that answers no residency reading, the check must not report a comparison it
// never made.
//
// It does not fail the gate — an endpoint that states no residency is a real endpoint, and
// the precondition in [Reachable] is already written to be INAPPLICABLE there rather than
// unmet. What it must not do is log a before and an after and pass, because that is a run
// claiming evidence it does not have.
func TestResidencyIsNotEstablishedWhenTheEndpointDoesNotStateIt(t *testing.T) {
	srv := silentServer(t)

	f := &fakeResidency{}
	ResidencyUnchanged(f, srv.URL+"/v1")
	require(t, len(f.cleanups) == 0,
		"no after-reading is registered when there was no before-reading to compare it with")
	f.exit()

	require(t, len(f.errs) == 0, "an endpoint that states no residency is not a failure: %v", f.errs)
	require(t, f.said("RESIDENCY NOT ESTABLISHED"),
		"the run says it produced no residency evidence: %v", f.logs)
	require(t, !f.said("RESIDENT BEFORE") && !f.said("RESIDENT AFTER"),
		"and it does not report readings it did not take: %v", f.logs)
}

// TestResidencyIsEstablishedWhenTheEndpointHoldsNothing is the distinction M turns on, and
// it is the one the old reading could not make: an endpoint that ANSWERS and is holding
// nothing is not an endpoint that did not answer. The first is evidence — the held set was
// empty before and must be empty after — and the second is the absence of any.
//
// Without this the check above could be satisfied by treating every empty reading as
// unestablished, which would lose the evidence in exactly the case where a gate loading a
// model is most visible.
func TestResidencyIsEstablishedWhenTheEndpointHoldsNothing(t *testing.T) {
	held := heldSet()
	srv := psServer(t, held)

	f := &fakeResidency{}
	ResidencyUnchanged(f, srv.URL+"/v1")
	require(t, f.said("RESIDENT BEFORE"),
		"an endpoint holding nothing still answered the reading: %v", f.logs)
	require(t, !f.said("NOT ESTABLISHED"),
		"holding nothing is an answer, not a silence: %v", f.logs)

	// And the evidence bites: a gate that loads a model into an empty endpoint is exactly
	// the eviction this exists to notice, from the other end.
	loaded := []string{"alpha"}
	held.Store(&loaded)
	f.exit()
	require(t, len(f.errs) == 1, "loading into an empty endpoint is a change and must fail: %v", f.errs)
}

// TestResidencyFailsWhenTheReadingStopsBeingAnswerable is the third state, which the old
// nil-for-everything reading could not express at all: readable on the way in and not on
// the way out. That is not "nothing changed", it is the question becoming unanswerable while
// the gate was running, and it is reported rather than passed.
func TestResidencyFailsWhenTheReadingStopsBeingAnswerable(t *testing.T) {
	held := heldSet("alpha")
	answer := &atomic.Bool{}
	answer.Store(true)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/ps" || !answer.Load() {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, `{"models":[{"model":%q}]}`, (*held.Load())[0])
	}))
	t.Cleanup(srv.Close)

	f := &fakeResidency{}
	ResidencyUnchanged(f, srv.URL+"/v1")
	require(t, f.said("RESIDENT BEFORE"), "the reading was answerable on the way in: %v", f.logs)

	answer.Store(false)
	f.exit()

	require(t, len(f.errs) == 1, "an unanswerable after-reading is reported: %v", f.errs)
	require(t, strings.Contains(f.errs[0], "is not readable"), "%s", f.errs[0])
}

// require is a two-line assertion so this file does not reach for a matcher library to say
// "this must hold". A failure prints its own message and nothing else.
func require(t *testing.T, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}
