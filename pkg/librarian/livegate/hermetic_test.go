package livegate_test

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

// TestEveryFunctionThatReachesABackendRefusesInTheHermeticScope pins the construction that
// replaced a filename: under livegate.ScopeEnv=hermetic each function that takes its backend
// from configuration FAILS and returns before reading a configuration or dialling anything. It
// is never a skip: it calls Fatalf directly and does not route through Unmet, so the opt-out
// cannot reach it (this test cannot export the opt-out to prove it, because
// TestTheOptOutIsReadAndNeverWritten forbids that). Reachable and ToolsUsable are not in the
// list: hermetic tests drive them against local fakes, and they take an address the caller
// supplies.
func TestEveryFunctionThatReachesABackendRefusesInTheHermeticScope(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryFunctionThatReachesABackendRefusesInTheHermeticScope")()
	t.Setenv(livegate.ScopeEnv, livegate.HermeticScope)

	for name, call := range map[string]func(r *probeReporter){
		"Backend": func(r *probeReporter) { livegate.Backend(r, "x") },
		"Refuse":  func(r *probeReporter) { assert.True(t, livegate.RefuseInHermeticScope(r, "a test head")) },
	} {
		r := &probeReporter{}
		call(r)
		assert.True(t, r.fatal, "%s: a failure", name)
		assert.False(t, r.skipped, "%s: never a skip", name)
		assert.Contains(t, r.msg, "hermetic scope", name)
		assert.Contains(t, r.msg, "Nothing was read and nothing was dialled", name)
	}
}

// TestOutsideTheHermeticScopeTheRefusalDoesNothing: the marker is the only thing that makes it
// refuse, and any other value (a live scope, nothing) leaves the rungs to decide as before.
func TestOutsideTheHermeticScopeTheRefusalDoesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOutsideTheHermeticScopeTheRefusalDoesNothing")()
	for _, v := range []string{"", "live", "always-run"} {
		t.Setenv(livegate.ScopeEnv, v)
		r := &probeReporter{}
		assert.False(t, livegate.RefuseInHermeticScope(r, "a test head"), "%q", v)
		assert.False(t, r.fatal || r.skipped, "%q", v)
	}
}
