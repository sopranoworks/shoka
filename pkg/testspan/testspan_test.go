package testspan_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// readSpans reads the append-only sink — the half of the collection that has to survive a
// process being killed, so it is the half these tests read.
func readSpans(t *testing.T, path string) []testspan.Span {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the span file: %v", err)
	}
	var out []testspan.Span
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l == "" {
			continue
		}
		var s testspan.Span
		if err := json.Unmarshal([]byte(l), &s); err != nil {
			t.Fatalf("span line is not JSON: %q: %v", l, err)
		}
		out = append(out, s)
	}
	return out
}

// TestTheSinkIsWrittenLineByLine is the property the orchestrator depends on: a span is on
// disk the moment it is recorded, not when the process exits. A killed unit keeps whatever
// it had already said.
func TestTheSinkIsWrittenLineByLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)

	testspan.Record(t, testspan.Assert, "first", 3*time.Millisecond, "")
	afterOne := readSpans(t, path)
	if len(afterOne) != 1 {
		t.Fatalf("one span recorded, %d on disk: the sink is buffered, and a unit killed here "+
			"would lose what it had already measured", len(afterOne))
	}
	testspan.Record(t, testspan.Teardown, "second", time.Millisecond, "")
	if got := readSpans(t, path); len(got) != 2 {
		t.Fatalf("two spans recorded, %d on disk", len(got))
	}
	if afterOne[0].Name != "first" || afterOne[0].Kind != testspan.Assert || afterOne[0].NS != int64(3*time.Millisecond) {
		t.Fatalf("the span did not round-trip: %+v", afterOne[0])
	}
	if afterOne[0].Test != t.Name() {
		t.Fatalf("a span must name the test it came from; got %q", afterOne[0].Test)
	}
}

// TestAFailedBlockStillReportsWhatItSpent: a block that ends in t.Fatal unwinds through
// runtime.Goexit. A measurement apparatus that only records on the happy path measures the
// wrong half, so Measure records in a defer.
func TestAFailedBlockStillReportsWhatItSpent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)

	done := make(chan struct{})
	go func() {
		defer close(done)
		testspan.Measure(t, testspan.Assert, "a block that does not return", func() {
			runtime.Goexit()
		})
	}()
	<-done

	got := readSpans(t, path)
	if len(got) != 1 || got[0].Name != "a block that does not return" {
		t.Fatalf("a block that never returned recorded %d spans; it must record one: %+v", len(got), got)
	}
}

// TestARoundTripIsRequestWrittenToFirstByteAndToLast, and the span names the method and the
// path and NEVER the host — nothing an endpoint is addressed by reaches the record.
func TestARoundTripIsRequestWrittenToFirstByteAndToLast(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusTeapot)
		fl, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("a"))
		if fl != nil {
			fl.Flush()
		}
		// NOT A CEILING. This is the gap the test is ABOUT: it separates the first byte
		// from the last so the round-trip span has two distinguishable instants to
		// record. Twenty milliseconds is 247 times testspan.InProcessLatency (81µs, the
		// worst goroutine start-to-run measured here), which is what makes the two
		// instants distinguishable at all. DERIVED from that, and part of the subject.
		time.Sleep(20 * time.Millisecond)
		_, _ = w.Write([]byte("b"))
	}))
	defer srv.Close()

	c := &http.Client{Transport: testspan.Transport(t, "probe", nil)}
	resp, err := c.Get(srv.URL + "/some/path")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()

	got := readSpans(t, path)
	if len(got) != 1 {
		t.Fatalf("one round trip, %d spans", len(got))
	}
	s := got[0]
	if s.Kind != testspan.Trip {
		t.Fatalf("kind = %q, want %q", s.Kind, testspan.Trip)
	}
	if s.Name != "probe GET /some/path" {
		t.Fatalf("name = %q; it must carry the label, the method and the path", s.Name)
	}
	if strings.Contains(s.Name+s.Note, strings.TrimPrefix(srv.URL, "http://")) {
		t.Fatalf("the span carries the host %q: a record must not name an endpoint", srv.URL)
	}
	if s.FirstByteNS <= 0 {
		t.Fatal("the first byte was not recorded, so request-to-first-byte cannot be read")
	}
	if s.NS <= s.FirstByteNS {
		t.Fatalf("the whole trip (%dns) must be longer than its first byte (%dns): the server held "+
			"the body open for 20ms after the first write", s.NS, s.FirstByteNS)
	}
}

// TestNoSinkIsNotAFailure: the file sink is optional. A test run by hand with the variable
// unset still records to its own output, and nothing here may fail a subject because its
// measurement apparatus had nowhere to write.
func TestNoSinkIsNotAFailure(t *testing.T) {
	t.Setenv(testspan.FileEnv, "")
	testspan.Record(t, testspan.Assert, "no sink", time.Millisecond, "")
}

// --- the declaration ----------------------------------------------------------

// TestADeclaredCoreRunsOncePerRepetitionAndSaysWhichIterationItWas is the mechanism §1 of
// the repetition directive asks for: the test declares its core, the orchestrator sets the
// count, and the core runs that many times in ONE process. A process nobody asked runs it
// once, which is what an ordinary `go test` of an instrumented package does.
func TestADeclaredCoreRunsOncePerRepetitionAndSaysWhichIterationItWas(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)
	t.Setenv(testspan.RepeatEnv, "4")
	if got := testspan.Repetitions(); got != 4 {
		t.Fatalf("Repetitions() = %d, want 4", got)
	}
	runs := 0
	testspan.Repeatable(t, "a core", func() { runs++ })
	if runs != 4 {
		t.Fatalf("the core ran %d times, want 4", runs)
	}
	spans := readSpans(t, path)
	var core []testspan.Span
	for _, s := range spans {
		if s.Name == "a core" {
			core = append(core, s)
		}
	}
	if len(core) != 4 {
		t.Fatalf("recorded %d spans for the core, want 4", len(core))
	}
	for i, s := range core {
		if s.Kind != testspan.Assert {
			t.Fatalf("iteration %d recorded kind %q: a declared core is an Assert span and nothing else", i+1, s.Kind)
		}
		if s.Iter != i+1 || s.Iters != 4 {
			t.Fatalf("iteration %d recorded iter=%d iters=%d, want %d and 4", i+1, s.Iter, s.Iters, i+1)
		}
		if s.Note != "" {
			t.Fatalf("iteration %d that passed carries note %q", i+1, s.Note)
		}
	}
}

// TestAnUnaskedProcessRunsADeclaredCoreExactlyOnce: the declaration must not change what a
// test does when nobody asked for repetition, or every session pays for a facility only the
// orchestrator uses.
func TestAnUnaskedProcessRunsADeclaredCoreExactlyOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)
	t.Setenv(testspan.RepeatEnv, "")
	runs := 0
	testspan.Repeatable(t, "a core", func() { runs++ })
	if runs != 1 {
		t.Fatalf("the core ran %d times with no repetition asked for, want 1", runs)
	}
	for _, bad := range []string{"0", "-3", "not a number"} {
		t.Setenv(testspan.RepeatEnv, bad)
		if got := testspan.Repetitions(); got != 1 {
			t.Fatalf("%s=%q gave %d repetitions: a count nobody can read is not a reason to run "+
				"something a random number of times", testspan.RepeatEnv, bad, got)
		}
	}
}

// TestARepeatedCoreRecordsWhichIterationFailed is the fact the whole directive turns on:
// "failed 1 of 30" and "failed 30 of 30" are different things, and a record that cannot
// express either is why -count=1 took the flake detector away.
func TestARepeatedCoreRecordsWhichIterationFailed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)
	t.Setenv(testspan.RepeatEnv, "5")
	// A recorder whose Failed() can be made true without failing THIS test: the apparatus
	// has to be able to observe a failure without the observation failing the observer.
	rec := &failRecorder{TB: t, failOn: 3}
	testspan.Repeatable(rec, "a flaky core", func() { rec.iter++ })
	spans := readSpans(t, path)
	var notes []string
	for _, s := range spans {
		if s.Name == "a flaky core" {
			notes = append(notes, s.Note)
		}
	}
	if len(notes) != 5 {
		t.Fatalf("recorded %d iterations, want 5: a failing iteration must not stop the others, "+
			"or how many of how many cannot be counted", len(notes))
	}
	want := []string{"", "", "failed on iteration 3 of 5", "", ""}
	for i := range want {
		if notes[i] != want[i] {
			t.Fatalf("iteration %d note = %q, want %q", i+1, notes[i], want[i])
		}
	}
}

// TestACoreThatEndsInFatalSaysSoAndTheRestDoNotRun. t.Fatal unwinds through runtime.Goexit,
// which ends the test's goroutine: the iterations after it CANNOT run, and the record says
// that rather than implying they passed.
func TestACoreThatEndsInFatalSaysSoAndTheRestDoNotRun(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spans")
	t.Setenv(testspan.FileEnv, path)
	t.Setenv(testspan.RepeatEnv, "5")
	done := make(chan struct{})
	rec := &failRecorder{TB: t}
	go func() {
		defer close(done)
		defer func() { _ = recover() }()
		testspan.Repeatable(rec, "a fatal core", func() {
			rec.iter++
			if rec.iter == 2 {
				runtime.Goexit()
			}
		})
	}()
	<-done
	spans := readSpans(t, path)
	var notes []string
	for _, s := range spans {
		if s.Name == "a fatal core" {
			notes = append(notes, s.Note)
		}
	}
	if len(notes) != 2 {
		t.Fatalf("recorded %d iterations, want 2: the ones after a Goexit cannot run", len(notes))
	}
	if notes[0] != "" || notes[1] != "fatal on iteration 2 of 5" {
		t.Fatalf("notes = %q, want the second to name the iteration that did not finish", notes)
	}
}

// failRecorder is a testing.TB whose Failed() this test controls. It embeds the real one so
// Logf and Helper still work, and it never fails the enclosing test — an apparatus that can
// only be tested by failing the test that tests it cannot be tested.
type failRecorder struct {
	testing.TB
	iter   int
	failOn int
}

func (f *failRecorder) Failed() bool { return f.failOn != 0 && f.iter >= f.failOn }
func (f *failRecorder) Name() string { return "failRecorder" }

// Logf DISCARDS, and that is the point. Emit writes to both sinks, and the log sink is the
// test's own output — which the orchestrator reads. A simulated failing iteration written
// there would reach the record as a real one, and the orchestrator would report this
// package's declarations as suspect on the strength of a demonstration. The file sink is
// redirected to a temp path by every test here, so these spans are still readable by the
// test that made them and by nothing else.
func (f *failRecorder) Logf(string, ...any) {}
