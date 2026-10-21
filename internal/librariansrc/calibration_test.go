package librariansrc_test

// The rung a tuned row stands on: it is calibrated against a model, and the configuration
// names a model, and if those are not the same model the row's TUNED claims are recorded
// and do not decide the gate (libbench/stance.go).
//
// # What it did until 2026-10-22
//
// It refused the row. That kept a commercial model — whose name no registry holds for long —
// out of the four rows that grade a chat template's leak forms, and nothing recorded what it
// did on them. The row runs now; see `libbench.Stance`. The paragraph below is the argument
// for not counting a tuned red as a defect, and it is unchanged: the tuned claim is still not
// a verdict on a model it was not tuned to. What differs is that it is now MEASURED.
//
// # Why this is a rung and not an assertion
//
// A tuned test asked of a model it was not calibrated against does not measure the model
// and does not measure the path. Its red says "these patterns are not this model's", which
// is TRUE and is not a finding — the patterns were never claimed to be. Counted as a
// failure it is a false alarm; counted as a pass it is worse. What it actually is, is a
// precondition the run did not have, which is exactly what the ladder is for: it fails
// naming what went unchecked, and an operator who declared `SHOKA_GATE_ALLOW_SKIP` in the
// invocation gets a skip that still says so. Nothing here sets that variable, and nothing
// here reads the deployment's configuration.
//
// # Why the roles a case needs are derived rather than listed
//
// `libbench.TunedRoles` asks the CASE which roles its own rubric declares tuned elements
// for. A hand-written list of "which gates are model-tuned" is a second declaration of
// something the rubrics already say, and it goes stale the first time an element is added
// or removed — silently, in the direction that matters, because a row that has stopped
// needing a calibration and a row whose calibration nobody noticed look identical from
// outside.

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// testCalibrationPath is the tuning registry, relative to this package's directory —
// which is where `go test` runs this binary. It is deliberately not derived from an
// environment variable, for the same reason `testBackendConfigPath` is not: a path that
// can be repointed is a path that can be pointed somewhere else.
const testCalibrationPath = "testdata/calibration.yaml"

// requireCalibrated is the rung. It reads which model this role's tuned tests were
// calibrated against, reads which model the test configuration names under that role's
// key, and returns the row's stance toward it: a tuned claim made through the stance fails
// the gate on the calibrated model and is recorded, not judged, on any other.
func requireCalibrated(t *testing.T, role libbench.Role, unchecked string) libbench.Stance {
	t.Helper()

	cal, err := libbench.LoadCalibration(testCalibrationPath)
	if err != nil {
		// The file is committed, so it being unreadable is a defect in the repository and
		// not a precondition the run lacked. That is the same line `testconfig_test.go`
		// draws between an absent configuration and an invalid one.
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

// The verdict type and the decision function stood here until 2026-09-04 (`open.md` item C).
// They are `libbench.CalibrationVerdict` and `libbench.RoleCalibration.Decide` now, moved
// rather than copied: the `tests` package gained a tuned ladder row that day and needs the
// same rung, and this file is `package librariansrc_test`, which nothing can import. Why the
// decision is a function apart from the rung at all is unchanged and is stated at its new
// site.

// TestTheCalibrationRungRefusesAModelItWasNotCalibratedAgainst pins both branches of the
// rung, offline: no endpoint, no model, no credential, and nothing set in the environment.
//
// The committed registry is loaded and its declarations are asked about a configured value
// the test supplies. Nothing is written and no file is edited — what varies is the argument,
// which is the point of the decision being a function.
func TestTheCalibrationRungRefusesAModelItWasNotCalibratedAgainst(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCalibrationRungRefusesAModelItWasNotCalibratedAgainst")()
	cal, err := libbench.LoadCalibration(testCalibrationPath)
	require.NoError(t, err, "the committed registry must load")

	for _, role := range []libbench.Role{libbench.RoleLLM, libbench.RoleEmbedder} {
		rc, ok := cal.Role(role)
		require.Truef(t, ok, "role %s is declared", role)
		require.NotEmptyf(t, rc.Models, "role %s has a model in scope", role)
		calibrated := rc.Models[0].Model
		require.Truef(t, rc.Models[0].Verifiable, "role %s's identity is verifiable from configuration", role)

		ran := rc.Decide(calibrated, testBackendConfigPath, testCalibrationPath)
		require.Truef(t, ran.Runs, "role %s: the model the registry names is the model it was calibrated against", role)
		require.Emptyf(t, ran.Missing, "role %s: a run that proceeds reports nothing missing", role)

		refused := rc.Decide(calibrated+"-but-not-really", testBackendConfigPath, testCalibrationPath)
		require.Falsef(t, refused.Runs, "role %s: a model the registry does not have in scope must not run a tuned row", role)
		require.Containsf(t, refused.Missing, string(role),
			"role %s: the refusal names the role, so a reader knows which calibration was missing", role)
		require.Containsf(t, refused.Missing, rc.Key,
			"role %s: the refusal names the configuration key, so a reader knows where to look", role)
	}

	// The unverifiable role proceeds and says so, rather than refusing on a comparison it
	// never made.
	rr, ok := cal.Role(libbench.RoleReranker)
	require.True(t, ok)
	v := rr.Decide("whatever-is-answering", testBackendConfigPath, testCalibrationPath)
	require.True(t, v.Runs, "an identity that cannot be read from configuration does not refuse a run")
	require.Contains(t, v.Note, "NOT VERIFIABLE", "and it says the comparison was not made")
}

// requireCalibratedForCase applies the rung for every role the case's own rubric declares
// a tuned element for. A case with no tuned element requires nothing, and says so, so that
// a reader of the log can tell "no calibration needed" from "the check did not run".
func requireCalibratedForCase(t *testing.T, caseName, unchecked string) libbench.Stance {
	t.Helper()
	c, ok := libbench.Cases[caseName]
	if !ok {
		t.Fatalf("no case %q in the registry", caseName)
	}
	roles := libbench.TunedRoles(c)
	if len(roles) == 0 {
		t.Logf("calibration: case %s grades no element declared tuned to any model role", caseName)
		return libbench.Stance{}
	}
	var st libbench.Stance
	for _, r := range roles {
		st = st.And(requireCalibrated(t, r, unchecked))
	}
	return st
}
