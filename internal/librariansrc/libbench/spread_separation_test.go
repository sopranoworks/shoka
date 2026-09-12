package libbench

import (
	"context"
	"fmt"
	"hash/fnv"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The corpus-scale resemblance pin: at R, in the ordinary suite, on the
// generator's corpora — a redundant shape and a diverse one, the same question
// shape, and the figure separates them. The semantics pins live beside the
// answer (pkg/search/spread_test.go) and the wire pin beside the
// MCP session (tests/search_files_mcp_test.go).

// spreadTFEmbedder embeds a text as its term frequencies, feature-hashed into a
// fixed number of buckets. Deterministic, offline, and cosine tracks token
// overlap — which is what near-duplication IS in a generated corpus, and what a
// content-hash embedder cannot represent (two texts differing by one word hash
// to unrelated vectors). It is a stand-in for measuring the PATH, not a model.
type spreadTFEmbedder struct{ dims int }

func (e spreadTFEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	v := make([]float64, e.dims)
	any := false
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?#*-—()[]`'\"")
		if len(w) < 3 {
			continue
		}
		h := fnv.New32a()
		h.Write([]byte(w))
		v[h.Sum32()%uint32(e.dims)]++
		any = true
	}
	if !any {
		v[0] = 1 // the constructor refuses an all-zero vector; an empty text is "at the origin bucket"
	}
	return vector.New(v)
}

// spreadPinCorpus generates one corpus for this pin at a stated seed, indexes it
// with the offline embedder, and returns its PLANTED questions as the queries.
//
// Until 2026-08-24 the redundant corpus duplicated FILLER (NearDupFraction) and
// the queries were title-derived, because filler is material no planted question
// retrieves — redundancy the questions could not see, which is exactly what the
// "redundancy that reaches the answer" directive found wrong with that shape.
// The corpus now restates the ANSWERING documents (AnswerDupLevels), so each
// question's own retrieval surfaces the redundancy and the pin asks the
// questions the corpus was built for, with no query contrivance.
func spreadPinCorpus(t *testing.T, seed uint64, answerDups int) (*indexedCorpus, []string) {
	t.Helper()
	spec := DefaultSpec()
	spec.Seed = seed
	spec.Documents = 200
	spec.Questions = 8
	spec.NotFoundFraction = 0
	spec.SupersededFraction = 0
	// The diverse corpus must be diverse IN THE PIN'S OWN EMBEDDING SPACE. Under
	// the tf stand-in, two overlap-1.0 documents (every content word from the one
	// shared pool) and two near-misses of one topic are near-restatements whatever
	// their meaning — so those axes are held low and level zero, identically on
	// BOTH corpora, and the only difference between the two remains the
	// answer-restatement axis.
	spec.OverlapLevels = []float64{0, 0.25}
	spec.NearMissLevels = []int{0}
	if answerDups > 0 {
		spec.AnswerDupLevels = []int{answerDups}
		spec.AnswerDupSimilarity = 0.9
	}
	corpus, err := Generate(spec)
	require.NoError(t, err)

	var queries []string
	for _, q := range corpus.Questions {
		if q.Answerable {
			queries = append(queries, q.Text)
		}
	}
	require.NotEmpty(t, queries, "the pin needs the corpus's own questions")

	cfg := Config{Vector: true, EmbedModel: "pin-tf-256"}
	ic, err := buildIndexedCorpus(context.Background(), cfg, corpus,
		nil, llm.Embedder(spreadTFEmbedder{dims: 256}), 5*time.Minute, nil)
	require.NoError(t, err)
	t.Cleanup(ic.Close)
	return ic, queries
}

// TestSpread_SeparatesARedundantAnswerFromADiverseOne: the same question shape
// over two corpora that differ only in their redundancy axis, and the carried
// values separate them — rows of the redundant corpus's answers point backward
// at their cluster with high cosines, rows of the diverse corpus's answers
// carry only its background. This is the pin the "stop carrying the figure"
// break turns red, on both corpora at once.
func TestSpread_SeparatesARedundantAnswerFromADiverseOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSpread_SeparatesARedundantAnswerFromADiverseOne")()
	ctx := context.Background()

	count := func(seed uint64, answerDups int) (high, rowsWithValue, rows int) {
		ic, queries := spreadPinCorpus(t, seed, answerDups)
		for _, query := range queries {
			res, err := ic.store.SearchFilesHybrid(ctx, genRunNS, genRunProject, query, "content", 10, "", "")
			require.NoError(t, err)
			seen := map[string]int{}
			for i, m := range res.Matches {
				rows++
				if m.Resembles != nil {
					rowsWithValue++
					// The invariant the wire pin re-asserts: the pointer names
					// an EARLIER row of this same answer, never anything wider.
					at, ok := seen[m.Resembles.Path]
					require.True(t, ok && at < i,
						"row %d of %q points at %q, which is not an earlier row",
						i, query, m.Resembles.Path)
					if m.Resembles.Similarity >= 0.9 {
						high++
					}
				}
				seen[m.Path] = i
			}
		}
		return high, rowsWithValue, rows
	}

	redHigh, redVals, redRows := count(0x59D0003, 9)
	divHigh, divVals, divRows := count(0x59D0004, 0)
	t.Logf("redundant: %d/%d rows resemble an earlier row at >=0.9 (%d carry a value); diverse: %d/%d (%d carry a value)",
		redHigh, redRows, redVals, divHigh, divRows, divVals)

	require.Greater(t, redVals, 0, "the figure is carried at all — rows after the first are measured")
	require.Greater(t, divVals, 0, "on the diverse corpus too: carrying is not conditional on redundancy")
	require.Greater(t, redHigh, 4*(divHigh+1),
		"a redundant corpus's answers read as restatements and a diverse one's do not: "+
			"redundant %d rows >=0.9 vs diverse %d", redHigh, divHigh)
}

// TestSpread_TheAnswersFigureSeparatesAFewRestatementsFromNone: the case the
// figure exists for, held at the figure the ANSWER carries. Three restatements
// in a ten-row answer barely move any middle of the carried values — the
// graded-middle case, measured — but they move their SPREAD: every answer of
// the three-restatement corpora reads a larger carried figure than every
// answer of the corpora with none. Disjoint per answer, not medians, and the
// corpora differ in nothing but the answer-restatement axis.
//
// This is the pin the "stop carrying the figure" break turns red (the figure
// is read off R itself), and the wrong-set and zeroed-first-row breaks move
// the figure off the value the answer's own rows imply, which the equality
// here catches on every answer at once.
// spreadPinInputTokens is the input bound the graded pin STATES for its corpus, in tokens,
// and so the bytes it chunks at (a token spans at least one byte; deriveInputBound converts
// at that ceiling).
//
// It is a POSE, not a measurement: it is large enough that this corpus's documents are
// chunked by their headings alone, which the require in gradedPin holds document by
// document. It is stated because the alternative is inheriting whatever the ladder falls
// back to, and on 2026-09-05 that moved from 5529 bytes to 2048 — re-cutting THIRTY of this
// pin's sixty documents, unevenly, on an axis the pin does not vary. The separation it
// asserts survived per seed and stopped being disjoint across seeds, which is a background
// that is no longer one population.
const spreadPinInputTokens = 8192

// spreadPinLimit is the limit the graded pin asks its answers at.
const spreadPinLimit = 10

// spreadPinMentions is how many of the graded pin's filler documents name the question's
// subject once, in passing.
//
// # Why the pin needs them at all (2026-09-09)
//
// The pin compares two answers of ten rows. Until 2026-09-09 the corpus planted nothing
// that mentioned the question's subject except the answering document and its restatements,
// and the other rows arrived because the term half searched the question's ORDINARY words,
// which every generated document holds. When it stopped, the diverse corpus's answer came
// back as ONE row — the answering document, the only document in the corpus holding either
// of the question's two minted content words — so it carried no figure at all and the pin
// went red (`open.md` DX). The meaning half does not fill the gap: under the tf stand-in an
// unrelated forty-line document is nowhere near the normal band's floor.
//
// # Why the number is 2*limit
//
// It is the seats a ranked half opens at the pin's limit (derive.go): the number at which
// the answer's ten rows can be filled by documents that carry the question's terms rather
// than by whatever the meaning half's tail reaches. It is a derivation and not a value
// chosen for its effect, and the measurement says the pin does not sit on an edge either
// way. Measured 2026-09-09 over all four seeds and both arms, the separation is disjoint at
// 16, 18, 20, 24 and 28 mentions alike — min-few 0.0734 / 0.0710 / 0.0788 / 0.0793 / 0.0795
// against max-none 0.0444 / 0.0483 / 0.0473 / 0.0469 / 0.0519.
//
// It is disjoint at 2 as well: a break that lowered this constant from 20 to 2 went
// UNNOTICED (2026-09-09), so the claim here is NOT that fewer mentions fail. What fails is
// none — see the break that plants the sentence without the subject in it, and the one that
// plants no sentence at all. The number states the condition the pin wants to be in, which
// is an answer whose rows the question reached; it is not the smallest number that passes,
// and nothing here should be read as saying it is.
//
// # Where between 0 and 16 it starts to hold — measured 2026-09-12 (open.md item EE), and
// the answer is that there is no clean threshold to find
//
// Swept 1, 4, 8, 12, 16, over the same four seeds, both arms: FAIL at 1 (min-few 0.0649 <
// max-none 0.0747), PASS at 4 (0.0754 vs 0.0668), PASS at 8 (0.0722 vs 0.0559), FAIL at 12
// (0.0734 vs 0.0782 — the SAME range as the passing 4 and 8, and worse than either), PASS
// at 16 (0.0691 vs 0.0558). A value between two passing ones failing rules out "the
// condition starts to hold at N and holds above it": whatever this background-size knob
// does to the separation is not monotone, and 12's failure is not an outlier the sequence
// explains — it is evidence the four seeds are not one population's worth of draws at every
// size, exactly as the near-miss background (rejected above) was not. This does not move
// the constant: 20 is comfortably clear of every value swept, both directions, and DX's §5
// forbids fixing what a measurement here exposes. What it settles is the question EE asked:
// the separation at 20 is not "the smallest number that passes" reasoned forward from a
// threshold — it is one value, chosen for a derivation (2*limit) unrelated to this
// sensitivity, that happens to sit in a region four seeds pass at.
//
// # Why a mention and not a near-miss
//
// A near-miss document is drawn from the topic's OWN pool (gencorpus.go), so a corpus of
// near-misses is a corpus of documents that resemble each other — and measured at levels 2
// through 40 the resulting background is not one population across the four seeds: the
// no-restatement arm reads 0.013 at one seed and 0.21 at another, and the separation stops
// being disjoint. A mention leaves the filler's own body exactly as the generator drew it —
// the background the pin already held to one population — and adds only the sentence that
// makes it reachable, which is what a passing reference is in a real corpus.
const spreadPinMentions = 2 * spreadPinLimit

// mentionInPassing appends one sentence naming the question's subject and relation to the
// first n filler documents in path order, leaving their bodies as the generator drew them.
//
// Path order rather than any other, for writeAll's reason: it is the one order the corpus
// already carries and a reader can reconstruct it from the manifest.
func mentionInPassing(t *testing.T, corpus *GenCorpus, n int) {
	t.Helper()
	subject, relation := topicWords(t, corpus)
	var fillers []int
	for i, d := range corpus.Docs {
		if d.Kind == "filler" {
			fillers = append(fillers, i)
		}
	}
	sort.Slice(fillers, func(a, b int) bool {
		return corpus.Docs[fillers[a]].Path < corpus.Docs[fillers[b]].Path
	})
	require.GreaterOrEqual(t, len(fillers), n,
		"the pin needs %d filler documents to mention the subject and the corpus holds %d", n, len(fillers))
	for k := 0; k < n; k++ {
		i := fillers[k]
		corpus.Docs[i].Lines = append(corpus.Docs[i].Lines, fmt.Sprintf(
			"This note names the %s and its %s in passing and records neither.", subject, relation))
	}
}

func TestSpread_TheAnswersFigureSeparatesAFewRestatementsFromNone(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSpread_TheAnswersFigureSeparatesAFewRestatementsFromNone")()
	ctx := context.Background()

	// The graded pin's corpus holds the no-restatement background to ONE
	// population in the pin's own embedding space, which took two constraints
	// (both measured 2026-08-24 before this pin was asserted):
	//
	//   - ONE planted question per corpus. With several, an answer can retrieve
	//     ANOTHER question's planted documents — private-vocabulary documents
	//     that read near zero against everything — and one such value moves a
	//     twenty-row answer's spread more than three restatements do:
	//     background heterogeneity posing as answer structure. One question a
	//     corpus, several seeded corpora a level, and the crossover cannot
	//     exist.
	//   - ONE document length. The generator's default length range makes the
	//     filler-to-filler cosine band under the tf stand-in wide on its own;
	//     a fixed length holds the background compact so the only structure an
	//     answer's values can show is the structure the corpus planted.
	gradedPin := func(seed uint64, answerDups int) (*indexedCorpus, string) {
		spec := DefaultSpec()
		spec.Seed = seed
		spec.Documents = 60
		spec.Questions = 1
		spec.NotFoundFraction = 0
		spec.SupersededFraction = 0
		spec.OverlapLevels = []float64{0}
		spec.NearMissLevels = []int{0}
		spec.MinLines = 40
		spec.MaxLines = 40
		//   - ONE DOCUMENT SHAPE on the headings facet (2026-09-06). Since
		//     chunking.RuleVersion 4 a document with `##` headings is chunked by
		//     them and a document without is one section divided at its
		//     paragraphs — a heading-only row, a body row — so the generator's
		//     balanced facet made two populations on an axis the pin does not
		//     vary, and the separation stopped being disjoint (green at c4b3337e,
		//     red at the granularity commit; 30 of 60 documents had no headings).
		//     Every document has headings here, and the require below holds it:
		//     every document is chunked by its headings alone.
		spec.HeadingsLevels = []bool{true}
		if answerDups > 0 {
			spec.AnswerDupLevels = []int{answerDups}
			spec.AnswerDupSimilarity = 0.97
		}
		corpus, err := Generate(spec)
		require.NoError(t, err)
		require.Len(t, corpus.Questions, 1)
		require.True(t, corpus.Questions[0].Answerable)
		//   - A BACKGROUND THE QUESTION REACHES, planted rather than borrowed from
		//     the question's ordinary words. See spreadPinMentions.
		mentionInPassing(t, corpus, spreadPinMentions)
		//   - ONE REQUEST WIDTH, stated by the stand-in rather than inherited. The
		//     width decides whether a chunk is one index or several, and a chunk
		//     embedded as several is a different population from one that is not.
		//     The require below is the pose: at this width no chunk of any document
		//     carries more than one index. (Until 2026-09-06 the bound sub-split the
		//     chunks themselves and this compared chunk counts; a chunk is unbounded
		//     now and it is the indexes that the width decides.)
		cfg := Config{Vector: true, EmbedModel: "pin-tf-256", EmbedInputTokens: spreadPinInputTokens}
		for _, d := range corpus.Docs {
			headings, sections := 0, 0
			for _, l := range strings.Split(d.Text(), "\n") {
				if strings.HasPrefix(l, "# ") || strings.HasPrefix(l, "## ") {
					headings++
				}
			}
			for _, ch := range chunking.SplitHeadings(d.Text()) {
				if !ch.IsFrontmatter {
					sections++
				}
				require.Len(t, chunking.Indexes(ch.Text, spreadPinInputTokens), 1,
					"the fixture is not posed: a chunk of %s carries several indexes at the pin's "+
						"width (%d), so the background is not one population and the spread carries "+
						"the index rule's structure as well as the answer's", d.Path, spreadPinInputTokens)
			}
			require.Equal(t, headings, sections,
				"the fixture is not posed: %s is not chunked by its headings alone (%d headings, %d chunks), "+
					"so the background carries the paragraph rule's structure as well as the answer's", d.Path, headings, sections)
		}
		ic, err := buildIndexedCorpus(context.Background(), cfg, corpus,
			nil, llm.Embedder(spreadTFEmbedder{dims: 256}), 5*time.Minute, nil)
		require.NoError(t, err)
		t.Cleanup(ic.Close)
		return ic, corpus.Questions[0].Text
	}

	seeds := []uint64{0x59D0005, 0x59D0006, 0x59D0007, 0x59D0008}
	figures := func(answerDups int) []float64 {
		var out []float64
		for _, seed := range seeds {
			ic, query := gradedPin(seed, answerDups)
			res, err := ic.store.SearchFilesHybrid(ctx, genRunNS, genRunProject, query, "content", spreadPinLimit, "", "")
			require.NoError(t, err)
			require.NotNil(t, res.Spread,
				"an answer whose rows carry values carries its figure: %q", query)
			// The figure is the one the answer's own rows imply — recomputed
			// here from the carried values, nothing else in reach.
			n, sum := 0, 0.0
			for _, m := range res.Matches {
				if m.Resembles != nil {
					n++
					sum += m.Resembles.Similarity
				}
			}
			require.Greater(t, n, 1, "the pin needs answers that carry more than one value: %q", query)
			mean, dd := sum/float64(n), 0.0
			for _, m := range res.Matches {
				if m.Resembles != nil {
					d := m.Resembles.Similarity - mean
					dd += d * d
				}
			}
			require.InDelta(t, math.Sqrt(dd/float64(n)), *res.Spread, 1e-12,
				"the carried figure is the sd of the carried values, for %q", query)
			out = append(out, *res.Spread)
		}
		return out
	}

	few := figures(3)
	none := figures(0)
	minFew, maxNone := few[0], none[0]
	for _, v := range few {
		if v < minFew {
			minFew = v
		}
	}
	for _, v := range none {
		if v > maxNone {
			maxNone = v
		}
	}
	t.Logf("three restatements: per-answer spread %v; none: %v (min-few %.4f vs max-none %.4f)",
		few, none, minFew, maxNone)
	require.Greater(t, minFew, maxNone,
		"every answer with three restatements reads a larger carried spread than every "+
			"answer with none — the graded middle, disjoint per answer")
}
