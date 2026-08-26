package libbench

// The check the rubrics never had: every element of every case, run over every document
// of the corpus it grades (the 2026-08-26 directive "A rubric element must be satisfiable
// only by its own subject").
//
// It is in the tree, and not a measurement taken once and written into a report, because
// the defect it is named after was found by accident a month after it was introduced and
// nothing in the suite could have found it. An element added tomorrow that two documents
// satisfy goes red tomorrow.

import (
	"context"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/stretchr/testify/require"
)

// downloadedTier is the tier whose corpora are fetched from HuggingFace.
//
// The four cases at this tier are held out of the in-tree check for one reason and it is
// not the rubrics: their Build downloads MMLU, QuALITY and legalbench, and a test in the
// ordinary suite must not fetch. The tiers already say exactly this — "the tiers say what
// a case COSTS" — so the hold-out is read off the case rather than listed beside it, and
// a new downloaded case is held out the day it is written instead of turning the suite
// into a fetch.
//
// They are NOT unchecked. They are checked in this session against the same corpora, by
// internal/librariansrc/element_ambiguity_diag_test.go, whose table is quoted in
// shoka/maintenance/reports/2026-08-26-an-element-and-its-subject.md. What this test
// cannot say about them is said there.
const downloadedTier = TierMMLU

// TestEveryElementIsSatisfiedOnlyByItsSubject builds each hermetic case's corpus with the
// writer a trial uses and runs each of its subject elements' own predicate over every
// document.
func TestEveryElementIsSatisfiedOnlyByItsSubject(t *testing.T) {
	ctx := context.Background()
	var heldOut []string
	for _, name := range CaseNames() {
		c := Cases[name]
		if c.Tier() == downloadedTier {
			heldOut = append(heldOut, name)
			continue
		}
		t.Run(name, func(t *testing.T) {
			findings, man, err := CheckElements(ctx, c)
			require.NoError(t, err)
			t.Logf("corpus: %d documents, %s", man.Docs, man.Hash)
			if len(findings) == 0 {
				t.Logf("no subject elements (every element of this case is a form or object element)")
			}
			for _, f := range findings {
				t.Log(f.String())
				require.Falsef(t, f.Unsatisfiable(),
					"element %q of case %q is satisfied by NOTHING in its corpus of %d documents: "+
						"it can never pass, and an element that can never pass looks exactly like a hard question",
					f.Element, f.Case, f.Docs)
				require.Falsef(t, f.Ambiguous(),
					"element %q of case %q is satisfied by %d documents (%s), not by its subject alone: "+
						"it can pass on an answer that drew on one of the others and never touched %s",
					f.Element, f.Case, len(f.Satisfy), strings.Join(f.Satisfy, ", "), f.Subject)
				require.Truef(t, f.OnSubject(),
					"element %q of case %q is satisfied by exactly one document, %s, and that is not the "+
						"subject it declares (%s)", f.Element, f.Case, f.Satisfy[0], f.Subject)
			}
		})
	}

	// The hold-out is named, in full, so a reader of a green run knows what it did not
	// cover — never a figure, never silence.
	sort.Strings(heldOut)
	t.Logf("NOT CHECKED HERE (tier %q — Build downloads its haystack): %s",
		downloadedTier, strings.Join(heldOut, ", "))
	require.NotEmpty(t, heldOut, "the downloaded tier is empty: either a case moved off it, or the tier was renamed")
}

// TestEveryCaseDeclaresItsWholeRubric proves the element table IS the rubric.
//
// Without this, the check above is only as complete as the tables happen to be: a case
// that computed an element inline in Grade — the shape every case had until this
// directive — would contribute a Details key the table never mentions, the check would
// walk straight past it, and a green run would say "every element checked" about a set
// that was missing one.
//
// It grades a zero Result, which exercises no model and no corpus: what is being compared
// is the KEYS, not the verdicts.
func TestEveryCaseDeclaresItsWholeRubric(t *testing.T) {
	for _, name := range CaseNames() {
		c := Cases[name]
		t.Run(name, func(t *testing.T) {
			r, ok := c.(Rubricked)
			require.Truef(t, ok, "case %q declares no rubric, so its elements cannot be checked against its corpus", name)

			declared := map[string]bool{}
			for _, n := range r.Rubric().Names() {
				declared[n] = true
			}
			graded := c.Grade(librarian.Result{}).Details
			for k := range graded {
				require.Truef(t, declared[k],
					"case %q grades an element %q that its rubric does not declare: it is computed inline in "+
						"Grade, so no corpus check has ever run over it", name, k)
			}
			for n := range declared {
				_, ok := graded[n]
				require.Truef(t, ok, "case %q declares an element %q that Grade never records", name, n)
			}
			t.Logf("%d elements: %s", len(declared), strings.Join(sortedKeys(declared), ", "))
		})
	}
}

// TestTheCheckSeesAnAmbiguousElement is the check's own fixture verification.
//
// A check that reports "one document" about everything is indistinguishable, in a green
// log, from a check that is not looking. So an element that TWO documents satisfy is
// constructed here and run through the same code path the cases run through, and the
// verdict is required to be the ambiguity. The corpus is the smallest real one in the
// registry rather than a hand-made pair, so the path under test is the one that reads a
// built corpus.
func TestTheCheckSeesAnAmbiguousElement(t *testing.T) {
	docs, man, err := BuildCorpusDocs(context.Background(), Cases["smoke"])
	require.NoError(t, err)
	require.Len(t, docs, 3)
	t.Logf("corpus: %d documents, %s", man.Docs, man.Hash)

	// "the" is in all three of smoke's documents; "fuigo" is in one; "kubernetes" is in
	// none. One predicate per outcome the check has to be able to tell apart.
	rub := Rubric{
		Norm: lowerNorm,
		Elements: []RubricElement{
			Says("ambiguous_on_purpose", smokeNeedlePath, "the"),
			Says("on_its_subject", smokeNeedlePath, "fuigo"),
			Says("satisfied_by_nothing", smokeNeedlePath, "kubernetes"),
			Says("wrong_subject", smokeNeedlePath, "meeting notes"),
		},
	}
	got := map[string]ElementFinding{}
	for _, f := range CheckElementsOn("fixture", rub, docs) {
		t.Log(f.String())
		got[f.Element] = f
	}

	require.True(t, got["ambiguous_on_purpose"].Ambiguous(), "the check did not see an element three documents satisfy")
	require.Len(t, got["ambiguous_on_purpose"].Satisfy, 3)

	require.False(t, got["on_its_subject"].Ambiguous())
	require.True(t, got["on_its_subject"].OnSubject())

	require.True(t, got["satisfied_by_nothing"].Unsatisfiable(), "the check did not see an element nothing satisfies")

	require.False(t, got["wrong_subject"].Ambiguous())
	require.False(t, got["wrong_subject"].OnSubject(), "the check did not see an element whose one document is not its subject")
	require.Equal(t, "docs/unrelated.md", got["wrong_subject"].Satisfy[0])
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
