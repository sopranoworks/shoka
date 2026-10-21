package tests

// The split, observed: the transport runs on a model nobody calibrated anything against, and
// the leak claim does not (2026-09-04).
//
// # Why this is a source check and not a run
//
// The thing to observe is what happens on an arm naming an uncalibrated model, and no session
// can produce that observation without a backend: the row's transport half needs a real
// endpoint to run at all, and the arm the repository commits names a model that IS calibrated,
// so the interesting direction never occurs here. Editing the committed configuration to make
// it occur is manufacturing the condition — the defect one level up, and the reason
// `libbench.RoleCalibration.Decide` is a pure function in the first place.
//
// What IS observable offline is the shape that decides it. Until 2026-10-22 `requireCalibrated`
// failed through `livegate.Unmet`, which calls `t.Fatalf` on the `*testing.T` it is given, so
// what ran and what did not was decided by WHICH `*testing.T` that was. It returns a stance now
// and the leak claim is recorded rather than refused on a model it was not calibrated against
// (libbench/stance.go); the claim stays inside its own subtest, so its record is a unit of its
// own and the transport's verdict is never mixed with it. That is in the syntax tree.
//
// It reads the tree and not the text: the comment above the rung names both halves, and a
// comment is not an `*ast.CallExpr`.

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The names this pin is written against. Spelled here so a rename fails it rather than
// emptying it: a function that is not found is a failure below, not a pass.
const (
	e2eRowFile = "librarian_e2e_test.go"
	e2eRow     = "TestLibrarianE2E_MCP"
	// The rung, and the assertion it guards.
	e2eRungCall = "requireCalibrated"
	e2eLeakCall = "assertNoControlTokenLeak"
)

// e2eTransportCalls are calls that must NOT be downstream of the rung, one per stage of the
// round trip, so that a body which quietly moved the whole thing inside the subtest fails
// here rather than passing on the rung's position alone.
//
// `testConfiguredBackend` is the ladder head, `CallTool` is the MCP request, and `wireText` is
// the response being read. Each is spelled once and each is checked for presence: a name
// nobody calls would make this pin pass vacuously.
var e2eTransportCalls = []string{"testConfiguredBackend", "CallTool", "wireText"}

// TestTheTransportRunsUncalibratedAndTheLeakClaimDoesNot is the split's pin.
//
// Three claims, and each is a property of where a call sits:
//
//  1. The rung is applied EXACTLY ONCE, and inside a closure — so its `t.Fatalf` reaches a
//     subtest's `*testing.T` and not the row's.
//  2. Every leak assertion is inside that same closure, after it. Nothing else in the row may
//     make the tuned claim.
//  3. No transport call is inside it. The round trip runs whatever the rung decides.
func TestTheTransportRunsUncalibratedAndTheLeakClaimDoesNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTransportRunsUncalibratedAndTheLeakClaimDoesNot")()
	src, err := os.ReadFile(e2eRowFile)
	require.NoError(t, err)
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, e2eRowFile, src, 0)
	require.NoError(t, err)

	var body *ast.BlockStmt
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == e2eRow {
			body = fd.Body
		}
	}
	require.NotNilf(t, body, "%s declares no function %s; the pin is reading the wrong file or the row was renamed",
		e2eRowFile, e2eRow)

	// The closure the rung is in. It is found BY the rung rather than by being the argument of
	// a `t.Run` — what matters is which *testing.T the refusal reaches, and that is the
	// closure's parameter, whatever the call around it is spelled.
	var guarded *ast.FuncLit
	rungs := 0
	var find func(n ast.Node, in *ast.FuncLit)
	find = func(n ast.Node, in *ast.FuncLit) {
		ast.Inspect(n, func(c ast.Node) bool {
			if c == nil {
				return true
			}
			if fl, ok := c.(*ast.FuncLit); ok && ast.Node(fl) != n {
				find(fl.Body, fl)
				return false
			}
			if ce, ok := c.(*ast.CallExpr); ok {
				if id, ok := ce.Fun.(*ast.Ident); ok && id.Name == e2eRungCall {
					rungs++
					guarded = in
				}
			}
			return true
		})
	}
	find(body, nil)

	require.Equalf(t, 1, rungs,
		"%s calls %s %d time(s); the calibration is applied exactly once, around the tuned claim",
		e2eRow, e2eRungCall, rungs)
	require.NotNilf(t, guarded,
		"%s calls %s at the TOP LEVEL of its body. livegate.Unmet fatals on the *testing.T it is "+
			"given, so a rung there refuses the whole row — the transport with it — which is what "+
			"`00265940` did and what the split undoes. It belongs inside the subtest that makes the "+
			"tuned claim", e2eRow, e2eRungCall)

	// Claim 2: every leak assertion is inside the guarded closure.
	leaksInside, leaksOutside := 0, []string{}
	// Claim 3: no transport call is inside it.
	transportInside, transportSeen := []string{}, map[string]bool{}

	var scan func(n ast.Node, inGuard bool)
	scan = func(n ast.Node, inGuard bool) {
		ast.Inspect(n, func(c ast.Node) bool {
			if c == nil {
				return true
			}
			if fl, ok := c.(*ast.FuncLit); ok && c != n {
				scan(fl.Body, inGuard || fl == guarded)
				return false
			}
			ce, ok := c.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch fn := ce.Fun.(type) {
			case *ast.Ident:
				name = fn.Name
			case *ast.SelectorExpr:
				name = fn.Sel.Name
			}
			switch {
			case name == e2eLeakCall:
				if inGuard {
					leaksInside++
				} else {
					leaksOutside = append(leaksOutside, fset.Position(ce.Pos()).String())
				}
			default:
				for _, want := range e2eTransportCalls {
					if name != want {
						continue
					}
					transportSeen[want] = true
					if inGuard {
						transportInside = append(transportInside, want+" at "+fset.Position(ce.Pos()).String())
					}
				}
			}
			return true
		})
	}
	scan(body, false)

	require.Positivef(t, leaksInside,
		"%s makes no leak claim at all; this pin would then be asserting about an assertion that "+
			"is not there, which is not the same as a claim that refuses", e2eRow)
	require.Emptyf(t, leaksOutside,
		"%s calls %s outside the calibrated closure, at %v: the tuned claim would then be made "+
			"against a model it was not calibrated against, which is the state open.md item C closed",
		e2eRow, e2eLeakCall, leaksOutside)
	require.Emptyf(t, transportInside,
		"%s runs part of the TRANSPORT inside the calibrated closure (%v). Everything there is "+
			"downstream of a rung that fatals on a mismatch, so it would stop running against every "+
			"model the leak catalogue does not know — which is the damage the split undoes",
		e2eRow, transportInside)
	for _, want := range e2eTransportCalls {
		require.Truef(t, transportSeen[want],
			"%s never calls %s; this pin names it as a stage of the round trip and a name nobody "+
				"calls makes the check vacuous", e2eRow, want)
	}

	t.Logf("%s: %d transport stage(s) above the rung, %d leak assertion(s) below it, %d rung",
		e2eRow, len(e2eTransportCalls), leaksInside, rungs)
}
