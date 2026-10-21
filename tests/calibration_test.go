package tests

// The calibration rung for this package's gates: a row is calibrated against a model, the
// configuration names a model, and if those are not the same model the row does not run.
//
// # Why this package has one at all — 2026-09-04, open.md item C
//
// `TestLibrarianE2E_MCP` asserts that no chat-template control token reaches the MCP caller,
// through `pkg/librarian/chatleak`, whose catalogue is a record of the templates that have
// been MEASURED — harmony's `<|…|>` and this second model's reasoning channel. The property
// is general ("nothing the chat template puts around the answer reaches the caller"); the
// patterns are not, and a model whose scaffolding is in neither template passes the check
// without the check having asked anything. It was registered as general and it is tuned, so
// it is registered as tuned and applies the rung like every other tuned ladder row.
//
// # Why it is restated here rather than imported
//
// The same reason the ladder head above it is: `internal/librariansrc/calibration_test.go` is
// `package librariansrc_test`, and an external test package is importable by nothing, ever.
// What is NOT restated is the DECISION — `libbench.RoleCalibration.Decide` — which moved into
// `libbench` on the same day precisely so that a second package applying this rung would not
// become a second copy of it. One implementation, pinned once, in
// `internal/librariansrc/calibration_test.go`.
//
// Nothing here dials, reads the environment, or opens the deployment's file.

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
)

// testCalibrationPath is the tuning registry, from this package's directory — which is where
// `go test` runs this binary. It is deliberately not derived from an environment variable,
// for the same reason `testBackendConfigPath` is not: a path that can be repointed is a path
// that can be pointed somewhere else.
const testCalibrationPath = "../internal/librariansrc/testdata/calibration.yaml"

// requireCalibrated is the rung. It reads which model this role's tuned tests were calibrated
// against, reads which model the test configuration names under that role's key, and returns
// the row's stance toward it. A tuned claim of a row that is not calibrated for the configured
// model is recorded under libbench.OutcomeTag and decides nothing (libbench/stance.go).
//
// It is called BEFORE the ladder head, as the tuned rows in `internal/librariansrc` call it:
// a row whose patterns are not this backend's must not ask that backend anything to find out.
func requireCalibrated(t *testing.T, role libbench.Role, unchecked string) libbench.Stance {
	t.Helper()

	cal, err := libbench.LoadCalibration(testCalibrationPath)
	if err != nil {
		// The file is committed, so it being unreadable is a defect in the repository and not
		// a precondition the run lacked — the same line `testBackendConfig` draws between an
		// absent configuration and an invalid one.
		t.Fatalf("TUNING REGISTRY INVALID: %s did not load: %v", testCalibrationPath, err)
	}
	rc, ok := cal.Role(role)
	if !ok {
		t.Fatalf("TUNING REGISTRY INVALID: %s declares no role %q, and a tuned test of that role has "+
			"nothing to compare against", testCalibrationPath, role)
	}

	arm, source := testBackendConfig(t, unchecked)
	got, ok := libbench.ArmValue(arm, rc.Key)
	if !ok {
		t.Fatalf("TUNING REGISTRY INVALID: role %q names configuration key %q, which %s has no field for",
			role, rc.Key, source)
	}

	d := rc.Decide(got, source, testCalibrationPath)
	if d.Note != "" {
		t.Logf("%s", d.Note)
	}
	if !d.Runs {
		// The row runs. What a tuned claim of this role does on this model is recorded beside
		// what it does on the calibrated one and does not decide the gate (libbench/stance.go).
		t.Logf("calibration: role %s — %s", role, strings.TrimSpace(d.Missing))
	}
	return libbench.NewStance(role, got, d)
}
