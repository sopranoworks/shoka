package libbench

// The generator must not be able to CLAIM the redundancy condition it did not plant
// (2026-08-11 directive "plant correct redundancy").
//
// The stakes are the same as for supersession and the argument is §3 of the directive: a
// sweep of clean results is what a working pipeline produces AND what a generator that
// failed to plant the condition produces. Only these checks separate them, and only they can
// run without a model.

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// redTestSpec covers all six cells with three subjects each, plus controls.
func redTestSpec() Spec {
	s := DefaultSpec()
	s.Seed = 0xEDBEEF
	s.Documents = 400
	s.Questions = 36
	s.NotFoundFraction = 0
	s.SupersededFraction = 0 // one structure at a time; see plantRedundancy
	s.RedundancyFraction = 0.5
	s.RedundancyDuplication = []string{RedDupSingle, RedDupDuplicated}
	s.RedundancyCompleteness = []string{RedWhole, RedSplit}
	s.RedundancyProximity = []string{RedNear, RedFar}
	s.RedundancyDuplicates = 4
	return s
}

func redQuestions(c *GenCorpus) (factorial, controls []GenQuestion) {
	for _, q := range c.Questions {
		if !q.Answerable {
			continue
		}
		if q.RedCell != "" {
			factorial = append(factorial, q)
		} else {
			controls = append(controls, q)
		}
	}
	return
}

// TestGenRed_SixCellsNotEight pins the derivation in report §2.4: proximity does not apply
// to `whole`, so the factorial has six cells, and generating eight would report two pairs of
// indistinguishable cells as if they were different conditions.
func TestGenRed_SixCellsNotEight(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_SixCellsNotEight")()
	c, err := Generate(redTestSpec())
	require.NoError(t, err)

	fact, controls := redQuestions(c)
	require.NotEmpty(t, fact)
	require.NotEmpty(t, controls)

	cells := map[string]int{}
	for _, q := range fact {
		cells[q.RedCell]++
	}
	assert.Len(t, cells, 6, "six cells, not eight: %v", cells)
	for _, want := range []string{
		"single/whole", "duplicated/whole",
		"single/split/near", "single/split/far",
		"duplicated/split/near", "duplicated/split/far",
	} {
		assert.Positivef(t, cells[want], "cell %s drew nothing (%v)", want, cells)
	}
	for name := range cells {
		assert.NotContains(t, name, "whole/near", "proximity must not appear on a whole cell")
		assert.NotContains(t, name, "whole/far", "proximity must not appear on a whole cell")
	}
}

// TestGenRed_DuplicatesAreParaphrasesNotCopies is the property that separates this condition
// from a string-deduplication test: several CORRECT documents saying the same thing in
// DIFFERENT words.
func TestGenRed_DuplicatesAreParaphrasesNotCopies(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_DuplicatesAreParaphrasesNotCopies")()
	spec := redTestSpec()
	c, err := Generate(spec)
	require.NoError(t, err)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	fact, _ := redQuestions(c)
	dup := 0
	for _, q := range fact {
		if q.RedDuplication != RedDupDuplicated {
			assert.Lenf(t, q.DuplicatePaths, 1, "%s is %s", q.ID, q.RedDuplication)
			continue
		}
		dup++
		require.Lenf(t, q.DuplicatePaths, spec.RedundancyDuplicates, "%s group size", q.ID)

		var stmts []string
		for _, p := range q.DuplicatePaths {
			d, ok := byPath[p]
			require.Truef(t, ok, "%s: %s not in corpus", q.ID, p)
			assert.Containsf(t, d.Text(), q.GroupValue, "%s: %s does not assert the fact", q.ID, p)
			for _, line := range d.Lines {
				if strings.Contains(line, q.GroupValue) {
					stmts = append(stmts, line)
					break
				}
			}
		}
		require.Len(t, stmts, len(q.DuplicatePaths))
		for a := 0; a < len(stmts); a++ {
			for b := a + 1; b < len(stmts); b++ {
				assert.NotEqualf(t, stmts[a], stmts[b], "%s: identical statements", q.ID)
				assert.LessOrEqualf(t, redJaccard(stmts[a], stmts[b]), redMaxJaccard,
					"%s: near-copies\n  %s\n  %s", q.ID, stmts[a], stmts[b])
			}
		}
	}
	assert.Positive(t, dup)
}

// TestGenRed_SplitMeansNoSingleDocumentAnswers is the condition's core. If one document
// carries both facts, a single seat answers and the seat budget never binds — the whole
// experiment would be measuring nothing.
func TestGenRed_SplitMeansNoSingleDocumentAnswers(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_SplitMeansNoSingleDocumentAnswers")()
	c, err := Generate(redTestSpec())
	require.NoError(t, err)

	fact, _ := redQuestions(c)
	split, whole := 0, 0
	for _, q := range fact {
		require.Lenf(t, q.MustContain, 2, "%s: every factorial question asks for two facts", q.ID)
		assert.NotEqualf(t, q.GroupValue, q.ComplementValue, "%s: the two facts must differ", q.ID)

		switch q.RedCompleteness {
		case RedSplit:
			split++
			require.NotEmptyf(t, q.ComplementPath, "%s: split with no complement", q.ID)
			for _, d := range c.Docs {
				text := d.Text()
				if strings.Contains(text, q.GroupValue) && strings.Contains(text, q.ComplementValue) {
					t.Fatalf("%s is split but %s carries both facts", q.ID, d.Path)
				}
			}
		case RedWhole:
			whole++
			assert.Emptyf(t, q.ComplementPath, "%s: whole must have no complement", q.ID)
			both := false
			for _, p := range q.DuplicatePaths {
				text := ""
				for _, d := range c.Docs {
					if d.Path == p {
						text = d.Text()
					}
				}
				if strings.Contains(text, q.GroupValue) && strings.Contains(text, q.ComplementValue) {
					both = true
				}
			}
			assert.Truef(t, both, "%s is whole but no document carries both facts", q.ID)
		}
	}
	assert.Positive(t, split)
	assert.Positive(t, whole)
}

// TestGenRed_ProximityIsAWordingProperty — the directive forbids setting proximity by rank.
// What the generator controls is whether the complement carries the question's own words;
// where that lands is measured, not set. So the check here is on the WORDING.
func TestGenRed_ProximityIsAWordingProperty(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_ProximityIsAWordingProperty")()
	c, err := Generate(redTestSpec())
	require.NoError(t, err)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	near, far := 0, 0
	fact, _ := redQuestions(c)
	for _, q := range fact {
		if q.RedCompleteness != RedSplit {
			assert.Emptyf(t, q.RedProximity, "%s: proximity is undefined on a whole cell", q.ID)
			continue
		}
		comp := byPath[q.ComplementPath].Text()
		switch q.RedProximity {
		case RedNear:
			near++
			assert.Containsf(t, comp, "This record concerns the ", "%s: near complement withholds the mention", q.ID)
		case RedFar:
			far++
			assert.NotContainsf(t, comp, "This record concerns the ", "%s: far complement carries the mention", q.ID)
		default:
			t.Fatalf("%s: unrecognised proximity %q", q.ID, q.RedProximity)
		}
		// Either way it must carry its fact, or proximity is varying whether the document
		// is useful rather than how findable it is.
		assert.Containsf(t, comp, q.ComplementValue, "%s: complement lost its fact", q.ID)
	}
	assert.Positive(t, near)
	assert.Positive(t, far)
}

// TestGenRed_ControlsCarryNoStructure — the control rate is reported first and a cell
// difference smaller than it is not a finding, so the controls must genuinely lack the
// condition.
func TestGenRed_ControlsCarryNoStructure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_ControlsCarryNoStructure")()
	c, err := Generate(redTestSpec())
	require.NoError(t, err)
	_, controls := redQuestions(c)
	require.NotEmpty(t, controls)

	byTopic := map[int][]GenDocument{}
	for _, d := range c.Docs {
		byTopic[d.Topic] = append(byTopic[d.Topic], d)
	}
	for qi, q := range c.Questions {
		if !q.Answerable || q.RedCell != "" {
			continue
		}
		assert.Emptyf(t, q.DuplicatePaths, "%s is a control", q.ID)
		assert.Emptyf(t, q.ComplementPath, "%s is a control", q.ID)
		assert.Lenf(t, q.MustContain, 1, "%s is a control and asks for one fact", q.ID)
		for _, d := range byTopic[qi] {
			assert.NotEqualf(t, "red-duplicate", d.Kind, "%s: control topic has a group document", q.ID)
			assert.NotEqualf(t, "red-complement", d.Kind, "%s: control topic has a complement", q.ID)
		}
	}
}

// TestGenRed_ASpecWithoutTheAxesIsUnchanged — the factorial is additive, and this is
// stronger than it looks: the previous directive's recorded seeds must still rebuild
// byte-identically, which they only do if no qualifier is minted from the shared word table
// when the factorial is off.
func TestGenRed_ASpecWithoutTheAxesIsUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_ASpecWithoutTheAxesIsUnchanged")()
	spec := DefaultSpec()
	spec.Seed = 0x51EED01
	spec.Documents = 400
	spec.Questions = 48
	spec.NotFoundFraction = 0
	spec.SupersededFraction = 0.5
	spec.SupersededDateRelations = []string{SupDateEarlier, SupDateSameDay}
	spec.SupersededRetractions = []bool{false, true}
	spec.SupersededBalances = []string{SupBalanceEqual, SupBalanceSkewed}
	spec.SupersededRestateEach = 1
	spec.SupersededSkewFactor = 4
	require.Zero(t, spec.RedundancyFraction, "DefaultSpec must not opt into the factorial")

	c, err := Generate(spec)
	require.NoError(t, err)
	// A fixed seed with the factorial OFF pins one exact corpus, so turning the
	// factorial on for OTHER specs can never silently move this one. The value is
	// MEASURED, not chosen, and it has moved once, deliberately: it was
	// "c2b18673a11bccec" from commit 80a8b24 until the 2026-08-23 "constants against
	// another corpus" directive replaced the capped 400-word vocabulary with the scaled
	// Heaps/Zipf one (genvocab.go), which changes every generated corpus by design. The
	// 2026-08-11 sweep's exact corpus remains reachable as the land sup-51eed01, whose
	// loader verifies its content hash and never regenerates.
	assert.Equal(t, "3e3564f3385e3690", c.Fingerprint(),
		"the redundancy factorial being off must pin this corpus exactly")
	for _, q := range c.Questions {
		assert.Empty(t, q.RedCell)
		assert.Empty(t, q.DuplicatePaths)
		assert.Empty(t, q.ComplementPath)
	}
	for _, d := range c.Docs {
		assert.NotEqual(t, "red-duplicate", d.Kind)
		assert.NotEqual(t, "red-complement", d.Kind)
	}
}

// TestGenRed_ARejectedSpecIsRejectedEarly — a `duplicated` level with one document is
// `single` under another name and would be reported as a measured difference of zero.
func TestGenRed_ARejectedSpecIsRejectedEarly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_ARejectedSpecIsRejectedEarly")()
	spec := redTestSpec()
	spec.RedundancyDuplicates = 1
	_, err := Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "RedundancyDuplicates")

	spec = redTestSpec()
	spec.RedundancyDuplicates = len(redFrames) + 1
	_, err = Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "distinct wordings")

	spec = redTestSpec()
	spec.RedundancyCompleteness = []string{"partial"}
	_, err = Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "RedundancyCompleteness")
}

// TestGenRed_TheSameSeedRebuildsTheSameCorpus — every number is keyed to a seed.
func TestGenRed_TheSameSeedRebuildsTheSameCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_TheSameSeedRebuildsTheSameCorpus")()
	a, err := Generate(redTestSpec())
	require.NoError(t, err)
	b, err := Generate(redTestSpec())
	require.NoError(t, err)
	require.Equal(t, a.Fingerprint(), b.Fingerprint())
	for i := range a.Questions {
		assert.Equal(t, a.Questions[i].RedCell, b.Questions[i].RedCell)
		assert.Equal(t, a.Questions[i].DuplicatePaths, b.Questions[i].DuplicatePaths)
		assert.Equal(t, a.Questions[i].ComplementPath, b.Questions[i].ComplementPath)
	}
}

// redExtremeSpec is the 2026-08-12 extreme condition: one correct document copied far more
// times than there are seats, against the same shape with no duplication.
func redExtremeSpec() Spec {
	s := DefaultSpec()
	s.Seed = 0x0E7E12
	s.Documents = 400
	s.Questions = 32
	s.NotFoundFraction = 0
	s.SupersededFraction = 0
	s.RedundancyFraction = 0.5
	s.RedundancyDuplication = []string{RedDupSingle, RedDupIdentical}
	s.RedundancyCompleteness = []string{RedSplit}
	s.RedundancyProximity = []string{RedNear}
	s.RedundancyDuplicates = 4
	s.RedundancyIdenticalCopies = 12
	return s
}

// TestGenRed_IdenticalCopiesAreByteIdentical — the extreme condition is only extreme if the
// copies really are copies. Different filler sentences or different dates would make this the
// paraphrase condition under another name, and the run would answer a question nobody asked.
func TestGenRed_IdenticalCopiesAreByteIdentical(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_IdenticalCopiesAreByteIdentical")()
	spec := redExtremeSpec()
	c, err := Generate(spec)
	require.NoError(t, err)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	extreme := 0
	for _, q := range c.Questions {
		if q.RedDuplication != RedDupIdentical {
			continue
		}
		extreme++
		require.Lenf(t, q.DuplicatePaths, spec.RedundancyIdenticalCopies, "%s copy count", q.ID)
		assert.Greaterf(t, len(q.DuplicatePaths), redSeatCount,
			"%s: the group must be larger than the seat budget", q.ID)

		first := byPath[q.DuplicatePaths[0]]
		paths := map[string]bool{}
		for _, p := range q.DuplicatePaths {
			assert.Falsef(t, paths[p], "%s: %s listed twice", q.ID, p)
			paths[p] = true
			assert.Equalf(t, first.Text(), byPath[p].Text(),
				"%s: copy %s is not byte-identical to %s", q.ID, p, first.Path)
			assert.Truef(t, first.Time.Equal(byPath[p].Time), "%s: copy %s has a different time", q.ID, p)
		}
		assert.Lenf(t, paths, spec.RedundancyIdenticalCopies, "%s: the copies must have distinct paths", q.ID)

		// And the split must still hold across ALL of them: no copy may carry the second
		// fact, or a single seat answers and the budget never binds.
		for _, p := range q.DuplicatePaths {
			assert.NotContainsf(t, byPath[p].Text(), q.ComplementValue,
				"%s: copy %s carries the complement's fact", q.ID, p)
		}
	}
	assert.Positive(t, extreme, "the extreme cell must be drawn")
}

// TestGenRed_ExtremeSpecIsRejectedWhenNotExtreme — a copy count at or below the seat budget
// would generate a corpus and report a cell whose premise the corpus does not carry.
func TestGenRed_ExtremeSpecIsRejectedWhenNotExtreme(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_ExtremeSpecIsRejectedWhenNotExtreme")()
	spec := redExtremeSpec()
	spec.RedundancyIdenticalCopies = redSeatCount
	_, err := Generate(spec)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "RedundancyIdenticalCopies")
}

// --- the host axis and its two competitors (2026-08-12 directive "rank check") ---

// TestGenRed_ForeignHostIsForeign — the level must actually move the fact into another
// subject's document. A "foreign" host still titled and named after the subject would be the
// `own` level under a second name, and the cell comparison would be measuring nothing.
func TestGenRed_ForeignHostIsForeign(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_ForeignHostIsForeign")()
	s := redTestSpec()
	s.Seed = 0xF0BE19
	s.RedundancyDuplication = []string{RedDupSingle}
	s.RedundancyCompleteness = []string{RedSplit}
	s.RedundancyProximity = []string{RedFar}
	s.RedundancyHost = []string{RedHostOwn, RedHostForeign}
	c, err := Generate(s)
	require.NoError(t, err)

	fact, _ := redQuestions(c)
	require.NotEmpty(t, fact)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	seen := map[string]int{}
	for _, q := range fact {
		seen[q.RedHost]++
		comp, ok := byPath[q.ComplementPath]
		require.True(t, ok, "%s: complement %s must exist", q.ID, q.ComplementPath)
		subject := c.Lexicon.Topics[comp.Topic].Subject

		// Whatever the host, the FACT is there: that is what makes the two levels one
		// variable rather than two conditions.
		assert.Containsf(t, comp.Text(), q.ComplementValue, "%s: the complement must carry its value", q.ID)
		assert.Containsf(t, comp.Text(), q.RedQualifier, "%s: the complement must name the qualifier", q.ID)
		assert.Containsf(t, comp.Text(), subject, "%s: the complement must name the subject", q.ID)

		switch q.RedHost {
		case RedHostForeign:
			assert.NotContainsf(t, comp.Path, subject,
				"%s: a foreign host must not be named after the subject", q.ID)
			// EXACTLY ONE line may name the subject: the statement carrying the fact. The
			// title and the filler are drawn from the other subject's pool, so a second
			// mention would mean the document is still about ours.
			assert.Equalf(t, 1, linesNaming(comp, subject),
				"%s: a foreign host mentions the subject only where the fact is", q.ID)
		case RedHostOwn:
			assert.Containsf(t, comp.Path, subject,
				"%s: an own host is named after the subject, as it always was", q.ID)
			assert.Greaterf(t, linesNaming(comp, subject), 1,
				"%s: an own host is a document about the subject", q.ID)
		}
	}
	assert.Equal(t, 2, len(seen), "both host levels must appear: %v", seen)
}

// TestGenRed_DecoysCompeteWithoutAnswering — a decoy that carried the complement's value
// would be a second complement, and the cell would report one document where it has two.
func TestGenRed_DecoysCompeteWithoutAnswering(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_DecoysCompeteWithoutAnswering")()
	s := redTestSpec()
	s.Seed = 0xDEC0
	s.RedundancyDuplication = []string{RedDupSingle}
	s.RedundancyCompleteness = []string{RedSplit}
	s.RedundancyProximity = []string{RedFar}
	s.RedundancyComplementDecoys = 5
	c, err := Generate(s)
	require.NoError(t, err)

	fact, _ := redQuestions(c)
	require.NotEmpty(t, fact)
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}
	for _, q := range fact {
		require.Lenf(t, q.DecoyPaths, 5, "%s: the spec asked for five decoys", q.ID)
		for _, p := range q.DecoyPaths {
			d := byPath[p]
			assert.Equalf(t, "red-decoy", d.Kind, "%s: %s", q.ID, p)
			assert.NotContainsf(t, d.Text(), q.ComplementValue,
				"%s: decoy %s answers the question it was planted to compete with", q.ID, p)
			assert.Containsf(t, d.Text(), q.RedQualifier,
				"%s: decoy %s does not discuss the qualifier and so competes for nothing", q.ID, p)
		}
	}
}

// TestGenRed_FillerDilutesWithoutMovingTheFact — the dilution knob must grow the document
// around the statement and leave the statement alone.
func TestGenRed_FillerDilutesWithoutMovingTheFact(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRed_FillerDilutesWithoutMovingTheFact")()
	base := redTestSpec()
	base.Seed = 0xF111E5
	base.RedundancyDuplication = []string{RedDupSingle}
	base.RedundancyCompleteness = []string{RedSplit}
	base.RedundancyProximity = []string{RedFar}

	thin, err := Generate(base)
	require.NoError(t, err)
	fat := base
	fat.RedundancyComplementFiller = 40
	thick, err := Generate(fat)
	require.NoError(t, err)

	thinQ, _ := redQuestions(thin)
	thickQ, _ := redQuestions(thick)
	require.Equal(t, len(thinQ), len(thickQ))

	byPath := func(c *GenCorpus) map[string]GenDocument {
		m := map[string]GenDocument{}
		for _, d := range c.Docs {
			m[d.Path] = d
		}
		return m
	}
	tm, km := byPath(thin), byPath(thick)
	grew := 0
	for i := range thinQ {
		a, b := tm[thinQ[i].ComplementPath], km[thickQ[i].ComplementPath]
		require.NotEmpty(t, a.Lines)
		require.NotEmpty(t, b.Lines)
		assert.Containsf(t, b.Text(), thickQ[i].ComplementValue,
			"%s: dilution must not lose the fact", thickQ[i].ID)
		if len(b.Lines) > len(a.Lines) {
			grew++
		}
	}
	assert.Equal(t, len(thinQ), grew, "every diluted complement must be longer than its undiluted twin")
}

// linesNaming counts the document's lines that mention a word. It separates "the fact is
// here" from "the document is about this".
func linesNaming(d GenDocument, word string) int {
	n := 0
	for _, line := range d.Lines {
		if strings.Contains(line, word) {
			n++
		}
	}
	return n
}
