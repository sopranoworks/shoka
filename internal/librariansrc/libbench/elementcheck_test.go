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
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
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
	defer testspan.Open(t, testspan.Assert, "TestEveryElementIsSatisfiedOnlyByItsSubject")()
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
	defer testspan.Open(t, testspan.Assert, "TestEveryCaseDeclaresItsWholeRubric")()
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
	defer testspan.Open(t, testspan.Assert, "TestTheCheckSeesAnAmbiguousElement")()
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

// --- the reach check: an element's subject must reach the answerer ------------------

// probeLimit is the search limit the check asks with. It is the limit the moved gates
// pass their stand-in (`ServedReader{Limit: 10}`), so what this calls retrieved is what
// those gates call retrieved; the SERVED window inside it is the loop's own
// `librarian.AutoReadPlaces()`, read from pkg/librarian rather than spelled again.
const probeLimit = 10

// reachConfig is the stand-in wiring: no model, no embedder, no vector index. It is the
// configuration the moved gates use, and the door it drives is Corpus.SearchReading —
// the one internal/tools/librarian.go wires. A BARE corpus meant two different things
// across this branch (a substring walk at 8cb435c, the one degrading route at the tip),
// so a check that took the other route would be measuring the wiring.
func reachConfig() Config {
	return Config{
		Name: "reach-check", Provider: "openai",
		BaseURL: "http://stand-in.invalid/v1", Model: "stand-in-no-model",
		EmbedModel: HashEmbedderModel, MaxSteps: 6,
	}
}

// TestEverySubjectReachesTheAnswerer is the other half of §2a's guarantee.
//
// It replaces, and merges, TestEveryPhrasingReachesTheDocumentsItsRubricIsAbout, which
// asked the same question of the same table through a different window. The two rules it
// now applies together:
//
//   - ABSOLUTE, on the case's own canonical question: every subject element's subject must
//     be SERVED. One that is not is INERT — it cannot be testing what it names, however
//     precisely it is worded — and that is a failure.
//   - RELATIVE, on every other phrasing of the family: a paraphrase must serve at least
//     what the canonical question serves, so a phrasing drawn at runtime cannot quietly
//     make the fixture weaker than the one the case was written with.
//
// Object elements are out of scope and are not swept: they are computed from the
// librarian's Result and no document is their subject (objectelement.go).
func TestEverySubjectReachesTheAnswerer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEverySubjectReachesTheAnswerer")()
	ctx := context.Background()
	cfg := reachConfig()
	in := StandInOf(&ServedReader{})

	held, err := LoadRegressions(".")
	require.NoError(t, err)
	t.Logf("regression file %s: %d recorded phrasing(s), asked here with the rest",
		RegressionFile, len(held))
	t.Logf("window: search limit %d, served places %d (librarian.AutoReadPlaces)",
		probeLimit, librarian.AutoReadPlaces())

	var heldOut, noSubjects, everyDocServed, measured []string
	for _, name := range CaseNames() {
		c := Cases[name]
		if c.Tier() == downloadedTier {
			heldOut = append(heldOut, name)
			continue
		}
		if r, ok := c.(Retired); ok && r.Retired() != "" {
			heldOut = append(heldOut, name+" (retired: "+r.Retired()+")")
			continue
		}
		t.Run(name, func(t *testing.T) {
			fam := append(QuestionFamily(c), RegressionQuestions(held, name)...)

			// Asked of the RUBRIC before anything is built — item AV, 2026-09-03. This case
			// used to build its whole corpus and then report that it had no subject to reach.
			subjects, sErr := SubjectElementNames(c)
			require.NoError(t, sErr)
			if len(subjects) == 0 {
				noSubjects = append(noSubjects, name)
				t.Logf("no subject elements: this case's rubric is about the answer and the " +
					"result object, so retrieval has no subject to reach")
				return
			}
			measured = append(measured, name)

			// ONE build for the whole family — item AV, 2026-09-03. The corpus does not
			// depend on the question, and the probe is read-only, so the phrasings below
			// are asked of the same corpus the canonical question was asked of instead of
			// a fresh identical one per phrasing.
			probe, err := OpenReachProbe(ctx, cfg, c, in)
			require.NoError(t, err)
			defer probe.Close()
			man := probe.Corpus()

			canon, err := probe.Subjects(ctx, fam[0], probeLimit)
			require.NoError(t, err)
			// The exact negation of the branch this replaced: the rubric has just said there
			// are subject elements, so an empty table is no longer a case to skip but a
			// disagreement between the rubric and the probe. It is not a new subject — it is
			// the old `if len(canon) == 0 { skip }` with its condition now unreachable.
			require.NotEmptyf(t, canon, "case %q declares %d subject element(s) and the reach "+
				"table for its own question is empty", name, len(subjects))
			t.Logf("corpus: %d documents, %s", man.Docs, man.Hash)
			if man.Docs <= librarian.AutoReadPlaces() {
				everyDocServed = append(everyDocServed, name)
				t.Logf("NOT A CONTEST: the corpus holds no more documents than the serving window, " +
					"so every question serves every document and no subject can be told from another")
			}
			t.Logf("canonical %q served %v", fam[0], canon[0].Served)
			reachedByCanon := map[string]bool{}
			for _, f := range canon {
				t.Log(f.String())
				reachedByCanon[f.Element] = f.Reached
				require.Falsef(t, f.Inert(),
					"element %q of case %q is INERT: its subject %s is at rank %d of %d and the "+
						"answerer is served %v, so no answer this case can produce was written from it. "+
						"An unambiguous element whose subject never arrives asserts nothing.",
					f.Element, f.Case, f.Subject, f.Rank, f.Retrieved, f.Served)
			}
			for _, q := range fam[1:] {
				got, gErr := probe.Subjects(ctx, q, probeLimit)
				require.NoError(t, gErr)
				for _, f := range got {
					t.Logf("  [%s] %s", shortQ(q), f.String())
					if reachedByCanon[f.Element] && f.Inert() {
						t.Errorf("phrasing %q does not serve %s, which the case's own question does: "+
							"a family member that reaches less than the canonical question makes the "+
							"fixture weaker than the one the case was written with (rank %d of %d, served %v)",
							q, f.Subject, f.Rank, f.Retrieved, f.Served)
					}
				}
			}
		})
	}

	sort.Strings(heldOut)
	sort.Strings(noSubjects)
	sort.Strings(everyDocServed)
	sort.Strings(measured)
	t.Logf("NOT CHECKED HERE (%d): %s", len(heldOut), strings.Join(heldOut, ", "))
	t.Logf("no subject elements (%d): %s", len(noSubjects), strings.Join(noSubjects, ", "))
	t.Logf("NOT A CONTEST — corpus no larger than the serving window (%d): %s",
		len(everyDocServed), strings.Join(everyDocServed, ", "))
	require.NotEmpty(t, heldOut, "nothing is held out: either the downloaded tier emptied or Retired went unread")
	// open.md item AW: a case whose SubjectElementNames under-reports to zero lands in
	// noSubjects exactly where a case with a genuinely subject-less rubric does — a count
	// alone cannot tell them apart, because both are "zero" the same way. So the no-subject
	// set is pinned by NAME, not by count: wantNoSubjects is every case whose rubric is
	// known, today, to have nothing for retrieval to reach (an answer/result-object-only
	// rubric). A case moving OUT of this list (gained a subject element) or INTO it
	// (SubjectElementNames started reporting zero for a case that used to have one) is a
	// change to what the rubric declares or a defect in the count, and either way it must
	// be seen, not silently absorbed into "no subject elements".
	wantNoSubjects := []string{
		"nf-adjacent-cluster", "nf-band-saturated", "nf-no-overlap",
		"nf-scattered-large", "nf-scattered-medium", "nf-scattered-small", "nf-tiny-corpus",
		"synthesis-6doc",
	}
	require.ElementsMatch(t, wantNoSubjects, noSubjects,
		"the set of cases with no subject element changed — either a rubric gained or lost "+
			"one, or SubjectElementNames under-reported for a case that has one (open.md AW)")
	require.Equal(t, len(CaseNames()), len(heldOut)+len(noSubjects)+len(measured),
		"every case must be held out, have no subject element, or be measured — none may be "+
			"silently neither")
}

// shortQ trims a phrasing for a log row.
func shortQ(q string) string {
	if len(q) <= 44 {
		return q
	}
	return q[:41] + "..."
}

// TestAReusedProbeAnswersAsAFreshBuildWould is item AV's change verified rather than
// asserted.
//
// The two sweeping checks now build one corpus per case per route and ask the whole question
// family of it, where they used to build one per phrasing. The whole of what makes that
// legitimate is that the built corpus is not changed by being asked: an answer must be a
// function of its own query and of the corpus, so the table a REUSED probe produces for a
// phrasing must be the table a FRESH build produces for it.
//
// # The fixture has to pose the difference, and it is verified here before anything is
// # compared
//
// The first version of this test asked the TERM route, and its break — an env that starts
// remembering its first answer — PASSED. The reason is in the both-route log: for every
// hermetic case the term column is IDENTICAL across a question family (`generated-compound`
// serves the same three documents at ranks 1, 2 and 3 for all four phrasings), and the fused
// column is what moves. A probe that returned its first answer for every later question was
// therefore returning the right answer, and the comparison was comparing a table with itself.
//
// So it asks BOTH routes, and it requires the two phrasings to disagree before it trusts the
// equality it then asserts. `manifest/always-hold.md`: a land whose retrieved set does not
// pose the difference is not built.
//
// It is not a speed test and asserts no duration. `manifest/never.md` forbids a measured
// number in a test, and a wall clock is one.
func TestAReusedProbeAnswersAsAFreshBuildWould(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAReusedProbeAnswersAsAFreshBuildWould")()
	ctx := context.Background()
	cfg := reachConfig()
	in := StandInOf(&ServedReader{})

	// A case with several subject elements and a family whose phrasings rank differently.
	const name = "generated-compound"
	c := Cases[name]
	subjects, err := SubjectElementNames(c)
	require.NoError(t, err)
	require.NotEmptyf(t, subjects, "case %q declares no subject element, so there is no table to compare", name)
	fam := QuestionFamily(c)
	require.GreaterOrEqualf(t, len(fam), 2, "case %q has one phrasing, so reuse is never exercised", name)

	probe, err := OpenBothRoutesProbe(ctx, cfg, c, in)
	require.NoError(t, err)
	defer probe.Close()
	probeTerm, probeFused := probe.Corpora()

	// The first question on a clean probe IS a fresh build's answer — nothing has been asked
	// of it yet — so it doubles as the other half of the fixture verification below.
	first, err := probe.Pairs(ctx, fam[0], probeLimit)
	require.NoError(t, err)
	require.NotEmpty(t, first)

	// And this one is the reused answer: a second question of a corpus that has already been
	// asked one.
	reused, err := probe.Pairs(ctx, fam[1], probeLimit)
	require.NoError(t, err)

	// FIXTURE VERIFICATION, before the comparison it guards. If the two phrasings answer
	// identically then the equality asserted below holds whatever the probe does with its
	// first answer, and this test observes nothing.
	require.NotEqualf(t, fmt.Sprint(first), fmt.Sprint(reused),
		"phrasings 0 and 1 of %q produce the same paired table, so a probe that answered every "+
			"question with its first answer would pass the check below. This test needs a family "+
			"whose members rank differently; the term route alone does not supply one.", name)

	// The same phrasing through its own build, exactly as every phrasing used to get.
	fresh, freshTerm, freshFused, err := CheckSubjectsReachOnBothRoutes(ctx, cfg, c, in, fam[1], probeLimit)
	require.NoError(t, err)
	require.Equalf(t, probeTerm.Hash, freshTerm.Hash, "the reused term corpus and the fresh one differ")
	require.Equalf(t, probeFused.Hash, freshFused.Hash, "the reused fused corpus and the fresh one differ")

	require.Equalf(t, fresh, reused,
		"phrasing 1 of %q answered differently on a reused corpus than on a freshly built one: "+
			"the probe is carrying something from an earlier question, and every phrasing after "+
			"the first in the two sweeping checks is then reading a table that was not measured "+
			"for it.\n  fresh:  %v\n  reused: %v", name, fresh, reused)
	t.Logf("%q: two phrasings that rank differently, and the second answers the same on a reused "+
		"corpus as on a fresh build", name)
}

// TestTheReachCheckSeesAnInertSubject is the reach check's own fixture verification.
//
// A check that reports SERVED about everything is indistinguishable, in a green log, from
// a check that is not looking. So a question that does not retrieve a served subject is
// asked of a real case, over the corpus the case builds, and the verdict is required to be
// INERT.
func TestTheReachCheckSeesAnInertSubject(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheReachCheckSeesAnInertSubject")()
	ctx := context.Background()
	c := Cases["generated-multifact"]

	served, _, err := CheckSubjectsReach(ctx, reachConfig(), c, StandInOf(&ServedReader{}), c.Question(), probeLimit)
	require.NoError(t, err)
	require.NotEmpty(t, served)
	for _, f := range served {
		t.Log(f.String())
		require.False(t, f.Inert(), "the case's own question serves every subject it declares")
	}

	// The same corpus, the same elements, a question about something else entirely.
	const elsewhere = "What is the escalation path when the overnight batch fails twice in a row?"
	inert, _, err := CheckSubjectsReach(ctx, reachConfig(), c, StandInOf(&ServedReader{}), elsewhere, probeLimit)
	require.NoError(t, err)
	require.NotEmpty(t, inert)
	for _, f := range inert {
		t.Log(f.String())
		require.Truef(t, f.Inert(),
			"the check did not see an inert subject: %s is at rank %d of %d and the answerer was "+
				"served %v", f.Subject, f.Rank, f.Retrieved, f.Served)
	}
}

// --- the same table on the route production takes -----------------------------------

// TestEverySubjectReachesTheAnswererOnBothRoutes measures the reach table on the TERM
// derivation and on the FUSED one and reports the two side by side.
//
// TestEverySubjectReachesTheAnswerer above is the gate, and it stays on the term route:
// it is what the ordinary suite can run with no backend at all, and it is the table
// `92f8fb1` recorded. This is the measurement `92f8fb1` §6.1 said was missing — that
// table came from `Q.ToClex` alone, because no embedder was configured where it ran, and
// production takes `Q.ToCvec`, where both halves rank and RRF fuses them.
//
// # What it asserts, and what it deliberately does not
//
// It asserts the two things that are about the CHECK:
//
//   - the fused route actually ran — every fused row carries scored hits, so a silent
//     degrade back to the term derivation cannot pass as a second measurement;
//   - the two routes ranked the same documents — the corpus is rebuilt per route and two
//     tables over two corpora are not a comparison.
//
// It asserts NOTHING about where the stand-in embedder puts a subject. HashEmbedder's
// cosine tracks token overlap, not meaning (hashembedder.go), and `6c9688e` §2.5 measured
// what that costs: `mmlu-recall`'s needle fell to rank 12 on the fused route with nothing
// competing for it. A disagreement between the tables is a FINDING to be read — the
// fixture, the fused path, or the stand-in's geometry — and this reports it rather than
// deciding it.
func TestEverySubjectReachesTheAnswererOnBothRoutes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEverySubjectReachesTheAnswererOnBothRoutes")()
	ctx := context.Background()
	cfg := reachConfig()
	in := StandInOf(&ServedReader{})

	held, err := LoadRegressions(".")
	require.NoError(t, err)
	t.Logf("window: search limit %d, served places %d (librarian.AutoReadPlaces)",
		probeLimit, librarian.AutoReadPlaces())
	t.Logf("embedder: %s — a stand-in, whose cosine is token overlap and not meaning; "+
		"no model contacted, no endpoint, no credential", HashEmbedderModel)

	var moved, heldOut []string
	rows, fusedRows := 0, 0
	for _, name := range CaseNames() {
		c := Cases[name]
		if c.Tier() == downloadedTier {
			heldOut = append(heldOut, name)
			continue
		}
		if r, ok := c.(Retired); ok && r.Retired() != "" {
			heldOut = append(heldOut, name+" (retired: "+r.Retired()+")")
			continue
		}
		t.Run(name, func(t *testing.T) {
			fam := append(QuestionFamily(c), RegressionQuestions(held, name)...)

			// Asked of the RUBRIC before anything is built — item AV, 2026-09-03. A case
			// whose rubric declares no subject element produced no pairs and returned, having
			// built two corpora and a vector index to find that out.
			subjects, sErr := SubjectElementNames(c)
			require.NoError(t, sErr)
			if len(subjects) == 0 {
				return
			}

			// TWO builds for the whole family — item AV, 2026-09-03. One corpus per ROUTE,
			// as before, because the agreement between the two is what the comparison rests
			// on; but one per route rather than one per route per phrasing.
			probe, err := OpenBothRoutesProbe(ctx, cfg, c, in)
			require.NoError(t, err)
			defer probe.Close()
			termCorpus, fusedCorpus := probe.Corpora()

			for _, q := range fam {
				pairs, pErr := probe.Pairs(ctx, q, probeLimit)
				require.NoError(t, pErr)
				// The exact negation of the `if len(pairs) == 0 { return }` this replaced:
				// the rubric has said there are subject elements, so an empty paired table
				// is a disagreement rather than a case to skip.
				require.NotEmptyf(t, pairs,
					"case %q declares %d subject element(s) and the paired table is empty",
					name, len(subjects))
				require.Equalf(t, termCorpus.Hash, fusedCorpus.Hash,
					"the two routes ranked different corpora (%d vs %d documents): a side-by-side "+
						"table over two corpora is not a comparison",
					termCorpus.Docs, fusedCorpus.Docs)
				t.Logf("corpus: %d documents, %s", termCorpus.Docs, termCorpus.Hash)
				t.Logf("[%s] term served  %v", shortQ(q), pairs[0].Term.Served)
				t.Logf("[%s] fused served %v", shortQ(q), pairs[0].Fused.Served)
				for _, p := range pairs {
					t.Log(p.String())
					rows++
					require.Positivef(t, p.Fused.Scored,
						"the fused route carried no scored hit for %q of %q: not one of the %d "+
							"retrieved rows had a stored vector, so the door degraded to the term "+
							"derivation and this table is the term table twice",
						p.Fused.Element, p.Fused.Case, p.Fused.Retrieved)
					fusedRows++
					if p.Moved() {
						moved = append(moved, fmt.Sprintf("%s %s [%s]: term %s / fused %s",
							p.Term.Case, p.Term.Element, shortQ(q),
							reachCell(p.Term), reachCell(p.Fused)))
					}
				}
			}
		})
	}

	sort.Strings(heldOut)
	sort.Strings(moved)
	t.Logf("NOT CHECKED HERE (%d): %s", len(heldOut), strings.Join(heldOut, ", "))
	t.Logf("%d element rows, %d of them on a fused route that ran", rows, fusedRows)
	t.Logf("SUBJECTS THAT MOVED BETWEEN THE ROUTES (%d):", len(moved))
	for _, m := range moved {
		t.Logf("  %s", m)
	}
	require.NotEmpty(t, heldOut, "nothing is held out: either the downloaded tier emptied or Retired went unread")
}

// TestTheBothRouteCheckSeesASubjectMove is the comparison's own fixture verification, and
// it is the analogue of TestTheReachCheckSeesAnInertSubject one rule up.
//
// A side-by-side table whose two columns are always identical is indistinguishable, in a
// green log, from a table whose second column is not being measured — which is exactly the
// failure `92f8fb1` shipped. So a question is asked for which the two routes are required
// to DISAGREE about at least one subject, over a real case and the corpus it builds.
func TestTheBothRouteCheckSeesASubjectMove(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBothRouteCheckSeesASubjectMove")()
	ctx := context.Background()
	c := Cases["generated-compound"]

	// A question the case is not about, chosen the way TestTheReachCheckSeesAnInertSubject
	// chooses its own: it retrieves the case's subjects on both routes and the two halves
	// disagree about which of them belong in the three read places. Measured 2026-08-27 —
	// `status/migration-phase2.md` is rank 2 on the term route and rank 4 on the fused one,
	// `status/auth-review.md` rank 3 and rank 6 — so two subjects cross the window.
	const q = "status of the migration rebuild and review work"
	pairs, termCorpus, fusedCorpus, err := CheckSubjectsReachOnBothRoutes(ctx, reachConfig(), c, StandInOf(&ServedReader{}), q, probeLimit)
	require.NoError(t, err)
	require.NotEmpty(t, pairs)
	require.Equal(t, termCorpus.Hash, fusedCorpus.Hash)

	movedAny := false
	for _, p := range pairs {
		t.Log(p.String())
		require.Positive(t, p.Fused.Scored, "the fused route did not run")
		require.Equal(t, RouteTerm, p.Term.Route)
		require.Equal(t, RouteFused, p.Fused.Route)
		require.Zero(t, p.Term.Scored, "the term route carried a cosine: it was not the term route")
		if p.Moved() {
			movedAny = true
		}
	}
	require.Truef(t, movedAny,
		"the two routes agreed about every subject under %q: either the fused route is not "+
			"being measured, or this fixture no longer separates the halves and needs a "+
			"question that does", q)
}
