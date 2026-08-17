// Package gatecheck holds the fixture that proves scripts/named-run.sh still
// detects a -run pattern that selects nothing.
//
// It is the same shape as internal/storage/ranking/testdata/bypass/bad.go: a
// deliberate specimen of each outcome the checker must tell apart, so the checker's
// own detection is demonstrated rather than assumed. The tests here assert nothing
// about Shoka; each exists only to produce one observable result — a PASS, a SKIP, a
// FAIL — for `scripts/named-run.sh --selftest` to check the accounting against.
//
// The package is test-only on purpose: it holds no production code and nothing
// imports it.
package gatecheck

import (
	"os"
	"testing"
)

// TestGateCheckFixturePasses is the specimen of a name that exists and passes.
// named-run must account for it as PASS.
func TestGateCheckFixturePasses(t *testing.T) {}

// TestGateCheckFixtureSkips is the specimen of a name that is selected but asserts
// nothing. named-run must NOT count it as a green assertion unless -a is given.
func TestGateCheckFixtureSkips(t *testing.T) {
	t.Skip("fixture: a selected test that asserts nothing")
}

// TestGateCheckFixtureFails is the specimen of a name that exists and fails.
// named-run must account for it as FAIL.
//
// It fails only when the selftest asks it to, so an ordinary `go test ./...` over
// this package stays green; the selftest sets GATECHECK_FIXTURE_FAIL=1 for the one
// invocation whose failure it is checking.
func TestGateCheckFixtureFails(t *testing.T) {
	if os.Getenv("GATECHECK_FIXTURE_FAIL") == "" {
		t.Skip("fixture: set GATECHECK_FIXTURE_FAIL=1 to make this specimen fail")
	}
	t.Error("fixture: this specimen fails on purpose")
}

// There is deliberately no TestGateCheckFixtureMispelled. That name is what the
// selftest passes to named-run to prove a name matching nothing is caught — the
// misspelling is the fixture.
