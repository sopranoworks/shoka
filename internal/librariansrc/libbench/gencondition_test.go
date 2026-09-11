package libbench

// One corpus, every condition (2026-08-09) — §2.1 and §2.3 of the directive.
//
// The claim under test is not "the generator varies things". It is the stronger and
// checkable one: ONE corpus carries every condition, each in enough documents to measure
// against, and the counts are a property of the SPEC rather than of the seed. That second
// half is what balanced assignment bought — with independent per-document draws the counts
// were binomial, and a layout combination could come out empty by luck at the sizes the
// gate can afford.
//
// These are hermetic and generate the real 1000-document default, because a scaled-down
// corpus would demonstrate scaled-down counts and the counts are the point. Generation is
// well under a second; it is the EMBEDDING of a corpus that costs, and nothing here embeds.

import (
	"strconv"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// §2.1 — one corpus contains every condition, with the counts §1.3 asks for.
func TestGen_OneCorpusCarriesEveryCondition(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_OneCorpusCarriesEveryCondition")()
	spec := DefaultSpec()
	// A fixed seed, for one assertion only: the MINIMUM count over the 24 layout
	// combinations. Every other count here is exact by construction and seed-independent —
	// TestGen_ConditionCountsDoNotDependOnTheSeed proves that over eight seeds — but the
	// combinations are the product of four independently shuffled assignments, so their
	// minimum is a draw. Asserting a draw with a tolerance is a flake with a margin; a fixed
	// seed makes it a number.
	spec.Seed = 0x0117E5C0DE
	c, err := Generate(spec)
	require.NoError(t, err)
	require.Len(t, c.Docs, 1000)
	require.Len(t, c.Questions, 40)

	cond := c.Conditions()
	for _, line := range c.ConditionReport() {
		t.Log(line)
	}

	// --- document-side axes: 1000 documents ---

	// Overlap: five levels, balanced, so exactly 200 documents each. This is the axis the
	// directive is about — it was ONE number for the whole corpus, applied to filler alone
	// and recorded nowhere, so measuring across it meant a second corpus and a second index.
	require.Len(t, cond["overlap"], len(spec.OverlapLevels))
	for _, lv := range spec.OverlapLevels {
		key := strconv.FormatFloat(lv, 'g', -1, 64)
		assert.Equal(t, 1000/len(spec.OverlapLevels), cond["overlap"][key],
			"overlap level %v must be carried by an exact fifth of the corpus", lv)
	}

	// The individual facets, which are what a result GROUPS BY: exactly balanced, because
	// each is assigned on its own rather than as part of a 24-way combination whose
	// remainder would land on whichever facet values sort first.
	assert.Equal(t, 500, cond["frontmatter"]["true"])
	assert.Equal(t, 500, cond["frontmatter"]["false"])
	assert.Equal(t, 500, cond["headings"]["true"])
	assert.Equal(t, 500, cond["headings"]["false"])
	assert.Equal(t, 500, cond["restate"]["true"])
	assert.Equal(t, 500, cond["restate"]["false"])
	assert.Equal(t, 334, cond["lead"][leadNone])
	assert.Equal(t, 333, cond["lead"][leadSummary])
	assert.Equal(t, 333, cond["lead"][leadConclusion])

	// And all 24 combinations of those facets exist, because the four assignments are
	// shuffled independently. 1000 over 24 is 41.7 apiece; the observed minimum is logged so
	// the margin is visible rather than asserted at.
	layouts := map[string]int{}
	for _, d := range c.Docs {
		layouts[strconv.FormatBool(d.Facets.Frontmatter)+"|"+d.Facets.Lead+"|"+
			strconv.FormatBool(d.Facets.Headings)+"|"+strconv.FormatBool(d.Facets.Restate)]++
	}
	require.Len(t, layouts, 24, "every discrete layout combination must be present")
	low := 1 << 30
	for _, n := range layouts {
		low = min(low, n)
	}
	t.Logf("24 layout combinations, smallest carried by %d documents (expected 41.7)", low)
	assert.GreaterOrEqual(t, low, 20)

	// Length is drawn from a continuous range, so its three classes are NOT balanced and
	// must not be asserted as if they were. What is asserted is that each is populated well
	// past the point of being present in name only.
	for _, class := range []string{"short", "medium", "long"} {
		assert.Greater(t, cond["length"][class], 80,
			"length class %s must be carried by enough documents to measure against", class)
	}

	// --- question-side axes: 40 questions ---

	// Near-misses: four levels, balanced, exactly 10 questions each. Ten is the thin end of
	// this instrument and it is stated rather than glossed: at three trials that is 30 rows
	// per level, and the knob for more is Spec.Questions, which costs inference and not a
	// second corpus.
	require.Len(t, cond["q.near_misses"], len(spec.NearMissLevels))
	for _, lv := range spec.NearMissLevels {
		assert.Equal(t, 40/len(spec.NearMissLevels), cond["q.near_misses"][strconv.Itoa(lv)],
			"near-miss level %d must be carried by an exact quarter of the questions", lv)
	}

	assert.Equal(t, 10, cond["q.answerable"]["false"], "NotFoundFraction 0.25 of 40")
	assert.Equal(t, 30, cond["q.answerable"]["true"])
	assert.Equal(t, 7, cond["q.superseded"]["true"], "SupersededFraction 0.25 of 30 answerable")
	assert.Equal(t, 23, cond["q.superseded"]["false"])

	// Every overlap level reaches an ANSWERING document too, which is what makes a run's
	// rows groupable by it. With 30 answerable questions over 5 levels the counts are small
	// and unbalanced — the answering documents take whatever slots their creation order
	// lands on — so what is checked is presence, and the count is logged rather than
	// asserted.
	assert.GreaterOrEqual(t, len(cond["q.overlap"]), 4,
		"the answering documents must span most of the overlap levels: %v", cond["q.overlap"])
}

// The counts are a property of the SPEC, not of the seed. Before assignment was balanced they
// were binomial, and this test would have failed on the first seed that left a bucket short.
func TestGen_ConditionCountsDoNotDependOnTheSeed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_ConditionCountsDoNotDependOnTheSeed")()
	spec := DefaultSpec()
	spec.Documents = 240
	spec.Questions = 16

	var first map[string]map[string]int
	for seed := uint64(1); seed <= 8; seed++ {
		spec.Seed = seed
		c, err := Generate(spec)
		require.NoError(t, err)
		cond := c.Conditions()

		got := map[string]map[string]int{
			"overlap":       cond["overlap"],
			"frontmatter":   cond["frontmatter"],
			"headings":      cond["headings"],
			"restate":       cond["restate"],
			"lead":          cond["lead"],
			"q.near_misses": cond["q.near_misses"],
			"q.answerable":  cond["q.answerable"],
			"q.superseded":  cond["q.superseded"],
		}
		if first == nil {
			first = got
			continue
		}
		assert.Equal(t, first, got, "seed %d produced different condition counts", seed)
	}
	require.NotNil(t, first)
	t.Logf("identical across 8 seeds: overlap=%v near_misses=%v", first["overlap"], first["q.near_misses"])
}

// A document's recorded overlap must be the level its TEXT was built at, not a label. Checked
// by the observable the level controls: how much of a document's vocabulary is the corpus's
// shared pool.
func TestGen_RecordedOverlapMatchesTheText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_RecordedOverlapMatchesTheText")()
	spec := DefaultSpec()
	spec.Documents = 500
	spec.Questions = 8
	spec.Seed = 0x0BE12A9
	c, err := Generate(spec)
	require.NoError(t, err)

	common := map[string]bool{}
	for _, w := range c.Lexicon.Common {
		common[w] = true
	}
	private := map[string]bool{}
	for _, w := range c.Lexicon.Private {
		private[w] = true
	}

	shared := map[float64]int{}
	total := map[float64]int{}
	for _, d := range c.Docs {
		if d.Kind != "filler" {
			continue
		}
		for _, tok := range tokensOf(d.Text()) {
			switch {
			case common[tok]:
				shared[d.Overlap]++
				total[d.Overlap]++
			case private[tok]:
				total[d.Overlap]++
			}
		}
	}
	require.NotEmpty(t, total)

	levels := spec.OverlapLevels
	for _, lv := range levels {
		require.Greater(t, total[lv], 0, "overlap level %v produced no filler tokens", lv)
		density := float64(shared[lv]) / float64(total[lv])
		t.Logf("overlap %.2f -> shared-term density %.3f over %d tokens", lv, density, total[lv])
		assert.InDelta(t, lv, density, 0.06,
			"a document recorded at overlap %v must actually draw that share of its words from the shared pool", lv)
	}
}

func tokensOf(s string) []string {
	var out []string
	cur := ""
	for _, r := range s {
		if r >= 'a' && r <= 'z' {
			cur += string(r)
			continue
		}
		if cur != "" {
			out = append(out, cur)
			cur = ""
		}
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}
