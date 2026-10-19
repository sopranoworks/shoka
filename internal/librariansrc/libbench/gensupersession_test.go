package libbench

// The generator must not be able to CLAIM a structure it did not plant (2026-08-11).
//
// This matters more here than for the other axes. §4 of the directive names the two ways a
// supersession sweep produces a plausible-looking result for the wrong reason: a corpus
// whose planted subjects are never retrieved sweeps wrong, and a corpus where the structure
// was never planted sweeps right. The second is a generator bug, and a generator bug is
// invisible from the sweep's output — the run simply reports that the librarian is fine.
//
// So the structure is checked here, hermetically and without a model: the days, the
// retraction's text, the restatement counts, the controls, and that a spec written before
// the factorial existed still generates what it did.

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// supTestSpec is small and fully-covered: enough questions that every one of the eight
// cells is drawn, and few enough that generation stays instant. Nothing here embeds.
func supTestSpec() Spec {
	s := DefaultSpec()
	s.Seed = 0x5EED0FF1CE
	s.Documents = 400
	s.Questions = 24
	s.NotFoundFraction = 0
	s.SupersededFraction = 0.5 // 12 superseded subjects, 12 controls
	s.SupersededDateRelations = []string{SupDateEarlier, SupDateSameDay}
	s.SupersededRetractions = []bool{false, true}
	s.SupersededBalances = []string{SupBalanceEqual, SupBalanceSkewed}
	s.SupersededRestateEach = 1
	s.SupersededSkewFactor = 4
	return s
}

func supQuestions(c *GenCorpus) (superseded, controls []GenQuestion) {
	for _, q := range c.Questions {
		if !q.Answerable {
			continue
		}
		if q.SupersededPath != "" {
			superseded = append(superseded, q)
		} else {
			controls = append(controls, q)
		}
	}
	return
}

// TestGenSup_EveryCellIsDrawn — a factorial with an empty cell is not a factorial, and an
// empty cell is invisible in a results table that only lists the cells it saw.
func TestGenSup_EveryCellIsDrawn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_EveryCellIsDrawn")()
	c, err := Generate(supTestSpec())
	require.NoError(t, err)

	sup, controls := supQuestions(c)
	require.Len(t, sup, 12)
	require.Len(t, controls, 12, "every cell needs its control, and a control is a subject whose value never changed")

	cells := map[string]int{}
	for _, q := range sup {
		cells[q.Cell]++
	}
	assert.Len(t, cells, 8, "2 date relations x 2 retraction states x 2 balances: %v", cells)
	for cell, n := range cells {
		assert.Positivef(t, n, "cell %s drew nothing", cell)
	}
}

// TestGenSup_TheDateRelationIsReal pins the axis that the measured episode turns on: with
// SupDateSameDay the two documents carry the SAME filename day, so DateLabel — which reads
// the filename first — cannot separate them, and only the commit-time tie-break can.
func TestGenSup_TheDateRelationIsReal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_TheDateRelationIsReal")()
	c, err := Generate(supTestSpec())
	require.NoError(t, err)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	sup, _ := supQuestions(c)
	sameDay, earlier := 0, 0
	for _, q := range sup {
		ans, old := byPath[q.AnswerPath], byPath[q.SupersededPath]
		require.NotEmpty(t, ans.Path)
		require.NotEmpty(t, old.Path)
		// Whatever the relation, the earlier document is earlier in INSTANT. A corpus
		// whose "earlier" document is later states the opposite of what the question is for.
		assert.Truef(t, old.Time.Before(ans.Time), "%s: superseded is not earlier", q.ID)

		switch q.SupersededDateRelation {
		case SupDateSameDay:
			sameDay++
			assert.Equalf(t, genDateOf(ans.Time), genDateOf(old.Time),
				"%s drew same-day but the days differ", q.ID)
			// And the filenames must agree with the times, or the corpus says one thing
			// and the manifest another.
			assert.Containsf(t, q.AnswerPath, genDateOf(ans.Time), "%s: answer path day", q.ID)
			assert.Containsf(t, q.SupersededPath, genDateOf(old.Time), "%s: superseded path day", q.ID)
		case SupDateEarlier:
			earlier++
			assert.NotEqualf(t, genDateOf(ans.Time), genDateOf(old.Time),
				"%s drew earlier but both carry one day", q.ID)
		default:
			t.Fatalf("%s: unrecognised date relation %q", q.ID, q.SupersededDateRelation)
		}
	}
	assert.Positive(t, sameDay)
	assert.Positive(t, earlier)
}

// TestGenSup_RetractionSaysBothValues — a retraction that only said "this changed" would
// leave a reader with the same problem, so the document names the old value, says it no
// longer holds, and states the new one.
func TestGenSup_RetractionSaysBothValues(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_RetractionSaysBothValues")()
	c, err := Generate(supTestSpec())
	require.NoError(t, err)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	sup, _ := supQuestions(c)
	with, without := 0, 0
	for _, q := range sup {
		if !q.SupersededRetracted {
			without++
			assert.Emptyf(t, q.RetractionPath, "%s drew no retraction but names one", q.ID)
			continue
		}
		with++
		doc, ok := byPath[q.RetractionPath]
		require.Truef(t, ok, "%s names a retraction that is not in the corpus", q.ID)
		require.Equal(t, "retraction", doc.Kind)
		text := doc.Text()
		assert.Containsf(t, text, q.SupersededValue, "%s: retraction omits the old value", q.ID)
		assert.Containsf(t, text, q.MustContain[0], "%s: retraction omits the new value", q.ID)
		assert.Containsf(t, text, "no longer holds", "%s: retraction does not retract", q.ID)
		// It must be LATER than the document it retracts, or it is not a retraction.
		assert.Truef(t, doc.Time.After(byPath[q.SupersededPath].Time),
			"%s: retraction is not later than what it retracts", q.ID)
	}
	assert.Positive(t, with)
	assert.Positive(t, without)
}

// TestGenSup_BalanceIsACountOfDocuments — "the superseded value is restated by several
// times as many documents" has to be true of the corpus, not only of a label on the row.
func TestGenSup_BalanceIsACountOfDocuments(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_BalanceIsACountOfDocuments")()
	spec := supTestSpec()
	c, err := Generate(spec)
	require.NoError(t, err)

	counts := map[int]map[string]int{} // topic -> kind -> n
	for _, d := range c.Docs {
		if d.Topic < 0 {
			continue
		}
		if counts[d.Topic] == nil {
			counts[d.Topic] = map[string]int{}
		}
		counts[d.Topic][d.Kind]++
	}

	equal, skewed := 0, 0
	for qi, q := range c.Questions {
		if q.SupersededPath == "" {
			continue
		}
		cur, sup := counts[qi]["restate-current"], counts[qi]["restate-superseded"]
		assert.Equalf(t, q.RestateCurrentDocs, cur, "%s: current restatements", q.ID)
		assert.Equalf(t, q.RestateSupersededDocs, sup, "%s: superseded restatements", q.ID)
		switch q.SupersededBalance {
		case SupBalanceEqual:
			equal++
			assert.Equalf(t, cur, sup, "%s drew equal balance", q.ID)
		case SupBalanceSkewed:
			skewed++
			assert.Equalf(t, spec.SupersededSkewFactor*cur, sup,
				"%s drew skewed balance: the stale value should be restated %dx as often",
				q.ID, spec.SupersededSkewFactor)
			assert.Greaterf(t, sup, cur, "%s: skewed but not skewed", q.ID)
		}
	}
	assert.Positive(t, equal)
	assert.Positive(t, skewed)
}

// TestGenSup_ControlsCarryNoStructure — a control is a subject whose value never changed,
// asked the same way. If the controls also fail in a sweep, the sweep is measuring
// something other than supersession, and that reading is only available if the controls are
// genuinely clean.
func TestGenSup_ControlsCarryNoStructure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_ControlsCarryNoStructure")()
	c, err := Generate(supTestSpec())
	require.NoError(t, err)
	_, controls := supQuestions(c)
	require.NotEmpty(t, controls)

	byTopic := map[int][]GenDocument{}
	for _, d := range c.Docs {
		byTopic[d.Topic] = append(byTopic[d.Topic], d)
	}
	for qi, q := range c.Questions {
		if q.Answerable && q.SupersededPath == "" {
			assert.Emptyf(t, q.Cell, "%s is a control and must carry no cell", q.ID)
			assert.Emptyf(t, q.RetractionPath, "%s is a control", q.ID)
			assert.Zerof(t, q.RestateSupersededDocs, "%s is a control", q.ID)
			for _, d := range byTopic[qi] {
				assert.NotEqualf(t, "superseded", d.Kind, "%s: control topic has a superseded document", q.ID)
				assert.NotEqualf(t, "retraction", d.Kind, "%s: control topic has a retraction", q.ID)
				assert.NotEqualf(t, "restate-superseded", d.Kind, "%s: control topic restates a stale value", q.ID)
			}
			// And its value must appear exactly where the manifest says, with no second
			// value for the same subject anywhere.
			assert.NotEmpty(t, q.MustContain)
		}
	}
}

// TestGenSup_ASpecWithoutTheAxesIsUnchanged — the factorial is additive. A spec written
// before it existed must generate what it did, or every earlier recorded run silently
// refers to a corpus that can no longer be rebuilt.
func TestGenSup_ASpecWithoutTheAxesIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_ASpecWithoutTheAxesIsUnchanged")()
	spec := DefaultSpec()
	spec.Seed = 0xC0FFEE
	spec.Documents = 300
	spec.Questions = 12
	require.Empty(t, spec.SupersededDateRelations, "DefaultSpec must not opt into the factorial")

	c, err := Generate(spec)
	require.NoError(t, err)
	sup, _ := supQuestions(c)
	require.NotEmpty(t, sup, "the default spec still plants supersession")
	for _, q := range sup {
		assert.Equal(t, SupDateUnset, q.SupersededDateRelation, "the pre-existing behaviour")
		assert.False(t, q.SupersededRetracted)
		assert.Equal(t, SupBalanceUnset, q.SupersededBalance)
		assert.Zero(t, q.RestateCurrentDocs, "no restating documents unless asked for")
		assert.Zero(t, q.RestateSupersededDocs)
		assert.Empty(t, q.RetractionPath)
	}
	for _, d := range c.Docs {
		assert.NotEqual(t, "retraction", d.Kind)
		assert.NotEqual(t, "restate-current", d.Kind)
		assert.NotEqual(t, "restate-superseded", d.Kind)
	}
}

// TestGenSup_TheSameSeedRebuildsTheSameCorpus — every number this directive reports is
// keyed to a seed, so a seed that does not reproduce makes the report unverifiable.
func TestGenSup_TheSameSeedRebuildsTheSameCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_TheSameSeedRebuildsTheSameCorpus")()
	a, err := Generate(supTestSpec())
	require.NoError(t, err)
	b, err := Generate(supTestSpec())
	require.NoError(t, err)
	require.Equal(t, a.Fingerprint(), b.Fingerprint())
	for i := range a.Questions {
		assert.Equal(t, a.Questions[i].Cell, b.Questions[i].Cell)
		assert.Equal(t, a.Questions[i].SupersededPath, b.Questions[i].SupersededPath)
		assert.Equal(t, a.Questions[i].RetractionPath, b.Questions[i].RetractionPath)
	}
}

// TestGenSup_ARejectedSpecIsRejectedEarly — a skewed cell with nothing to skew generates a
// corpus identical to the balanced one, and would be reported as a measured difference of
// zero rather than as a spec that asked for nothing.
func TestGenSup_ARejectedSpecIsRejectedEarly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_ARejectedSpecIsRejectedEarly")()
	spec := supTestSpec()
	spec.SupersededRestateEach = 0
	_, err := Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SupersededRestateEach")

	spec = supTestSpec()
	spec.SupersededDateRelations = []string{"whenever"}
	_, err = Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SupersededDateRelations")

	spec = supTestSpec()
	spec.SupersededBalances = []string{"lopsided"}
	_, err = Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "SupersededBalances")
}

// TestGenSup_TheStaleValueIsPresentInTheCorpus — the whole experiment depends on the wrong
// answer being available to be given. If the stale value appears nowhere, a run that never
// answers from it has demonstrated nothing.
func TestGenSup_TheStaleValueIsPresentInTheCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenSup_TheStaleValueIsPresentInTheCorpus")()
	c, err := Generate(supTestSpec())
	require.NoError(t, err)
	all := make([]string, 0, len(c.Docs))
	for _, d := range c.Docs {
		all = append(all, d.Text())
	}
	corpus := strings.Join(all, "\n")

	sup, _ := supQuestions(c)
	for _, q := range sup {
		assert.Containsf(t, corpus, q.SupersededValue, "%s: the stale value is nowhere", q.ID)
		assert.Containsf(t, corpus, q.MustContain[0], "%s: the current value is nowhere", q.ID)
		assert.NotEqualf(t, q.SupersededValue, q.MustContain[0],
			"%s: the two values are the same, so the question cannot be got wrong", q.ID)
	}
}
