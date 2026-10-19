package libbench

// The corpus-wide content-word distribution (2026-08-23 "constants against another
// corpus", §1).
//
// Before this file, the generator's vocabulary was a few hundred words whatever the
// document count: Common was 60 words, Private was 400, and every filler document's
// base pool was a 12-word window of Private at stride 7. Past a few hundred documents
// every term occurred nearly everywhere, so df saturated, idf collapsed, and BM25
// stopped separating anything — which is what "lands was not useful" meant. The
// generator was the defect, not the idea.
//
// # The relationship, stated
//
// The vocabulary SCALES WITH THE CORPUS, governed by Heaps' law — the empirical law
// that a text corpus's distinct-word count grows as a power of its token count:
//
//	V = ceil(K · T^β)   with   T = Documents × E[body lines] × 3
//
// T is the expected number of content-word SLOTS the corpus draws (three per sentence
// frame), and K and β are the spec's VocabHeapsK and VocabHeapsBeta. β in the 0.4–0.6
// range is what natural-language corpora measure; the default is 0.55. The corpus
// therefore gets more vocabulary the more documents it has and the longer they are,
// which is the property the old fixed pool could not have.
//
// # The shape, stated
//
// Term OCCURRENCE follows a Zipf distribution over that vocabulary: a document's base
// pool draws each of its slots from rank r with probability proportional to 1/r^s,
// where s is the spec's ZipfS (default 1.05, the canonical text exponent). The head of
// the distribution appears in nearly every document, the tail appears once or not at
// all, and the range between them is populated — df spans orders of magnitude, which
// is what idf needs to have anything to measure. s = 0 is a legitimate ask (uniform
// draws over V); nothing here calls one shape "realistic" and hardcodes it — the spec
// states it and the manifest records it.
//
// Zero-valued fields resolve to the stated defaults, exactly as the supersession and
// redundancy axes' empty lists do, and Generate RECORDS the resolved values into the
// corpus's Spec — so a land's manifest always states the distribution that actually
// governed it, never a blank.
//
// The two-level draw (a Zipf pool per document, then sentences from the pool) is
// deliberate: it gives each document a few words it uses often, which is term
// burstiness — what prose does and what BM25's tf saturation responds to. A document
// introduces at most genPoolSlots distinct base words, so the OBSERVED vocabulary is
// what a measurement reads (VocabReport), not the minted table.
//
// # Near-duplication, stated
//
// NearDupFraction of the FILLER documents are generated as near duplicates of an
// earlier filler: the duplicate keeps the source's shape and pool, retains
// ceil(NearDupSimilarity × lines) of its body lines verbatim, and rewrites the rest
// from the source's own pool. The pair is recorded on the document (NearDupOf), so
// the redundant fraction is a stated property of the corpus and its pairwise
// similarity is measurable (NearDupSimilarities) rather than an accident of
// test_data. Planted documents are never sources and never duplicates: a duplicated
// ANSWER is the redundancy factorial's subject and stays its subject.

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"math/rand/v2"
)

// Default vocabulary shape: Heaps K and β, and the Zipf exponent. One declaration,
// used by resolveVocab and stated in the package documentation above.
const (
	defaultVocabHeapsK    = 8.0
	defaultVocabHeapsBeta = 0.55
	defaultZipfS          = 1.05
)

// resolveVocab fills zero-valued vocabulary fields with the stated defaults. It is
// pure, and Generate stores the resolved spec on the corpus so every manifest states
// the distribution that governed it.
func resolveVocab(s Spec) Spec {
	if s.VocabHeapsK == 0 {
		s.VocabHeapsK = defaultVocabHeapsK
	}
	if s.VocabHeapsBeta == 0 {
		s.VocabHeapsBeta = defaultVocabHeapsBeta
	}
	if s.ZipfS == 0 {
		s.ZipfS = defaultZipfS
	}
	return s
}

// contentVocabSize is V = ceil(K · T^β) for the spec, floored at one pool's width so a
// document's base pool is always drawable.
func contentVocabSize(s Spec) int {
	meanLines := float64(s.MinLines+s.MaxLines) / 2
	tokens := float64(s.Documents) * meanLines * 3
	v := int(math.Ceil(s.VocabHeapsK * math.Pow(tokens, s.VocabHeapsBeta)))
	if v < genPoolSlots {
		v = genPoolSlots
	}
	return v
}

// zipfTable is an inverse-CDF sampler over ranks 1..n with P(r) ∝ 1/r^s. Precomputed
// once per Generate; a draw is a binary search. Deterministic given the stream, which
// is what keeps a seed reproducing a corpus exactly.
type zipfTable struct {
	cum []float64
}

func newZipfTable(n int, s float64) *zipfTable {
	cum := make([]float64, n)
	total := 0.0
	for r := 1; r <= n; r++ {
		total += 1 / math.Pow(float64(r), s)
		cum[r-1] = total
	}
	for i := range cum {
		cum[i] /= total
	}
	return &zipfTable{cum: cum}
}

// draw returns a 0-based rank.
func (z *zipfTable) draw(r *rand.Rand) int {
	u := r.Float64()
	lo, hi := 0, len(z.cum)-1
	for lo < hi {
		mid := (lo + hi) / 2
		if z.cum[mid] < u {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// zipfWords draws one document's base pool: n slots, each a Zipf draw over vocab.
// Repeats are wanted for the same reason genPoolSlots documents them: a pool with
// repeats gives a document a few words it uses often.
func zipfWords(r *rand.Rand, vocab []string, z *zipfTable, n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = vocab[z.draw(r)]
	}
	return out
}

// nearDupAssignment marks which of n filler slots are generated as near duplicates:
// an exact count (a property of the spec, not of the seed — the same rule balanced
// assignment applies everywhere else), shuffled.
func nearDupAssignment(n int, frac float64, r *rand.Rand) []bool {
	out := make([]bool, n)
	want := int(frac * float64(n))
	for i := 0; i < want && i < n; i++ {
		out[i] = true
	}
	for i := n - 1; i > 0; i-- {
		j := r.IntN(i + 1)
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// --- measurement: the evidence §1 asks to be shown, as numbers off the corpus ---

// mintedSet is every content word this run invented — the set df is measured over,
// so the English scaffolding ("the", "of") does not sit at the head of a distribution
// that is about the CONTENT vocabulary.
func (c *GenCorpus) mintedSet() map[string]bool {
	m := map[string]bool{}
	for _, w := range c.Lexicon.Common {
		m[w] = true
	}
	for _, w := range c.Lexicon.Private {
		m[w] = true
	}
	for _, t := range c.Lexicon.Topics {
		m[t.Subject] = true
		m[t.Relation] = true
		for _, w := range t.Local {
			m[w] = true
		}
	}
	return m
}

// contentTokens splits a document's text into lowercase a–z tokens, the same
// tokenisation Stats uses.
func contentTokens(text string) []string {
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return r < 'a' || r > 'z'
	})
}

// docFrequencies is df — the number of documents each token appears in — over the
// tokens `only` admits, or over every token when only is nil.
func (c *GenCorpus) docFrequencies(only map[string]bool) map[string]int {
	df := map[string]int{}
	for _, d := range c.Docs {
		seen := map[string]bool{}
		for _, tok := range contentTokens(d.Text()) {
			if only != nil && !only[tok] {
				continue
			}
			if !seen[tok] {
				seen[tok] = true
				df[tok]++
			}
		}
	}
	return df
}

// DocFrequencies is df over the MINTED content vocabulary — the part that scales with
// the corpus and differs every run.
func (c *GenCorpus) DocFrequencies() map[string]int { return c.docFrequencies(c.mintedSet()) }

// TermDocFrequencies is df over EVERY token, which is the distribution the lexical
// index actually sees: the English scaffolding sits at its head the way stopwords sit
// at a real corpus's head, and the minted vocabulary fills the body and tail.
func (c *GenCorpus) TermDocFrequencies() map[string]int { return c.docFrequencies(nil) }

// dfLine renders one df distribution's summary: quantiles and the two ends the
// directive names — terms occurring once, and terms occurring in nearly every
// document.
func dfLine(label string, df map[string]int, nDocs int) string {
	vals := make([]int, 0, len(df))
	for _, n := range df {
		vals = append(vals, n)
	}
	sort.Ints(vals)
	if len(vals) == 0 {
		return label + ": EMPTY (degenerate)"
	}
	q := func(p float64) int { return vals[int(p*float64(len(vals)-1))] }
	dfOne, dfMost := 0, 0
	for _, v := range vals {
		if v == 1 {
			dfOne++
		}
		if float64(v) >= 0.9*float64(nDocs) {
			dfMost++
		}
	}
	return fmt.Sprintf("%s: terms=%d df min=%d p25=%d p50=%d p75=%d p90=%d p99=%d max=%d  df=1: %d  df>=90%%docs: %d",
		label, len(vals), vals[0], q(0.25), q(0.50), q(0.75), q(0.90), q(0.99), vals[len(vals)-1], dfOne, dfMost)
}

// VocabReport renders the evidence §1 asks to be shown, as the lines a report quotes:
// vocabulary sizes and the df distribution, both as the index sees it (all tokens)
// and over the minted content vocabulary alone.
func (c *GenCorpus) VocabReport() []string {
	minted := c.DocFrequencies()
	return []string{
		fmt.Sprintf("documents=%d minted_vocab=%d observed_content_vocab=%d",
			len(c.Docs), len(c.mintedSet()), len(minted)),
		dfLine("df(all tokens)", c.TermDocFrequencies(), len(c.Docs)),
		dfLine("df(minted only)", minted, len(c.Docs)),
	}
}

// NearDupSimilarities measures every recorded near-duplicate pair: cosine similarity
// over content-token term-frequency vectors between the duplicate and its source.
// This is the "pairwise similarity distribution of the redundant fraction" §1 asks to
// be shown; RandomPairSimilarities is its control.
func (c *GenCorpus) NearDupSimilarities() []float64 {
	byPath := make(map[string]GenDocument, len(c.Docs))
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}
	minted := c.mintedSet()
	var out []float64
	for _, d := range c.Docs {
		if d.NearDupOf == "" {
			continue
		}
		src, ok := byPath[d.NearDupOf]
		if !ok {
			continue
		}
		out = append(out, cosineTF(d.Text(), src.Text(), minted))
	}
	sort.Float64s(out)
	return out
}

// RandomPairSimilarities is the control: cosine similarity of n deterministically
// chosen pairs of NON-duplicate filler documents, so the redundant fraction's
// distribution can be read against what unrelated documents score.
func (c *GenCorpus) RandomPairSimilarities(n int) []float64 {
	var fillers []GenDocument
	for _, d := range c.Docs {
		if d.Kind == "filler" && d.NearDupOf == "" {
			fillers = append(fillers, d)
		}
	}
	if len(fillers) < 2 {
		return nil
	}
	minted := c.mintedSet()
	r := rand.New(rand.NewPCG(c.Seed, 0x706169725F73696D)) // "pair_sim"
	var out []float64
	for i := 0; i < n; i++ {
		a := r.IntN(len(fillers))
		b := r.IntN(len(fillers))
		if a == b {
			continue
		}
		out = append(out, cosineTF(fillers[a].Text(), fillers[b].Text(), minted))
	}
	sort.Float64s(out)
	return out
}

// cosineTF is cosine similarity over the two texts' term-frequency vectors,
// restricted to the tokens `only` admits. The restriction to the minted content
// vocabulary is the point: every document shares the English scaffolding, and a
// similarity dominated by "the" and "of" reads 0.9 for any two documents — measured,
// which is why this parameter exists.
func cosineTF(a, b string, only map[string]bool) float64 {
	ta, tb := map[string]float64{}, map[string]float64{}
	for _, tok := range contentTokens(a) {
		if only[tok] {
			ta[tok]++
		}
	}
	for _, tok := range contentTokens(b) {
		if only[tok] {
			tb[tok]++
		}
	}
	var dot, na, nb float64
	for w, x := range ta {
		na += x * x
		if y, ok := tb[w]; ok {
			dot += x * y
		}
	}
	for _, y := range tb {
		nb += y * y
	}
	if na == 0 || nb == 0 {
		return 0
	}
	return dot / (math.Sqrt(na) * math.Sqrt(nb))
}
