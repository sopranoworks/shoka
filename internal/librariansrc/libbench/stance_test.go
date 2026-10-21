package libbench

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// recorder is a Reporter that keeps what it was told.
type recorder struct {
	logs, errs []string
}

func (*recorder) Helper() {}
func (r *recorder) Logf(f string, a ...any) {
	r.logs = append(r.logs, fmt.Sprintf(f, a...))
}
func (r *recorder) Errorf(f string, a ...any) {
	r.errs = append(r.errs, fmt.Sprintf(f, a...))
}

func stanceOf(calibrated bool) Stance {
	return NewStance(RoleLLM, "some-configured-model", CalibrationVerdict{Runs: calibrated})
}

// A claim that does not hold fails the gate on the calibrated model, and is recorded and
// fails nothing on any other. Both lines carry the same tag, which is what lets a report put
// the two side by side.
func TestStance_ATunedClaimFailsTheGateOnlyOnTheCalibratedModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStance_ATunedClaimFailsTheGateOnlyOnTheCalibratedModel")()

	cal := &recorder{}
	stanceOf(true).Claim(cal, RoleLLM, "no leak", false, "LEAK")
	require.Equal(t, []string{"LEAK"}, cal.errs, "calibrated: a claim that does not hold is a failure")

	other := &recorder{}
	stanceOf(false).Claim(other, RoleLLM, "no leak", false, "LEAK")
	require.Empty(t, other.errs, "uncalibrated: the same claim is a record, not a verdict")
	require.Contains(t, strings.Join(other.logs, "\n"), OutcomeTag+" role=llm calibrated=false")
	require.Contains(t, strings.Join(other.logs, "\n"), "outcome=not-held")

	held := &recorder{}
	stanceOf(false).Claim(held, RoleLLM, "no leak", true, "LEAK")
	require.Empty(t, held.errs)
	require.Contains(t, strings.Join(held.logs, "\n"), "outcome=held")
}

// The headline of a grade leaves out the elements tuned to an uncalibrated role and nothing
// else: a general element that fails still fails it.
func TestStance_TheHeadlineLeavesOutOnlyTheUncalibratedTunedElements(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStance_TheHeadlineLeavesOutOnlyTheUncalibratedTunedElements")()
	c := Cases["smoke"]
	tuned := TunedElements(c, RoleLLM)
	require.NotEmpty(t, tuned, "precondition: smoke grades an element tuned to the llm role")

	general := grade(map[string]bool{"non_empty": true, "stripped_clean": false, "date": true},
		"non_empty", "stripped_clean", "date")
	require.False(t, general.Correct, "precondition: the tuned element failing fails the grade itself")

	r := &recorder{}
	require.True(t, stanceOf(false).Grade(r, "smoke", c, general),
		"uncalibrated: the tuned element is not counted")
	require.Contains(t, strings.Join(r.logs, "\n"), "claim=\"smoke/stripped_clean\" outcome=not-held")

	r = &recorder{}
	require.False(t, stanceOf(true).Grade(r, "smoke", c, general),
		"calibrated: the grade is the grade")

	bad := grade(map[string]bool{"non_empty": false, "stripped_clean": true, "date": true},
		"non_empty", "stripped_clean", "date")
	require.False(t, stanceOf(false).Grade(&recorder{}, "smoke", c, bad),
		"a general element failing is not excused by the model being uncalibrated")
}

func TestStance_AndKeepsTheRoleThatIsNotCalibrated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStance_AndKeepsTheRoleThatIsNotCalibrated")()
	s := stanceOf(false).And(stanceOf(true))
	require.False(t, s.Calibrated(RoleLLM))
	require.Equal(t, []Role{RoleLLM}, s.Uncalibrated())
	require.True(t, Stance{}.Calibrated(RoleEmbedder), "a role the row never asked about is not in doubt")
}
