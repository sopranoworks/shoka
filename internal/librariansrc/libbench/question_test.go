package libbench

// §9's draw and §10's regression file. The fixture check that used to live here — "a
// phrasing the case did not know in advance still reaches the documents its rubric is
// about" — MOVED to elementcheck.go on 2026-08-26 and merged with the subject-reach check,
// because the two were one measurement asked twice: both run a phrasing of the case's
// question through retrieval and ask where the rubric's element subjects land. What
// differed was only the window (retrieved vs served) and the rule (relative vs absolute),
// and a fixture measured two ways in two files is two things to keep true. (elementcheck.go
// went with the rubric on 2026-10-24; the subject-reach check that survives is
// reach_probe.go's.)
//
import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestTheDrawIsReplayableAndSpreadsOverTheFamily pins the two properties the draw has to
// have: a recorded seed reproduces a run exactly, and one seed does not select the same
// position in every family.
func TestTheDrawIsReplayableAndSpreadsOverTheFamily(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDrawIsReplayableAndSpreadsOverTheFamily")()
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
	defer testspan.Open(t, testspan.Assert, "TestAFailedQuestionBecomesATestCase")()
	dir := t.TempDir()

	held, err := LoadRegressions(dir)
	require.NoError(t, err)
	require.Empty(t, held, "a tree that has never recorded a failure has no file, and that is not an error")

	f := FailedQuestion{
		Case:      "smoke",
		Question:  "On what date were the instructions for getting the toolchain working first published?",
		Seed:      0x5eed,
		FirstSeen: "2026-08-26",
		Missed:    []string{"changelog/2026-07-03-fuigo-install.md"},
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
	require.Equal(t, []string{"changelog/2026-07-03-fuigo-install.md"}, held[0].Missed)
	require.Equal(t, uint64(0x5eed), held[0].Seed)

	// And it is loaded as an additional member of that case's family.
	fam := append(QuestionFamily(Cases["smoke"]), RegressionQuestions(held, "smoke")...)
	require.Contains(t, fam, f.Question)
	require.NotContains(t, RegressionQuestions(held, "mmlu-recall"), f.Question,
		"a failure is recorded against the case it failed on, not against every case")
}
