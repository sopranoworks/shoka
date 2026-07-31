//go:build ignore

// Package badpkgimport is a deliberately-bad fixture for the Anchor-4
// module-boundary linter self-test (TestPkgBoundaryScannerDetectsViolation). It
// imports the ROOT module the way pkg/auth once imported internal/reqtrace before
// the 08f4071 halt, alongside an intra-module import that must NOT be flagged — so
// the self-test proves the detector distinguishes the two rather than flagging
// anything that starts with the Shoka prefix.
//
// The //go:build ignore tag and the testdata/ location keep it out of every real
// build and out of the module-wide scans; only the self-test parses it directly. It
// is never compiled, so it need not be wired to anything.
package badpkgimport

import (
	// VIOLATION: reaches from pkg/ into the root module.
	"github.com/sopranoworks/shoka/internal/reqtrace"

	// NOT a violation: intra-module, and the self-test asserts it is left alone.
	"github.com/sopranoworks/shoka/pkg/tokenfp"
)

var _ = reqtrace.Middleware
var _ = tokenfp.Fingerprint
