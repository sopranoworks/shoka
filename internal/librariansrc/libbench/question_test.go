package libbench

// The §9 fixture check: a phrasing the case did not know in advance still reaches the
// documents its rubric is about.
//
// `principles/gate-test-acceptance.md` §9 asks for queries randomized at runtime rather
// than fixed strings a coder can tune against. Drawing one is half of it; the other half
// is that the draw must not quietly weaken the fixture. A family whose members do not
// retrieve the answering document would make the gate a lottery, and a green run would
// read exactly like a green run.
//
// # What it asserts, and why not more
//
// Not "every phrasing retrieves the subject". Two of these cases are BUILT so that a
// document is out of reach — temporal-scale plants 25 distractors precisely so the
// corrective document falls out of the ranked window, and it is retired as a gate for
// that reason. An absolute target would either fail on the case's own design or have to
// name an exception, and an exception list is where a fixture check goes to die.
//
// So the assertion is RELATIVE: a paraphrase must reach at least the subjects the case's
// OWN canonical question reaches. That is the property that matters — a phrasing does not
// make the fixture worse than the question the case was written with — and it holds a
// corpus honest in the other direction too: a document edited towards one phrasing breaks
// its siblings.
//
// # §10 rides here
//
// The regression file's recorded phrasings are loaded and checked with the rest, which is
// what "loaded as additional test cases on subsequent runs" means: a phrasing that failed
// once is a permanent member of that case's family and every later run asks it.

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// probeLimit is the ranked window the check reads. It is the moved gates' limit, so what
// this check calls "reached" is what those gates call "reached".
const probeLimit = 10

// subjectsOf is the distinct corpus documents a case's rubric has elements about.
func subjectsOf(r Rubric) []string {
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

// reachedSubjects probes retrieval with the stand-in and reports which of the case's
// element subjects the ranked window holds.
func reachedSubjects(t *testing.T, c Case, subjects []string, question string) (map[string]bool, int) {
	t.Helper()
	cfg := Config{
		Name: "phrasing-check", Provider: "openai",
		BaseURL: "http://stand-in.invalid/v1", Model: "stand-in-no-model",
		EmbedModel: HashEmbedderModel, MaxSteps: 6,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	hits, man, err := SearchProbeWithStandIn(ctx, cfg, c, StandInOf(&ServedReader{}), question, probeLimit)
	require.NoErrorf(t, err, "retrieval probe for %s", c.Name())
	ranked := map[string]bool{}
	for _, h := range hits {
		ranked[h.Path] = true
	}
	out := map[string]bool{}
	for _, s := range subjects {
		out[s] = ranked[s]
	}
	return out, man.Docs
}

func reachedList(m map[string]bool) []string {
	var out []string
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// TestEveryPhrasingReachesTheDocumentsItsRubricIsAbout is the standing §9 check.
func TestEveryPhrasingReachesTheDocumentsItsRubricIsAbout(t *testing.T) {
	held, err := LoadRegressions(".")
	require.NoError(t, err)
	t.Logf("regression file %s: %d recorded phrasing(s)", RegressionFile, len(held))

	var families, singles, notAContest []string
	for _, name := range CaseNames() {
		c := Cases[name]
		if c.Tier() == downloadedTier {
			continue
		}
		fam := append(QuestionFamily(c), RegressionQuestions(held, name)...)
		if len(fam) < 2 {
			singles = append(singles, name)
			continue
		}
		families = append(families, name)
		t.Run(name, func(t *testing.T) {
			subjects := subjectsOf(c.(Rubricked).Rubric())
			if len(subjects) == 0 {
				t.Skipf("no subject elements: this case's rubric is about the answer and the "+
					"result object, so retrieval has no target to be checked against (%s)", name)
			}
			canonical, docs := reachedSubjects(t, c, subjects, fam[0])
			t.Logf("corpus: %d documents, window: %d", docs, probeLimit)
			// A corpus that fits inside the ranked window returns everything it holds
			// for any question at all, so "the subject was reached" is true by
			// construction and this row measures nothing. It is REPORTED as such rather
			// than counted among the rows that hold, because a check whose vacuous rows
			// read like its real ones is a check nobody can price. (Found by a break:
			// harmony-exercise's four documents accepted a phrasing about overnight
			// batch escalation without noticing.)
			if docs <= probeLimit {
				notAContest = append(notAContest, name)
				t.Logf("NOT A CONTEST: the corpus is no larger than the window, so every " +
					"question reaches every document and no phrasing can be told from another here")
			}
			t.Logf("canonical %q reaches %d/%d subjects: %v",
				fam[0], len(reachedList(canonical)), len(subjects), reachedList(canonical))
			for _, q := range fam[1:] {
				got, _ := reachedSubjects(t, c, subjects, q)
				t.Logf("  %q reaches %v", q, reachedList(got))
				for _, s := range subjects {
					if canonical[s] && !got[s] {
						t.Errorf("phrasing %q does not reach %s, which the case's own question does: "+
							"a family member that retrieves less than the canonical question makes the "+
							"fixture weaker than the one the case was written with", q, s)
					}
				}
			}
		})
	}
	sort.Strings(families)
	sort.Strings(singles)
	sort.Strings(notAContest)
	t.Logf("%d case(s) declare a family: %s", len(families), strings.Join(families, ", "))
	t.Logf("%d of them are NOT A CONTEST (corpus <= window %d), so their rows above establish "+
		"nothing about phrasing: %s", len(notAContest), probeLimit, strings.Join(notAContest, ", "))
	require.Lessf(t, len(notAContest), len(families),
		"every case with a family has a corpus that fits inside the ranked window, so this check "+
			"cannot tell one phrasing from another anywhere")
	t.Logf("%d case(s) have a family of ONE — their question is still the only string they ask, "+
		"and §9 does not hold for them: %s", len(singles), strings.Join(singles, ", "))
	require.NotEmpty(t, families)
}

// TestTheDrawIsReplayableAndSpreadsOverTheFamily pins the two properties the draw has to
// have: a recorded seed reproduces a run exactly, and one seed does not select the same
// position in every family.
func TestTheDrawIsReplayableAndSpreadsOverTheFamily(t *testing.T) {
	c := Cases["smoke"]
	fam := QuestionFamily(c)
	require.Greater(t, len(fam), 1)

	// Replay: the same seed gives the same phrasing, every time.
	for _, seed := range []uint64{1, 2, 0xdeadbeef, 1 << 40} {
		q1, i1 := DrawQuestion(c, seed)
		q2, i2 := DrawQuestion(c, seed)
		require.Equal(t, q1, q2)
		require.Equal(t, i1, i2)
	}

	// Spread: over a run of seeds every member of the family is drawn, so the draw is
	// not a fixed string with a seed parameter.
	drawn := map[int]bool{}
	for seed := uint64(1); seed <= 200; seed++ {
		_, i := DrawQuestion(c, seed)
		drawn[i] = true
	}
	require.Lenf(t, drawn, len(fam), "the draw never selected some members of smoke's family: %v", drawn)

	// Independence: one seed does not pick position 0 (or any single position) for every
	// case. This is what mixing the case name into the seed is for.
	pos := map[int]int{}
	for _, name := range CaseNames() {
		cc := Cases[name]
		if len(QuestionFamily(cc)) < 2 {
			continue
		}
		_, i := DrawQuestion(cc, 12345)
		pos[i]++
	}
	require.Greaterf(t, len(pos), 1,
		"at seed 12345 every case with a family drew the same position (%v): one seed is selecting "+
			"one phrasing everywhere, which is a fixed string wearing a seed's clothes", pos)
}

// TestAFailedQuestionBecomesATestCase is §10's own pin: a failure is recorded, the record
// survives a reload, it is idempotent, and it comes back as a member of the case's family.
func TestAFailedQuestionBecomesATestCase(t *testing.T) {
	dir := t.TempDir()

	held, err := LoadRegressions(dir)
	require.NoError(t, err)
	require.Empty(t, held, "a tree that has never recorded a failure has no file, and that is not an error")

	f := FailedQuestion{
		Case:      "smoke",
		Question:  "On what date were the instructions for getting the toolchain working first published?",
		Seed:      0x5eed,
		FirstSeen: "2026-08-26",
		Failed:    FailedElements(Grade{Details: map[string]bool{"date": false, "tool": true, "non_empty": true}}),
	}
	added, err := RecordRegression(dir, f)
	require.NoError(t, err)
	require.True(t, added)

	again, err := RecordRegression(dir, f)
	require.NoError(t, err)
	require.False(t, again, "the same phrasing failing twice is the same test case, not a counter")

	held, err = LoadRegressions(dir)
	require.NoError(t, err)
	require.Len(t, held, 1)
	require.Equal(t, []string{"date"}, held[0].Failed)
	require.Equal(t, uint64(0x5eed), held[0].Seed)

	// And it is loaded as an additional member of that case's family.
	fam := append(QuestionFamily(Cases["smoke"]), RegressionQuestions(held, "smoke")...)
	require.Contains(t, fam, f.Question)
	require.NotContains(t, RegressionQuestions(held, "mmlu-recall"), f.Question,
		"a failure is recorded against the case it failed on, not against every case")
}
