package libbench

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The §1 evidence (2026-08-23 "constants against another corpus"): the fixed
// generator's vocabulary scales with the corpus, its df distribution spans orders of
// magnitude, its shape is controllable from the spec, and its near-duplication is
// controllable at a stated similarity. Each of these is asserted rather than shown
// once in a report, so the generator cannot quietly regress into the capped one.

func vocabSpec(docs int, seed uint64) Spec {
	s := DefaultSpec()
	s.Documents = docs
	s.Questions = 12
	s.NotFoundFraction = 0.25
	s.Seed = seed
	return s
}

// The df distribution: rare terms occurring once, common terms occurring nearly
// everywhere, and the range between them populated. The capped generator could do
// none of these past a few hundred documents — every term occurred nearly everywhere.
func TestGenVocab_DFSpansOrdersOfMagnitude(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenVocab_DFSpansOrdersOfMagnitude")()
	c := mustGen(t, vocabSpec(1000, 0xF00D_0001))
	for _, line := range c.VocabReport() {
		t.Logf("%s", line)
	}
	// The distribution the INDEX sees — all tokens. Its head is the English
	// scaffolding, exactly as a real corpus's head is stopwords; its tail is minted.
	df := c.TermDocFrequencies()
	require.NotEmpty(t, df)

	ones, most, mid := 0, 0, 0
	nDocs := len(c.Docs)
	for _, n := range df {
		switch {
		case n == 1:
			ones++
		case float64(n) >= 0.9*float64(nDocs):
			most++
		case n >= 10 && n <= nDocs/4:
			mid++
		}
	}
	t.Logf("bands: df=1 %d, df in [10, %d] %d, df>=90%%docs %d", ones, nDocs/4, mid, most)
	assert.Greater(t, ones, 100, "rare terms must exist: words occurring in exactly one document")
	assert.Greater(t, most, 5, "common terms must exist: words occurring in nearly every document")
	assert.Greater(t, mid, 50, "and the range between them must be populated")
}

// The vocabulary SCALES with the corpus: more documents, more observed distinct words.
func TestGenVocab_VocabularyScalesWithTheCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenVocab_VocabularyScalesWithTheCorpus")()
	small := mustGen(t, vocabSpec(150, 0xF00D_0002))
	large := mustGen(t, vocabSpec(1200, 0xF00D_0002))
	sv, lv := len(small.DocFrequencies()), len(large.DocFrequencies())
	t.Logf("observed vocabulary: %d docs -> %d words, %d docs -> %d words", 150, sv, 1200, lv)
	assert.Greater(t, lv, sv*2,
		"an 8x larger corpus must observe far more vocabulary, not a fixed pool")
}

// The distribution is the SPEC's, not a hardcoded one: a smaller Heaps K asks for a
// smaller vocabulary and gets one, and a steeper Zipf exponent concentrates df's head.
func TestGenVocab_DistributionIsControllable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenVocab_DistributionIsControllable")()
	base := vocabSpec(600, 0xF00D_0003)

	smallK := base
	smallK.VocabHeapsK = 0.5
	a := mustGen(t, base)
	b := mustGen(t, smallK)
	av, bv := len(a.DocFrequencies()), len(b.DocFrequencies())
	t.Logf("observed vocabulary: K=%v -> %d, K=0.5 -> %d", base.VocabHeapsK, av, bv)
	assert.Less(t, bv*2, av, "a 16x smaller Heaps K must produce a far smaller observed vocabulary")

	steep := base
	steep.ZipfS = 1.6
	cs := mustGen(t, steep)
	headShare := func(c *GenCorpus) float64 {
		df := c.DocFrequencies()
		total, head := 0, 0
		nDocs := len(c.Docs)
		for _, n := range df {
			total += n
			if n*2 > nDocs {
				head += n
			}
		}
		if total == 0 {
			return 0
		}
		return float64(head) / float64(total)
	}
	ha, hs := headShare(a), headShare(cs)
	t.Logf("df mass in words present in >half the docs: s=%v -> %.3f, s=1.6 -> %.3f", base.ZipfS, ha, hs)
	assert.Greater(t, hs, ha, "a steeper Zipf exponent must concentrate df in the head")
}

// Near-duplication is controllable: the stated fraction of fillers are near
// duplicates, their pairwise similarity tracks the stated similarity, and both sit
// far above what unrelated fillers score.
func TestGenVocab_NearDupsAreControlledAtAStatedSimilarity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenVocab_NearDupsAreControlledAtAStatedSimilarity")()
	spec := vocabSpec(800, 0xF00D_0004)
	spec.NearDupFraction = 0.3
	spec.NearDupSimilarity = 0.9
	c := mustGen(t, spec)

	dups := 0
	fillers := 0
	for _, d := range c.Docs {
		if d.Kind == "filler" {
			fillers++
		}
		if d.NearDupOf != "" {
			dups++
		}
	}
	t.Logf("fillers=%d near-dups=%d (asked: %.0f%% of fillers)", fillers, dups, 100*spec.NearDupFraction)
	require.Greater(t, dups, 0)
	assert.InDelta(t, spec.NearDupFraction, float64(dups)/float64(fillers), 0.03,
		"the redundant fraction is a property of the spec")

	sims := c.NearDupSimilarities()
	require.Len(t, sims, dups, "every recorded pair is measurable")
	control := c.RandomPairSimilarities(200)
	require.NotEmpty(t, control)
	med := func(v []float64) float64 { return v[len(v)/2] }
	t.Logf("pairwise cosine(tf): near-dup min=%.3f med=%.3f max=%.3f; random-pair med=%.3f max=%.3f",
		sims[0], med(sims), sims[len(sims)-1], med(control), control[len(control)-1])
	assert.Greater(t, med(sims), 0.85, "a 0.9 line-retention duplicate is nearly its source")
	assert.Greater(t, med(sims), med(control)+0.3,
		"and the redundant fraction is separable from unrelated fillers")

	// The knob is monotone: asking for lower similarity produces measurably lower.
	lower := spec
	lower.NearDupSimilarity = 0.5
	c2 := mustGen(t, lower)
	sims2 := c2.NearDupSimilarities()
	require.NotEmpty(t, sims2)
	t.Logf("at stated similarity 0.5: med=%.3f", med(sims2))
	assert.Less(t, med(sims2), med(sims), "lower stated similarity, lower measured similarity")

	// And a corpus carrying near-dups is still deterministic under its seed.
	again := mustGen(t, spec)
	assert.Equal(t, c.Fingerprint(), again.Fingerprint(), "same seed, byte-identical corpus")
}

// Answer-dup restatements land where a question RETRIEVES (2026-08-24 "a corpus
// whose redundancy reaches the answer"): the drawn level is exact and eligible-only,
// every restatement names the answering document and carries its value, the stated
// similarity is the measured one and the knob is monotone, and a spec without the
// axis plants nothing at all.
func TestGenVocab_AnswerDupsReachTheAnsweringDocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenVocab_AnswerDupsReachTheAnsweringDocument")()
	spec := vocabSpec(600, 0xF00D_0005)
	spec.AnswerDupLevels = []int{0, 3, 9}
	spec.AnswerDupSimilarity = 0.8
	c := mustGen(t, spec)

	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}

	levels := map[int]int{}
	planted := 0
	for _, q := range c.Questions {
		require.Equal(t, q.AnswerDups, len(q.AnswerDupPaths), "%s: level and paths agree", q.ID)
		if q.AnswerDups == 0 {
			continue
		}
		// Eligibility: answerable, not superseded, not in the redundancy factorial.
		require.True(t, q.Answerable, "%s: only an answerable question has restatements", q.ID)
		require.Empty(t, q.SupersededPath, "%s: a superseded subject draws no restatements", q.ID)
		require.Empty(t, q.RedCell, "%s: a factorial subject draws no restatements", q.ID)
		levels[q.AnswerDups]++
		for _, p := range q.AnswerDupPaths {
			d, ok := byPath[p]
			require.True(t, ok, "%s: restatement %s exists", q.ID, p)
			require.Equal(t, "answer-dup", d.Kind)
			require.Equal(t, q.AnswerPath, d.NearDupOf, "%s: %s restates the answering document", q.ID, p)
			require.Contains(t, d.Text(), q.MustContain[0], "%s: %s carries the value", q.ID, p)
			planted++
		}
	}
	t.Logf("levels drawn (nonzero): %v; %d restatements planted", levels, planted)
	require.Greater(t, levels[3], 0, "the middle level is present")
	require.Greater(t, levels[9], 0, "the high level is present")

	// The stated similarity is the measured one. With NearDupFraction zero, the only
	// NearDupOf pairs in the corpus are the answer-dups.
	sims := c.NearDupSimilarities()
	require.Len(t, sims, planted, "every recorded pair is measurable")
	med := func(v []float64) float64 { return v[len(v)/2] }
	control := c.RandomPairSimilarities(200)
	require.NotEmpty(t, control)
	t.Logf("pairwise cosine(tf): answer-dup min=%.3f med=%.3f max=%.3f; random filler-pair med=%.3f",
		sims[0], med(sims), sims[len(sims)-1], med(control))
	assert.Greater(t, med(sims), 0.75, "a 0.8 line-retention restatement is nearly its source")
	assert.Greater(t, med(sims), med(control)+0.3, "and separable from unrelated documents")

	// Monotone: a lower stated similarity measures lower — down to the floor, where
	// only the title, the mention and the answer survive and the pair still shares
	// the claim.
	lower := spec
	lower.AnswerDupSimilarity = 0.2
	c2 := mustGen(t, lower)
	sims2 := c2.NearDupSimilarities()
	require.NotEmpty(t, sims2)
	t.Logf("at stated similarity 0.2: med=%.3f", med(sims2))
	assert.Less(t, med(sims2), med(sims), "lower stated similarity, lower measured similarity")

	// Deterministic under its seed, and absent without the axis.
	again := mustGen(t, spec)
	assert.Equal(t, c.Fingerprint(), again.Fingerprint(), "same seed, byte-identical corpus")
	legacy := vocabSpec(600, 0xF00D_0005)
	c3 := mustGen(t, legacy)
	for _, d := range c3.Docs {
		require.NotEqual(t, "answer-dup", d.Kind, "a spec without the axis plants nothing")
	}
}
