//go:build devtool

package main

// Collection. What is collected, per unit, is the name, the outcome, the time inside the
// asserted block, and — where the unit reaches an endpoint — the round trip itself. START,
// COMPILE AND TEARDOWN ARE RECORDED SEPARATELY, and they are never added into the figure a
// reader compares.
//
// Two sinks are read for the same reason pkg/testspan writes two: the stream, which needs no
// environment, and the file, which survives a unit that was killed at its deadline.

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"strings"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// testEvent is `go test -json`'s own record. Only the fields that are read are declared.
type testEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Output  string  `json:"Output"`
	Elapsed float64 `json:"Elapsed"`
}

// TestRecord is one test function's outcome as go test reported it. Elapsed here is the
// TEST's wall clock, which includes its own waits; it is kept because it is what the record
// has always quoted, and it is reported BESIDE the asserted-block time rather than as it.
type TestRecord struct {
	Name    string `json:"name"`
	Action  string `json:"action"`
	WallNS  int64  `json:"wall_ns"`
	Package string `json:"package"`
	// Ran, FailedIn and FirstFailedAt are filled in only when a unit was repeated as a
	// PROCESS: how many of the unit's iterations ran this test, how many of them it failed
	// in, and which iteration it first failed in. ONE ROW PER TEST, not one per iteration,
	// because the fact wanted here is 1-of-30 against 30-of-30 and thirty rows say neither.
	Ran           int `json:"ran,omitempty"`
	FailedIn      int `json:"failed_in,omitempty"`
	FirstFailedAt int `json:"first_failed_at,omitempty"`
}

type collector struct {
	tests map[string]*TestRecord
	order []string
	spans []testspan.Span
	seen  map[string]bool
	echo  io.Writer
	// cached is set when go test answered this unit from its build cache instead of running
	// it. Every unit this orchestrator builds carries -count=1, so this cannot happen — and
	// it is watched for anyway, because the failure it guards against is silent: a cached
	// unit prints `ok … (cached)`, passes, and contributes a sixty-millisecond wall clock to
	// a figure a reader will compare with a run that actually happened.
	cached bool
}

func newCollector(echo io.Writer) *collector {
	return &collector{tests: map[string]*TestRecord{}, seen: map[string]bool{}, echo: echo}
}

// consume reads the unit's stdout while the unit is alive. It never blocks the unit: a
// short read is a short read, and whatever arrived is what is recorded.
func (c *collector) consume(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		var ev testEvent
		if err := json.Unmarshal(line, &ev); err != nil {
			// Not a -json line: a build error or a panic go test prints raw. Keep it
			// visible; a unit that failed to compile must not look like a unit that passed.
			if c.echo != nil {
				_, _ = c.echo.Write(append(append([]byte{}, line...), '\n'))
			}
			continue
		}
		if c.echo != nil && ev.Output != "" {
			_, _ = io.WriteString(c.echo, ev.Output)
		}
		c.event(ev)
	}
}

func (c *collector) event(ev testEvent) {
	if strings.Contains(ev.Output, "\t(cached)") {
		c.cached = true
	}
	if ev.Output != "" {
		if i := strings.Index(ev.Output, testspan.Prefix); i >= 0 {
			c.span([]byte(strings.TrimSpace(ev.Output[i+len(testspan.Prefix):])))
		}
	}
	if ev.Test == "" {
		return
	}
	key := ev.Package + "." + ev.Test
	tr, ok := c.tests[key]
	if !ok {
		tr = &TestRecord{Name: ev.Test, Package: ev.Package}
		c.tests[key] = tr
		c.order = append(c.order, key)
	}
	switch ev.Action {
	case "pass", "fail", "skip":
		tr.Action = ev.Action
		tr.WallNS = int64(ev.Elapsed * 1e9)
	case "run":
		if tr.Action == "" {
			tr.Action = "run"
		}
	}
}

func (c *collector) span(b []byte) {
	var s testspan.Span
	if err := json.Unmarshal(b, &s); err != nil || s.Name == "" {
		return
	}
	k := s.Test + "\x00" + string(s.Kind) + "\x00" + s.Name + "\x00" + itoa(s.UnixNS)
	if c.seen[k] {
		return
	}
	c.seen[k] = true
	c.spans = append(c.spans, s)
}

// drainSpanFile reads the append-only sink after the unit has ended. This is the half of the
// collection that survives a kill: the stream stops at the moment the process died, the file
// holds every span written before it.
func (c *collector) drainSpanFile(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		c.span(sc.Bytes())
	}
}

func (c *collector) records() []TestRecord {
	out := make([]TestRecord, 0, len(c.order))
	for _, k := range c.order {
		out = append(out, *c.tests[k])
	}
	return out
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [24]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
