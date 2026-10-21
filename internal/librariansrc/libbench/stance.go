package libbench

// How a tuned row stands toward the model that is configured.
//
// # What changed on 2026-10-22, and why
//
// A tuned row used to REFUSE a model it was not calibrated against (`livegate.Unmet`). That
// kept a model's spelling out of the gate and kept the model out of the measurement: a
// commercial model, whose name no registry will ever hold for long, was never graded on the
// four rows that grade a chat template's leak forms, and nothing recorded what it did there.
//
// The row runs now. What it does not do on a model it was not calibrated against is let a
// TUNED claim decide the gate: the claim is evaluated, its outcome is logged on a line a
// reader (and a report) can set beside the same line from the calibrated model, and it fails
// nothing. Every claim that is not tuned — the path, the answer being non-empty, a marker
// the run never handed out — decides the gate on every model, as before.
//
// No rubric element, threshold or alternative is changed by this: the predicate each tuned
// element asks is the one it always asked. What moved is whether its verdict is a verdict
// of the gate or a record of the run, and that is decided by the registry, not by a name.

import (
	"fmt"
	"sort"
	"strings"
)

// Reporter is what a stance writes through. *testing.T satisfies it.
type Reporter interface {
	Helper()
	Logf(format string, args ...any)
	Errorf(format string, args ...any)
}

// OutcomeTag starts every line a stance writes about a tuned claim, so one grep over a run's
// log lists the claims and a report can pair them with another run's.
const OutcomeTag = "TUNED-OUTCOME"

// Stance is the result of the calibration rung for one row: for each role the row's tuned
// claims depend on, whether the configured model is the one the claims were calibrated
// against. The zero value is a row with no tuned role, which has nothing to qualify.
type Stance struct {
	roles map[Role]roleStance
}

type roleStance struct {
	calibrated bool
	configured string
}

// NewStance is the stance of one role.
func NewStance(role Role, configured string, v CalibrationVerdict) Stance {
	return Stance{roles: map[Role]roleStance{role: {calibrated: v.Runs, configured: configured}}}
}

// And is the stance of a row that depends on both.
func (s Stance) And(o Stance) Stance {
	out := Stance{roles: map[Role]roleStance{}}
	for r, v := range s.roles {
		out.roles[r] = v
	}
	for r, v := range o.roles {
		// A role asked twice is uncalibrated if either answer said so.
		if prev, ok := out.roles[r]; ok && !prev.calibrated {
			continue
		}
		out.roles[r] = v
	}
	return out
}

// Calibrated reports whether the configured model of the role is the one the role's tuned
// claims were calibrated against. A role the row never asked about is not in doubt.
func (s Stance) Calibrated(role Role) bool {
	v, ok := s.roles[role]
	return !ok || v.calibrated
}

// Uncalibrated lists the roles whose configured model is not the calibrated one, in [Roles]
// order.
func (s Stance) Uncalibrated() []Role {
	var out []Role
	for _, r := range Roles() {
		if v, ok := s.roles[r]; ok && !v.calibrated {
			out = append(out, r)
		}
	}
	return out
}

func (s Stance) configured(role Role) string { return s.roles[role].configured }

// Claim states one tuned claim's outcome. On the calibrated model a claim that does not hold
// fails the gate with failure; on any other model it is recorded and fails nothing.
func (s Stance) Claim(t Reporter, role Role, name string, held bool, failure string) {
	t.Helper()
	outcome := "held"
	if !held {
		outcome = "not-held"
	}
	cal := s.Calibrated(role)
	t.Logf("%s role=%s calibrated=%t configured=%q claim=%q outcome=%s",
		OutcomeTag, role, cal, s.configured(role), name, outcome)
	if held {
		return
	}
	if cal {
		t.Errorf("%s", failure)
		return
	}
	t.Logf("%s role=%s claim=%q did not hold on a model it was not calibrated against: recorded, "+
		"not a verdict of the gate (%s)", OutcomeTag, role, name, oneLine(failure))
}

// TunedElements names the elements of the case's rubric that are tuned to the role.
func TunedElements(c Case, role Role) []string {
	rk, ok := c.(Rubricked)
	if !ok {
		return nil
	}
	var out []string
	for _, e := range rk.Rubric().Elements {
		if e.Tuned.Declared() && e.Tuned.Role == role {
			out = append(out, e.Name)
		}
	}
	return out
}

// CorrectExcept is the grade's headline with the named elements not counted. A grade that
// does not know which elements it required answers with its own Correct.
func (g Grade) CorrectExcept(excluded []string) bool {
	if len(g.Required) == 0 {
		return g.Correct
	}
	skip := make(map[string]bool, len(excluded))
	for _, n := range excluded {
		skip[n] = true
	}
	for _, r := range g.Required {
		if !skip[r] && !g.Details[r] {
			return false
		}
	}
	return true
}

// Grade is the headline of a trial's grade under this stance. Every tuned element of the
// case is logged with its outcome, whichever model answered; the ones tuned to a role whose
// model is not the calibrated one are then left out of the headline, so the gate decides on
// what is not a model's spelling.
func (s Stance) Grade(t Reporter, caseName string, c Case, g Grade) bool {
	t.Helper()
	var excluded []string
	for _, role := range Roles() {
		for _, el := range TunedElements(c, role) {
			outcome := "held"
			if !g.Details[el] {
				outcome = "not-held"
			}
			cal := s.Calibrated(role)
			t.Logf("%s role=%s calibrated=%t configured=%q claim=%q outcome=%s",
				OutcomeTag, role, cal, s.configured(role), caseName+"/"+el, outcome)
			if !cal {
				excluded = append(excluded, el)
			}
		}
	}
	if len(excluded) == 0 {
		return g.Correct
	}
	sort.Strings(excluded)
	ok := g.CorrectExcept(excluded)
	t.Logf("%s case=%s headline without the uncalibrated element(s) [%s]: correct=%t (the grade's own: correct=%t)",
		OutcomeTag, caseName, strings.Join(excluded, " "), ok, g.Correct)
	return ok
}

// String is the stance for a log line.
func (s Stance) String() string {
	if len(s.roles) == 0 {
		return "no tuned role"
	}
	var parts []string
	for _, r := range Roles() {
		if v, ok := s.roles[r]; ok {
			parts = append(parts, fmt.Sprintf("%s calibrated=%t", r, v.calibrated))
		}
	}
	return strings.Join(parts, ", ")
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 240 {
		s = s[:240] + "…"
	}
	return s
}
