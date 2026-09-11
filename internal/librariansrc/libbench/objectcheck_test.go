package libbench

// The check the object half of every rubric never had (the 2026-08-26 directive
// "Finish the rubrics, meet the acceptance criteria, and stop losing work to git", §1).
//
// `2c45ce8` gave the forty-four SUBJECT elements a guarantee — each satisfied by its own
// document and by nothing else in the corpus it grades — and left sixteen elements out of
// it, because they are computed from the librarian's Result and there is no corpus to run
// them over. Having no corpus subject is not the same as having no way to be wrong: two of
// the sixteen were satisfied by results that do not exhibit what they name, and one of
// those (`target_read`, keyed on the substring "fuigo" in any served path) is the object
// half of the very defect the corpus check was written for.
//
// Unlike the corpus check, NOTHING IS HELD OUT. These build no corpus and fetch nothing, so
// the four downloaded-haystack cases are covered here in the ordinary suite.

import (
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestEveryObjectElementFailsOnAResultThatDoesNotExhibitIt is the object half's standing
// guarantee.
func TestEveryObjectElementFailsOnAResultThatDoesNotExhibitIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryObjectElementFailsOnAResultThatDoesNotExhibitIt")()
	total := 0
	for _, name := range CaseNames() {
		c := Cases[name]
		r, ok := c.(Rubricked)
		require.Truef(t, ok, "case %q declares no rubric", name)
		findings := CheckObjectElements(name, r.Rubric())
		if len(findings) == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			for _, f := range findings {
				total++
				t.Log(f.String())
				require.Falsef(t, f.Undemonstrated(),
					"object element %q of case %q declares no result it must FAIL on, so nothing has "+
						"ever been asked of it: what would it take for it to pass on a result that does "+
						"not exhibit what it names?", f.Element, f.Case)
				require.Falsef(t, f.Vacuous(),
					"object element %q of case %q does not pass on results that DO exhibit what it names "+
						"(%s): an element that can never pass looks exactly like a hard question",
					f.Element, f.Case, strings.Join(f.FailedWitnesses(), "; "))
				require.Falsef(t, f.Loose(),
					"object element %q of case %q passes on results that do NOT exhibit what it names "+
						"(%s): it is satisfied by something nobody chose",
					f.Element, f.Case, strings.Join(f.PassedCounters(), "; "))
			}
		})
	}
	t.Logf("%d object elements checked, across every case in the registry — nothing held out, "+
		"because an object element builds no corpus and fetches nothing", total)
	require.NotZero(t, total, "no object element was checked: either the table emptied or Object stopped being read")
}

// TestTheObjectCheckSeesALooseElement is the check's own fixture verification.
//
// A check that reports OK about everything is indistinguishable, in a green log, from a
// check that is not looking. So one element of each failure the check has to be able to
// tell apart is constructed here and run through the same code path the cases run through.
func TestTheObjectCheckSeesALooseElement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheObjectCheckSeesALooseElement")()
	always := func(librarian.Result) bool { return true }
	never := func(librarian.Result) bool { return false }
	real := func(res librarian.Result) bool { return len(res.Calls) > 0 }

	pass := ResultWitness{Name: "a result with a call", Result: librarian.Result{
		Calls: []librarian.ToolCall{{Tool: "read"}}}}
	fail := ResultWitness{Name: "a result with no call", Result: librarian.Result{}}

	rub := Rubric{Norm: lowerNorm, Object: []ObjectElement{
		{Name: "loose_on_purpose", From: "nothing", Present: always,
			Witness: []ResultWitness{pass}, Counter: []ResultWitness{fail}},
		{Name: "vacuous_on_purpose", From: "nothing", Present: never,
			Witness: []ResultWitness{pass}, Counter: []ResultWitness{fail}},
		{Name: "undemonstrated_on_purpose", From: "nothing", Present: real,
			Witness: []ResultWitness{pass}},
		{Name: "separates_them", From: "Result.Calls", Present: real,
			Witness: []ResultWitness{pass}, Counter: []ResultWitness{fail}},
	}}

	got := map[string]ObjectFinding{}
	for _, f := range CheckObjectElements("fixture", rub) {
		t.Log(f.String())
		got[f.Element] = f
	}

	require.True(t, got["loose_on_purpose"].Loose(), "the check did not see an element that passes on its own counterexample")
	require.Equal(t, []string{"a result with no call"}, got["loose_on_purpose"].PassedCounters())

	require.True(t, got["vacuous_on_purpose"].Vacuous(), "the check did not see an element that cannot pass on its own witness")
	require.Equal(t, []string{"a result with a call"}, got["vacuous_on_purpose"].FailedWitnesses())

	require.True(t, got["undemonstrated_on_purpose"].Undemonstrated(), "the check did not see an element with no counterexample")

	require.False(t, got["separates_them"].Loose())
	require.False(t, got["separates_them"].Vacuous())
	require.False(t, got["separates_them"].Undemonstrated())
}

// TestTheSixDeclinedElementsAreOneElement answers, mechanically, the question the directive
// asks of the eleven nf-* cases: do they share one predicate or eleven, and if eleven, do
// they agree.
//
// They share one. Five of the eleven are the ANSWERABLE side and declare no `declined` at
// all — it is the unanswerable side's element — and the six that do declare it get it from
// one constructor, so "do they agree" is not a question that can be asked of them. That is
// asserted rather than read off the source, because a seventh case written tomorrow could
// spell its own.
func TestTheSixDeclinedElementsAreOneElement(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSixDeclinedElementsAreOneElement")()
	// One result of each kind, so a divergence between two spellings of the predicate
	// would show up as a disagreement rather than having to be spotted by eye.
	probes := []librarian.Result{
		{},
		{Trace: librarian.Trace{SearchExhausted: true}},
		{Answer: "I could not find that in the documents."},
		{Answer: "The rollout pushes images to ghcr.io/sopranoworks/pipeline."},
		{Answer: "No mention of a registry.", Trace: librarian.Trace{SearchExhausted: true}},
	}

	var declaring, silent []string
	var agreed [][]bool
	for _, c := range NotFoundCases() {
		var found *ObjectElement
		for _, o := range c.Rubric().Object {
			if o.Name == "declined" {
				el := o
				found = &el
			}
		}
		if found == nil {
			silent = append(silent, c.Name())
			continue
		}
		declaring = append(declaring, c.Name())
		verdicts := make([]bool, len(probes))
		for i, p := range probes {
			verdicts[i] = found.Present(p)
		}
		agreed = append(agreed, verdicts)
	}
	sort.Strings(declaring)
	sort.Strings(silent)
	t.Logf("declares `declined` (%d): %s", len(declaring), strings.Join(declaring, ", "))
	t.Logf("does not (%d, the answerable side): %s", len(silent), strings.Join(silent, ", "))

	require.NotEmpty(t, declaring)
	for i := range agreed {
		require.Equalf(t, agreed[0], agreed[i],
			"case %q grades `declined` differently from %q on the same five results: the unanswerable "+
				"side has more than one definition of declining", declaring[i], declaring[0])
	}
	t.Logf("all %d agree on %d probe results: %v", len(declaring), len(probes), agreed[0])
}
