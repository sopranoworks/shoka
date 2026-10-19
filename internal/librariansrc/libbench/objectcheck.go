package libbench

// The object-element check: run every object element's OWN predicate over the results it
// declares, and report what it could and could not tell apart.
//
// # Why it is not the corpus check
//
// A subject element is checked by running its predicate over every document of the corpus
// it grades and requiring exactly one — its subject — to satisfy it. An object element is
// computed from the librarian's Result, and there is no corpus of results to sweep: the
// space of Results is not enumerable, and a check that generated some would be checking a
// distribution nobody chose. So what an object element is checked against is DECLARED —
// beside the predicate, in the same table, as values.
//
//   - Every witness must pass. Without this, an element that always returned false would
//     satisfy every counterexample vacuously. That is the object half of "zero documents
//     satisfy it": an element that can never pass looks exactly like a hard question, and
//     nothing else in the suite would notice.
//   - Every counterexample must fail, and there must be at least one. A counterexample the
//     element passes is the wrong result that satisfies it, which is the whole finding.
//
// # Why the check runs the element's own predicate
//
// Same reason as the corpus check: a re-implementation would be a second declaration of
// what the element asks, free to drift from the first, and the drift would be invisible in
// exactly the direction that matters — the check would go on reporting a clean separation
// about a question the rubric had stopped asking. There is one predicate per element and
// both callers run it.

import (
	"fmt"
	"strings"
)

// ResultVerdict is one witness or counterexample and what the element said about it.
type ResultVerdict struct {
	Name   string
	Passed bool
}

// ObjectFinding is one object element's result.
type ObjectFinding struct {
	Case    string
	Element string
	From    string
	Witness []ResultVerdict
	Counter []ResultVerdict
}

// Vacuous reports that the element failed on a result that DOES exhibit what it names —
// it cannot pass on what it is about.
func (f ObjectFinding) Vacuous() bool {
	for _, w := range f.Witness {
		if !w.Passed {
			return true
		}
	}
	return len(f.Witness) == 0
}

// Loose reports that the element passed on a result that does NOT exhibit what it names.
func (f ObjectFinding) Loose() bool {
	for _, c := range f.Counter {
		if c.Passed {
			return true
		}
	}
	return false
}

// Undemonstrated reports that no counterexample was declared, so nothing was asked of the
// element at all.
func (f ObjectFinding) Undemonstrated() bool { return len(f.Counter) == 0 }

// FailedWitnesses and PassedCounters name the results that produced a verdict, for the
// message a red has to carry.
func (f ObjectFinding) FailedWitnesses() []string { return namesOf(f.Witness, false) }
func (f ObjectFinding) PassedCounters() []string  { return namesOf(f.Counter, true) }

func namesOf(vs []ResultVerdict, want bool) []string {
	var out []string
	for _, v := range vs {
		if v.Passed == want {
			out = append(out, v.Name)
		}
	}
	return out
}

// String is the row a report quotes.
func (f ObjectFinding) String() string {
	verdict := "OK"
	switch {
	case f.Undemonstrated():
		verdict = "NOTHING DECLARED THAT IT MUST FAIL"
	case f.Vacuous():
		verdict = "CANNOT PASS ON: " + strings.Join(f.FailedWitnesses(), "; ")
	case f.Loose():
		verdict = "PASSES ON: " + strings.Join(f.PassedCounters(), "; ")
	}
	return fmt.Sprintf("%-22s %-24s %d witness / %d counter  %s  <- %s",
		f.Case, f.Element, len(f.Witness), len(f.Counter), verdict, f.From)
}

// CheckObjectElements runs every object element of a rubric against its declared results.
func CheckObjectElements(caseName string, rub Rubric) []ObjectFinding {
	out := make([]ObjectFinding, 0, len(rub.Object))
	for _, o := range rub.Object {
		f := ObjectFinding{Case: caseName, Element: o.Name, From: o.From}
		for _, w := range o.Witness {
			f.Witness = append(f.Witness, ResultVerdict{Name: w.Name, Passed: o.Present(w.Result)})
		}
		for _, c := range o.Counter {
			f.Counter = append(f.Counter, ResultVerdict{Name: c.Name, Passed: o.Present(c.Result)})
		}
		out = append(out, f)
	}
	return out
}
