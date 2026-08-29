package librariansrc_test

// The rung a tuned row stands on: it is calibrated against a model, and the configuration
// names a model, and if those are not the same model the row does not run.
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
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/librarian/livegate"
)

// testCalibrationPath is the tuning registry, relative to this package's directory —
// which is where `go test` runs this binary. It is deliberately not derived from an
// environment variable, for the same reason `testBackendConfigPath` is not: a path that
// can be repointed is a path that can be pointed somewhere else.
const testCalibrationPath = "testdata/calibration.yaml"

// requireCalibrated is the rung. It reads which model this role's tuned tests were
// calibrated against, reads which model the test configuration names under that role's
// key, and refuses the run — on the ladder's terms — when they are not the same.
func requireCalibrated(t *testing.T, role libbench.Role, unchecked string) {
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

	d := calibrationDecision(rc, got, source)
	if d.Note != "" {
		t.Logf("%s", d.Note)
	}
	if d.Runs {
		return
	}
	livegate.Unmet(t, d.Missing, unchecked)
}

// calibrationVerdict is what the rung decided, and why.
//
// Runs is the whole answer; Note is what the log says when the run proceeds, and Missing is
// what [livegate.Unmet] reports when it does not.
type calibrationVerdict struct {
	Runs    bool
	Note    string
	Missing string
}

// calibrationDecision is the rung as a PURE FUNCTION of the registry's role declaration and
// the configured value.
//
// It is separated from `requireCalibrated` for the reason `livegate.Decide` is separated
// from `livegate.Unmet`, and stated in that package's own doc: both branches have to be
// pinnable by an offline test, and the only way to reach the refusing branch through the
// `*testing.T` version is to make a real gate refuse — which needs either a live backend or
// an edit to the committed configuration. A test that edits the configuration in order to
// observe the configuration being read is manufacturing its own condition, which is the
// defect one level up.
//
// It never reads the environment, never dials, and never sets anything.
func calibrationDecision(rc libbench.RoleCalibration, configured, source string) calibrationVerdict {
	for _, m := range rc.Models {
		if !m.Verifiable {
			// The identity is not in the configuration, so the comparison cannot be made at
			// all. It is said out loud and the run proceeds: a rung that cannot be evaluated
			// must not be reported as one that held, and must not refuse a run on a
			// comparison it never made either.
			return calibrationVerdict{
				Runs: true,
				Note: fmt.Sprintf("CALIBRATION NOT VERIFIABLE for role %s: %s",
					rc.Role, strings.TrimSpace(m.UnverifiableBecause)),
			}
		}
		if m.Model == configured {
			return calibrationVerdict{
				Runs: true,
				Note: fmt.Sprintf("calibration: role %s — %s names the model this row was "+
					"calibrated against, so it runs", rc.Role, source),
			}
		}
	}
	return calibrationVerdict{
		Missing: fmt.Sprintf(
			"this row is tuned to the %s role and %s names a model it was not calibrated against "+
				"(the calibration is recorded in %s, keyed on %q). Its patterns, fixtures and thresholds "+
				"were chosen against a different model, so its red would say only that — which is true, is "+
				"not a defect, and cannot be told apart from one. Add the configured model to %s with its "+
				"own tuned tests and this row runs again",
			rc.Role, source, testCalibrationPath, rc.Key, testCalibrationPath),
	}
}

// TestTheCalibrationRungRefusesAModelItWasNotCalibratedAgainst pins both branches of the
// rung, offline: no endpoint, no model, no credential, and nothing set in the environment.
//
// The committed registry is loaded and its declarations are asked about a configured value
// the test supplies. Nothing is written and no file is edited — what varies is the argument,
// which is the point of the decision being a function.
func TestTheCalibrationRungRefusesAModelItWasNotCalibratedAgainst(t *testing.T) {
	cal, err := libbench.LoadCalibration(testCalibrationPath)
	require.NoError(t, err, "the committed registry must load")

	for _, role := range []libbench.Role{libbench.RoleLLM, libbench.RoleEmbedder} {
		rc, ok := cal.Role(role)
		require.Truef(t, ok, "role %s is declared", role)
		require.NotEmptyf(t, rc.Models, "role %s has a model in scope", role)
		calibrated := rc.Models[0].Model
		require.Truef(t, rc.Models[0].Verifiable, "role %s's identity is verifiable from configuration", role)

		ran := calibrationDecision(rc, calibrated, testCalibrationPath)
		require.Truef(t, ran.Runs, "role %s: the model the registry names is the model it was calibrated against", role)
		require.Emptyf(t, ran.Missing, "role %s: a run that proceeds reports nothing missing", role)

		refused := calibrationDecision(rc, calibrated+"-but-not-really", testCalibrationPath)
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
	v := calibrationDecision(rr, "whatever-is-answering", testCalibrationPath)
	require.True(t, v.Runs, "an identity that cannot be read from configuration does not refuse a run")
	require.Contains(t, v.Note, "NOT VERIFIABLE", "and it says the comparison was not made")
}

// requireCalibratedForCase applies the rung for every role the case's own rubric declares
// a tuned element for. A case with no tuned element requires nothing, and says so, so that
// a reader of the log can tell "no calibration needed" from "the check did not run".
func requireCalibratedForCase(t *testing.T, caseName, unchecked string) {
	t.Helper()
	c, ok := libbench.Cases[caseName]
	if !ok {
		t.Fatalf("no case %q in the registry", caseName)
	}
	roles := libbench.TunedRoles(c)
	if len(roles) == 0 {
		t.Logf("calibration: case %s grades no element declared tuned to any model role", caseName)
		return
	}
	for _, r := range roles {
		requireCalibrated(t, r, unchecked)
	}
}
