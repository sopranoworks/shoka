package libbench

// Whose VOICE the match is in.
//
// The third check of the family, and the one the other two cannot make.
// `TestEveryElementIsSatisfiedOnlyByItsSubject` (2c45ce8) asks WHICH DOCUMENT satisfies an
// element; `TestEverySubjectReachesTheAnswerer` (92f8fb1) asks whether that document reaches
// the answerer. Both run their predicates over the corpus's documents. This one runs them
// over an ANSWER, and asks whether the element could be satisfied by the answer's CITATION
// of its source rather than by anything the model wrote — which is a text that never was a
// document, so neither of the other two has ever looked at it.
//
// # What was found, 2026-08-28
//
// `mmlu-recall`'s `tool` asks for "fuigo" and came back TRUE on a live answer whose prose
// says "the build tool" and never writes the word. The string that satisfied it was inside
// the citation `changelog/2026-07-03-fuigo-install.md` — the element the manifest calls
// "names the tool", satisfied by a file name rendered beside the sentence
// (reports/2026-08-28-the-twelve-again.md §3.3).
//
// The same run recorded `date` as the same shape surviving only because that answer's prose
// carried "July 3, 2026" independently: `2026-07-03` is in the path too. So the sweep is over
// what COULD satisfy an element, not over what did in one run — a rubric whose verdict
// depends on how a model chose to phrase one sentence is not measuring the element.
//
// # Where it lives
//
// Beside the other two rather than inside either. Its input is a `librarian.Result`; theirs
// are documents and rankings. Folding it into the ambiguity check would mean handing that
// check a Result it never takes, and the two would then fail together on unrelated causes.

import (
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// citedOnly is the answer a model would produce if it wrote nothing but its sources: every
// path this case's elements are about, in the citation form gpt-oss writes. Nothing here is the model's claim about anything.
func citedOnly(paths []string) librarian.Result {
	var b strings.Builder
	prov := librarian.NewProvenance()
	refs := make([]librarian.Reference, 0, len(paths))
	for _, p := range paths {
		m := prov.Mark(p)
		prov.Admit(p, "text")
		fmt.Fprintf(&b, "%s【%s】", m, p)
		refs = append(refs, librarian.Reference{Marker: m, Path: p, Status: librarian.ReferenceRead})
	}
	text := b.String()
	return librarian.Result{Answer: text, RawAnswer: text, Provenance: prov, References: refs}
}

// subjectPaths is every distinct path this rubric's subject elements are about.
func subjectPaths(r Rubric) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range r.Elements {
		if e.Subject == "" || seen[e.Subject] {
			continue
		}
		seen[e.Subject] = true
		out = append(out, e.Subject)
	}
	sort.Strings(out)
	return out
}

// TestNoElementIsSatisfiedByACitationAlone is the rule, over every case in the registry.
//
// An answer that cites its sources and says nothing else has claimed nothing, so no subject
// element may pass on it. Form elements are excluded by construction — they have no subject,
// and `non_empty` is TRUE on any text at all, which is what it is for.
//
// It needs no corpus and fetches nothing: the subjects are declared values, so the four
// downloaded-tier cases are swept here in the ordinary suite rather than held out.
//
// BREAK AND RESTORE (2026-08-28 §3): with withoutCitations' loop over the handed paths removed —
//
//	--- FAIL: TestNoElementIsSatisfiedByACitationAlone/mmlu-recall
//	    Error: element "tool" passes on an answer that cites its sources and claims nothing
func TestNoElementIsSatisfiedByACitationAlone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoElementIsSatisfiedByACitationAlone")()
	swept := 0
	for _, name := range CaseNames() {
		c := Cases[name]
		rk, ok := c.(Rubricked)
		if !ok {
			t.Errorf("case %q declares no rubric, so this check cannot see it", name)
			continue
		}
		r := rk.Rubric()
		paths := subjectPaths(r)
		if len(paths) == 0 {
			continue
		}
		t.Run(name, func(t *testing.T) {
			d := map[string]bool{}
			r.Apply(d, citedOnly(paths))
			for _, e := range r.Elements {
				if e.Subject == "" {
					continue
				}
				swept++
				if d[e.Name] != e.Absent {
					t.Errorf("element %q passes on an answer that cites its sources and "+
						"claims nothing.\n  subject: %s\n  answer:  %q\n"+
						"The words inside a path are the corpus's, not the model's: an element "+
						"satisfied by one is measuring how a file was named.",
						e.Name, e.Subject, citedOnly(paths).RawAnswer)
				}
			}
		})
	}
	if swept < 30 {
		t.Fatalf("only %d subject elements swept; the registry is not being reached", swept)
	}
}

// TestTheVoiceCheckSeesAnElementThatReadsThePath is the check's own fixture, and it is also
// the SWEEP: it names every element that WOULD be satisfied by a path if the rule were not
// applied, which is the list §3 asked for.
//
// It is the non-vacuity half. An element whose alternatives appear nowhere in its own
// subject's path is one this check cannot fail either way, and a check that only ever ran
// over those would be green for the wrong reason. So at least one element must be TRUE with
// the citations undeclared and FALSE with them declared — the strip doing the work, on a
// real element, rather than on a fixture written to be caught.
func TestTheVoiceCheckSeesAnElementThatReadsThePath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheVoiceCheckSeesAnElementThatReadsThePath")()
	type found struct{ caseName, element, subject string }
	var reads []found

	for _, name := range CaseNames() {
		rk, ok := Cases[name].(Rubricked)
		if !ok {
			continue
		}
		r := rk.Rubric()
		paths := subjectPaths(r)
		if len(paths) == 0 {
			continue
		}
		// The same answer, with the run's table NOT declared: nothing is stripped, and the
		// element reads the path exactly as it did before 2026-08-28.
		bare := citedOnly(paths)
		bare.Provenance = nil

		before, after := map[string]bool{}, map[string]bool{}
		r.Apply(before, bare)
		r.Apply(after, citedOnly(paths))

		for _, e := range r.Elements {
			if e.Subject == "" {
				continue
			}
			if before[e.Name] != e.Absent && after[e.Name] == e.Absent {
				reads = append(reads, found{name, e.Name, e.Subject})
			}
		}
	}

	for _, f := range reads {
		t.Logf("READS THE PATH: %-18s %-16s <- %s", f.caseName, f.element, f.subject)
	}
	if len(reads) == 0 {
		t.Fatal("no element in the registry can be satisfied by its subject's path, so " +
			"TestNoElementIsSatisfiedByACitationAlone is green whatever the rule does. " +
			"Either every path was renamed or the strip is running in both arms.")
	}
	t.Logf("%d subject elements read the path before the rule and do not after it", len(reads))
}
