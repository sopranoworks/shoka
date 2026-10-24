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
	return NewStance(RoleEmbedder, "some-configured-model", CalibrationVerdict{Runs: calibrated})
}

// A claim that does not hold fails the gate on the calibrated model, and is recorded and
// fails nothing on any other. Both lines carry the same tag, which is what lets a report put
// the two side by side.
func TestStance_ATunedClaimFailsTheGateOnlyOnTheCalibratedModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStance_ATunedClaimFailsTheGateOnlyOnTheCalibratedModel")()

	cal := &recorder{}
	stanceOf(true).Claim(cal, RoleEmbedder, "no leak", false, "LEAK")
	require.Equal(t, []string{"LEAK"}, cal.errs, "calibrated: a claim that does not hold is a failure")

	other := &recorder{}
	stanceOf(false).Claim(other, RoleEmbedder, "no leak", false, "LEAK")
	require.Empty(t, other.errs, "uncalibrated: the same claim is a record, not a verdict")
	require.Contains(t, strings.Join(other.logs, "\n"), OutcomeTag+" role=embedder calibrated=false")
	require.Contains(t, strings.Join(other.logs, "\n"), "outcome=not-held")

	held := &recorder{}
	stanceOf(false).Claim(held, RoleEmbedder, "no leak", true, "LEAK")
	require.Empty(t, held.errs)
	require.Contains(t, strings.Join(held.logs, "\n"), "outcome=held")
}

func TestStance_AndKeepsTheRoleThatIsNotCalibrated(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStance_AndKeepsTheRoleThatIsNotCalibrated")()
	s := stanceOf(false).And(NewStance(RoleReranker, "some-ranker", CalibrationVerdict{Runs: true}))
	require.False(t, s.Calibrated(RoleEmbedder))
	require.True(t, s.Calibrated(RoleReranker))
	require.Equal(t, []Role{RoleEmbedder}, s.Uncalibrated())
	require.True(t, Stance{}.Calibrated(RoleEmbedder), "a role the row never asked about is not in doubt")
}
