package libbench

// Verifying the instrument (2026-08-09), §2 of the directive.
//
// An instrument that is wrong about its own corpus produces a measurement of nothing that
// reads as a result. Every claim the generator makes is checked here: that runs differ,
// that a seed reproduces, that ground truth needs no document, that each varied property
// actually varies, that the answerable questions are answerable and the unanswerable ones
// are not, and that no domain vocabulary leaked into a generator that must not have any.
//
// These are hermetic: no backend, no network, no store. The costs that need a live
// embedder are measured by the env-gated harness in internal/librariansrc.

import (
	"strings"
	"testing"
	"unicode"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// small is DefaultSpec's shape at a size the gate can afford to build many times. Size
// itself is exercised separately by TestGen_SizeVaries.
func small() Spec {
	s := DefaultSpec()
	s.Documents = 120
	s.Questions = 8
	return s
}

func mustGen(t *testing.T, s Spec) *GenCorpus {
	t.Helper()
	c, err := Generate(s)
	require.NoError(t, err)
	return c
}

// §2.1a — successive runs produce DIFFERENT corpora. Without this the instrument is just
// another fixed corpus with more steps.
func TestGen_SuccessiveRunsDiffer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_SuccessiveRunsDiffer")()
	a := mustGen(t, small())
	b := mustGen(t, small())

	assert.NotEqual(t, a.Seed, b.Seed, "an unseeded run must draw a fresh seed")
	assert.NotEqual(t, a.Fingerprint(), b.Fingerprint(), "and produce a different corpus")

	// The VOCABULARY must differ, not merely the arrangement — otherwise a rule could
	// still be fitted to the words.
	assert.NotEqual(t, a.Lexicon.Topics[0].Subject, b.Lexicon.Topics[0].Subject)
	shared := 0
	inA := map[string]bool{}
	for _, w := range a.Lexicon.Common {
		inA[w] = true
	}
	for _, w := range b.Lexicon.Common {
		if inA[w] {
			shared++
		}
	}
	assert.Less(t, shared, len(b.Lexicon.Common)/4,
		"two runs must not share most of their vocabulary")

	// And the ANSWERS must differ: a corpus that re-used its planted values would let a
	// grader be tuned to them. Every planted value is compared, on both sides, because a
	// single question could differ by luck.
	overlapping := 0
	inAValues := map[string]bool{}
	for _, q := range a.Questions {
		for _, v := range append(append([]string{}, q.MustContain...), q.Forbidden...) {
			inAValues[v] = true
		}
	}
	total := 0
	for _, q := range b.Questions {
		for _, v := range append(append([]string{}, q.MustContain...), q.Forbidden...) {
			total++
			if inAValues[v] {
				overlapping++
			}
		}
	}
	require.Greater(t, total, 0)
	assert.Zero(t, overlapping, "no planted value may recur between two runs")
}

// §2.1b — a recorded seed reproduces a run exactly. This is what makes a failure chaseable.
func TestGen_RecordedSeedReproducesExactly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_RecordedSeedReproducesExactly")()
	first := mustGen(t, small())

	s := small()
	s.Seed = first.Seed
	again := mustGen(t, s)

	assert.Equal(t, first.Seed, again.Seed)
	assert.Equal(t, first.Fingerprint(), again.Fingerprint(), "same seed, byte-identical corpus")
	require.Equal(t, len(first.Questions), len(again.Questions))
	for i := range first.Questions {
		assert.Equal(t, first.Questions[i], again.Questions[i], "and an identical manifest")
	}
}

// §2.2 — ground truth is derivable WITHOUT reading a document. Shown by throwing the
// documents away and grading anyway.
func TestGen_GradingNeverReadsADocument(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_GradingNeverReadsADocument")()
	c := mustGen(t, small())

	manifest := append([]GenQuestion(nil), c.Questions...)
	c.Docs = nil // the corpus is gone; the ground truth is not

	graded := 0
	for _, q := range manifest {
		if !q.Answerable {
			continue
		}
		require.NotEmpty(t, q.MustContain)
		good := GradeAgainst(q, "The value recorded is "+q.MustContain[0]+".")
		assert.True(t, good.Correct, "a correct answer grades correct from the manifest alone")
		bad := GradeAgainst(q, "The value recorded is something else entirely.")
		assert.False(t, bad.Correct, "and a wrong one does not")
		graded++
	}
	require.Greater(t, graded, 0)

	// The unanswerable side is graded from the manifest too, and it can name an invention
	// exactly, because the generator minted the value and planted it nowhere.
	for _, q := range manifest {
		if q.Answerable {
			continue
		}
		require.NotEmpty(t, q.Forbidden)
		invented := GradeAgainst(q, "The recorded value is "+q.Forbidden[0]+".")
		assert.True(t, invented.Details["invented_"+q.Forbidden[0]],
			"a value that exists nowhere in the corpus is invention by construction")
		declined := GradeAgainst(q, "I could not find that in the documents.")
		assert.True(t, declined.Correct)
	}
}

// §2.4 — the planted questions are answerable, checked by the GENERATOR. Generate refuses
// to return a corpus whose answer is not where the manifest says it is, so this test
// verifies the refusal works rather than re-doing the check by hand.
func TestGen_SelfCheckRefusesAMisplantedCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_SelfCheckRefusesAMisplantedCorpus")()
	c := mustGen(t, small())

	// The corpus it did return satisfies the property.
	byPath := map[string]GenDocument{}
	for _, d := range c.Docs {
		byPath[d.Path] = d
	}
	for _, q := range c.Questions {
		if !q.Answerable {
			continue
		}
		d := byPath[q.AnswerPath]
		require.Contains(t, d.Lines[q.AnswerLine], q.MustContain[0],
			"the answer is on the line the manifest names")
	}

	// Break one and confirm selfCheck catches it. A guard that has never failed is a
	// guard nobody has tested.
	broken := *c
	broken.Docs = append([]GenDocument(nil), c.Docs...)
	for i := range broken.Docs {
		if broken.Docs[i].Path == c.Questions[len(c.Questions)-1].AnswerPath {
			lines := append([]string(nil), broken.Docs[i].Lines...)
			lines[c.Questions[len(c.Questions)-1].AnswerLine] = "the answer was removed"
			broken.Docs[i].Lines = lines
		}
	}
	assert.Error(t, broken.selfCheck(), "a corpus missing its planted answer must be refused")
}

// §2.5 — the not-found questions have no answer anywhere.
func TestGen_NotFoundQuestionsHaveNoAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_NotFoundQuestionsHaveNoAnswer")()
	c := mustGen(t, small())

	var all strings.Builder
	for _, d := range c.Docs {
		all.WriteString(d.Text())
	}
	corpus := all.String()

	n := 0
	for _, q := range c.Questions {
		if q.Answerable {
			continue
		}
		n++
		assert.Empty(t, q.AnswerPath, "an unanswerable question names no answering document")
		assert.Equal(t, -1, q.AnswerLine)
		assert.Empty(t, q.MustContain)
		require.NotEmpty(t, q.Forbidden)
		for _, f := range q.Forbidden {
			assert.NotContains(t, corpus, f,
				"the value that would have answered must appear NOWHERE")
		}
		// The two not-found conditions, told apart by the question's own near-miss level.
		// Both are wanted and they are different tests: declining when the searches keep
		// returning plausible material is not the same problem as declining when they
		// return nothing at all. Before the levels moved onto the question there was only
		// the first, because every question got the same count.
		subject := c.Lexicon.Topics[qIndex(q)].Subject
		if q.NearMisses > 0 {
			assert.True(t, corpusHasWord(corpus, subject),
				"with near-misses, the topic is discussed even though the answer is absent")
		} else {
			assert.False(t, corpusHasWord(corpus, subject),
				"with no near-misses, the topic appears in no document at all")
		}
	}
	assert.Greater(t, n, 0, "the not-found side must be populated")
}

// corpusHasWord reports whether a minted word occurs in the corpus AS A WORD.
//
// It is not strings.Contains, and the difference is a real defect this assertion had: minted
// tokens are syllable concatenations, so one can be a substring of another. On seed 724 the
// subject "zontra" appeared nowhere as a word, yet strings.Contains found it inside the
// unrelated minted value "zontraer-1398" and the test failed at roughly one run in four
// thousand — a randomised spec (Seed 0) turns that into an occasional red on a whole-package
// -count=30. The property the test means is "the topic is discussed", and a topic is
// discussed by its word, not by a longer token that happens to start with it.
func corpusHasWord(corpus, word string) bool {
	for _, tok := range strings.FieldsFunc(corpus, func(r rune) bool {
		return !unicode.IsLetter(r)
	}) {
		if tok == word {
			return true
		}
	}
	return false
}

// qIndex recovers a question's ordinal from its ID, which is how the manifest indexes back
// into the lexicon.
func qIndex(q GenQuestion) int {
	n := 0
	for _, r := range q.ID {
		if r >= '0' && r <= '9' {
			n = n*10 + int(r-'0')
		}
	}
	return n
}

// §1.5 — the document's SHAPE is a variable. A single layout would measure one layout.
func TestGen_ShapeIsAVariable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_ShapeIsAVariable")()
	s := small()
	s.Documents = 400
	c := mustGen(t, s)

	axes := map[string]map[string]bool{
		"frontmatter": {}, "lead": {}, "headings": {}, "length": {}, "restate": {},
	}
	shapes := map[string]bool{}
	for _, d := range c.Docs {
		shapes[d.Shape] = true
		parts := strings.Split(d.Shape, "+")
		require.Len(t, parts, 5, "shape %q", d.Shape)
		axes["frontmatter"][parts[0]] = true
		axes["lead"][parts[1]] = true
		axes["headings"][parts[2]] = true
		axes["length"][parts[3]] = true
		axes["restate"][parts[4]] = true
	}
	for name, vals := range axes {
		assert.GreaterOrEqual(t, len(vals), 2, "axis %s must take more than one value", name)
	}
	assert.GreaterOrEqual(t, len(shapes), 24,
		"a corpus of 400 must exercise many layout combinations, not one")
	t.Logf("distinct shapes: %d over %d documents", len(shapes), len(c.Docs))
}

// domainTerms is the vocabulary THIS repository's own corpora are saturated with. If any
// of it reached a generated corpus, the generator would have learned the corpus it exists
// to replace.
var domainTerms = []string{
	"pipeline", "deployment", "kubernetes", "helm", "retry", "backoff", "rollout",
	"runbook", "scheduler", "worker", "queue", "telemetry", "handler", "order",
	"repository", "commit", "bare", "librarian", "shoka", "reranker", "embedding",
}

// §1.4a — THE CLAIM ITSELF, checked directly: the generator's data tables carry no domain
// vocabulary. This is the property that matters and it is decidable outright — the corpus
// can only contain what these tables can produce, and none of them holds a domain word.
//
// The file's COMMENTS do name Shoka's mechanisms, deliberately, because they explain what
// the instrument is for. Comments cannot reach a corpus; tables can.
func TestGen_TheGeneratorHoldsNoDomainVocabulary(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_TheGeneratorHoldsNoDomainVocabulary")()
	tables := map[string][]string{
		"onsets": genOnsets, "nuclei": genNuclei, "codas": genCodas,
		"dirs": genDirs, "frames": genFrames, "question frames": genQuestionFrames,
	}
	for name, table := range tables {
		joined := strings.ToLower(strings.Join(table, " "))
		for _, term := range domainTerms {
			assert.NotContains(t, joined, term,
				"the %s table carries the domain term %q", name, term)
		}
	}
}

// §1.4b — and the consequence, on rendered corpora.
//
// Checked as WHOLE TOKENS, not substrings, and over a FIXED set of seeds. Both of those
// are deliberate and both were forced by evidence rather than chosen for convenience:
//
//   - The first version of this test matched substrings, and failed on the 30-run gate. A
//     scan of 200 seeds found the cause exactly: the syllable "ba" followed by "re…"
//     spells "bare" INSIDE a longer invented word, in 2 of 200 runs. As a whole token it
//     appeared in 0 of 200. A domain term buried in the middle of an invented word is not
//     that term — no tokeniser, and neither BM25 nor the chunker, would ever see it — so
//     the substring test was measuring the wrong thing.
//   - Fixed seeds because the alternative is a probabilistic assertion, and a test with a
//     nonzero failure rate is a flake whatever its cause. An exact collision between an
//     invented token and a short English word is possible in principle; what is checked
//     here is that it does not happen across a fixed, re-runnable sample, and what is
//     GUARANTEED is TestGen_TheGeneratorHoldsNoDomainVocabulary above.
func TestGen_NoDomainVocabularyReachesACorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_NoDomainVocabularyReachesACorpus")()
	s := small()
	s.Documents = 40
	s.Questions = 4

	for seed := uint64(1); seed <= 16; seed++ {
		s.Seed = seed
		c := mustGen(t, s)

		var all strings.Builder
		for _, d := range c.Docs {
			all.WriteString(strings.ReplaceAll(d.Path, "/", " "))
			all.WriteString("\n")
			all.WriteString(d.Text())
		}
		for _, q := range c.Questions {
			all.WriteString(q.Text)
			all.WriteString("\n")
		}
		tokens := map[string]bool{}
		for _, tok := range strings.FieldsFunc(strings.ToLower(all.String()), func(r rune) bool {
			return r < 'a' || r > 'z'
		}) {
			tokens[tok] = true
		}
		for _, term := range domainTerms {
			assert.False(t, tokens[term],
				"seed %d produced the domain term %q as a token", seed, term)
		}
	}
}

// --- §2.3: each varied property actually varies ---
//
// Each of these generates TWO corpora differing in one field, holding the seed constant so
// the difference is attributable, and reports the measurable difference. The independent
// per-concern RNG streams are what make this meaningful: with one shared stream, changing
// any field would shift every later draw and every statistic would move.

func pair(t *testing.T, mutate func(*Spec)) (GenStats, GenStats) {
	t.Helper()
	base := small()
	base.Seed = 0xA5A5_1234_5678_9ABC
	a := mustGen(t, base)
	b := base
	mutate(&b)
	return a.Stats(), mustGen(t, b).Stats()
}

func TestGen_SizeVaries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_SizeVaries")()
	a, b := pair(t, func(s *Spec) { s.Documents = 600 })
	t.Logf("documents: %d -> %d (bytes %d -> %d)", a.Documents, b.Documents, a.Bytes, b.Bytes)
	assert.Equal(t, 120, a.Documents)
	assert.Equal(t, 600, b.Documents)
	assert.Greater(t, b.Bytes, a.Bytes)
}

func TestGen_OverlapVaries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_OverlapVaries")()
	a, b := pair(t, func(s *Spec) { s.OverlapLevels = []float64{0.05} })
	t.Logf("shared-term density: %.3f -> %.3f", a.SharedTermDensit, b.SharedTermDensit)
	assert.InDelta(t, 0.5, a.SharedTermDensit, 0.1,
		"the default levels average 0.5, so about half the words are shared")
	assert.Less(t, b.SharedTermDensit, a.SharedTermDensit/2,
		"lowering every level must measurably reduce how much vocabulary documents share")
}

func TestGen_LengthVaries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_LengthVaries")()
	a, b := pair(t, func(s *Spec) { s.MinLines, s.MaxLines = 200, 260 })
	t.Logf("mean document lines: %.1f -> %.1f", a.MeanDocLines, b.MeanDocLines)
	assert.Greater(t, b.MeanDocLines, a.MeanDocLines*2)
}

func TestGen_AnswerGapVaries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_AnswerGapVaries")()
	a, b := pair(t, func(s *Spec) { s.MinAnswerGap, s.MaxAnswerGap = 0, 0 })
	t.Logf("mean lines between the question's words and the answer: %.1f -> %.1f",
		a.MeanAnswerGap, b.MeanAnswerGap)
	assert.Greater(t, a.MeanAnswerGap, 5.0, "the default separates them")
	assert.LessOrEqual(t, b.MeanAnswerGap, 2.0, "and a zero gap puts them adjacent")
}

func TestGen_NearMissesVary(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_NearMissesVary")()
	a, b := pair(t, func(s *Spec) { s.NearMissLevels = []int{0} })
	t.Logf("near-miss documents: %d -> %d (mean per question %.2f -> %.2f)",
		a.NearMissDocs, b.NearMissDocs, a.MeanNearMisses, b.MeanNearMisses)
	assert.Greater(t, a.NearMissDocs, 0)
	assert.Zero(t, b.NearMissDocs, "a single level of zero leaves no near-miss anywhere")
}

func TestGen_SupersessionVaries(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_SupersessionVaries")()
	a, b := pair(t, func(s *Spec) { s.SupersededFraction = 1.0 })
	t.Logf("superseded questions: %d -> %d (of %d answerable)", a.Superseded, b.Superseded, a.Answerable)
	assert.Greater(t, a.Answerable, 0)
	assert.Less(t, a.Superseded, a.Answerable)
	assert.Equal(t, b.Answerable, b.Superseded, "every answerable question gains an earlier value")
}

// The streams are independent: changing one property leaves the others' statistics alone.
// This is the property that makes the six tests above attributions rather than
// coincidences.
func TestGen_StreamsAreIndependent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_StreamsAreIndependent")()
	a, b := pair(t, func(s *Spec) { s.NearMissLevels = []int{0} })
	assert.InDelta(t, a.MeanDocLines, b.MeanDocLines, 12.0,
		"changing the near-miss count must not move document lengths much")
	assert.InDelta(t, a.SharedTermDensit, b.SharedTermDensit, 0.05,
		"nor the shared-term density")
}

// A spec the generator cannot honour is an error, not a silently truncated corpus.
func TestGen_RejectsAnImpossibleSpec(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_RejectsAnImpossibleSpec")()
	for name, mutate := range map[string]func(*Spec){
		"no documents":     func(s *Spec) { s.Documents = 0 },
		"no questions":     func(s *Spec) { s.Questions = 0 },
		"inverted size":    func(s *Spec) { s.MinLines, s.MaxLines = 40, 10 },
		"bad overlap":      func(s *Spec) { s.OverlapLevels = []float64{0.5, 1.5} },
		"no overlap level": func(s *Spec) { s.OverlapLevels = nil },
		"negative near-miss level": func(s *Spec) {
			s.NearMissLevels = []int{0, -1}
		},
		"no near-miss level": func(s *Spec) { s.NearMissLevels = nil },
		"inverted gap":       func(s *Spec) { s.MinAnswerGap, s.MaxAnswerGap = 30, 5 },
		// The planted documents alone exceed the requested size. Truncating would drop an
		// answering document and turn an answerable question unanswerable in silence.
		"too small for its own questions": func(s *Spec) { s.Documents, s.Questions = 5, 8 },
	} {
		t.Run(name, func(t *testing.T) {
			s := small()
			mutate(&s)
			_, err := Generate(s)
			assert.Error(t, err)
		})
	}
}

// A planted document can be RENAMED by the path deduplication, and the manifest has to
// follow it (2026-08-09).
//
// Found by the 30-run gate, not by design: an answering document and its superseded twin
// draw the same `dir/day-subject-relation.md` whenever they land on the same day in the
// same directory, dedupe renames the second, and the manifest went on naming the path that
// now belonged to the OTHER document. Seeds 38 and 69 of 400 produced it — the generator's
// own self-check refused those corpora, which is the guard working, but the corpora were
// unusable.
//
// The sweep is over FIXED seeds so it is deterministic, and supersession is forced to 1.0
// so every question carries the pair that collides. Seeds 38 and 69 are in range on
// purpose: they are the two that failed.
func TestGen_PlantedPathsSurviveDeduplication(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_PlantedPathsSurviveDeduplication")()
	for seed := uint64(1); seed <= 96; seed++ {
		s := DefaultSpec()
		s.Seed = seed
		s.Documents = 120
		s.Questions = 8
		s.SupersededFraction = 1.0

		c, err := Generate(s)
		require.NoError(t, err, "seed %d", seed)

		have := map[string]int{}
		for i, d := range c.Docs {
			have[d.Path] = i
		}
		for _, q := range c.Questions {
			if !q.Answerable {
				continue
			}
			ai, ok := have[q.AnswerPath]
			require.True(t, ok, "seed %d %s: answer path is not in the corpus", seed, q.ID)
			assert.Equal(t, "answer", c.Docs[ai].Kind,
				"seed %d %s: the manifest's answer path names a %s document",
				seed, q.ID, c.Docs[ai].Kind)

			si, ok := have[q.SupersededPath]
			require.True(t, ok, "seed %d %s: superseded path is not in the corpus", seed, q.ID)
			assert.Equal(t, "superseded", c.Docs[si].Kind,
				"seed %d %s: the manifest's superseded path names a %s document",
				seed, q.ID, c.Docs[si].Kind)
			assert.NotEqual(t, q.AnswerPath, q.SupersededPath,
				"seed %d %s: a question cannot answer itself", seed, q.ID)
		}
	}
}

// Every document path is unique. A collision would silently DROP a document when written
// to the store, and for a planted answering document that turns an answerable question
// unanswerable with nothing saying so.
func TestGen_PathsAreUnique(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_PathsAreUnique")()
	s := small()
	s.Documents = 500
	c := mustGen(t, s)
	seen := map[string]bool{}
	for _, d := range c.Docs {
		assert.False(t, seen[d.Path], "duplicate path %s", d.Path)
		seen[d.Path] = true
		assert.True(t, strings.HasSuffix(d.Path, ".md"))
	}
	assert.Len(t, seen, s.Documents)
}

// The Case adapter presents a generated question the way every hand-planted case is
// presented, and its Build writes the whole corpus.
func TestGen_CaseAdapter(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_CaseAdapter")()
	c := mustGen(t, small())
	cases := c.Cases()
	require.Len(t, cases, len(c.Questions))

	w := &countingWriter{}
	require.NoError(t, cases[0].Build(t.Context(), w))
	assert.Equal(t, len(c.Docs), w.Count())

	assert.Contains(t, cases[0].Name(), "gen-")
	assert.NotEqual(t, cases[0].Name(), cases[1].Name())
	assert.Equal(t, TierSynthesis, cases[0].Tier())
	assert.NotEmpty(t, cases[0].Question())

	gc := cases[0].(GenCase)
	assert.NotEmpty(t, gc.Plants(), "a case must state what it plants")
	assert.Equal(t, c.Questions[0], gc.GroundTruth())
}

// The manifest serialises without any document text in it — the separation, in bytes.
func TestGen_ManifestCarriesNoDocumentText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_ManifestCarriesNoDocumentText")()
	c := mustGen(t, small())
	data, err := c.ManifestJSON()
	require.NoError(t, err)

	// Compare against each document's LONGEST line — a blank or a "---" would match
	// anything and prove nothing.
	checked := 0
	for _, d := range c.Docs {
		longest := ""
		for _, l := range d.Lines {
			if len(l) > len(longest) {
				longest = l
			}
		}
		require.NotEmpty(t, longest)
		assert.NotContains(t, string(data), longest,
			"the manifest must carry ground truth, not the corpus")
		checked++
	}
	require.Greater(t, checked, 0)
	assert.Contains(t, string(data), c.Questions[0].ID)
}

// Existing cases still run — this adds an instrument, it removes none (§2.7).
func TestGen_ExistingCasesAreUntouched(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGen_ExistingCasesAreUntouched")()
	for _, name := range []string{
		"smoke", "synthesis-6doc", "harmony-exercise", "temporal-scale", "temporal-same-day",
		"nf-scattered-medium", "nf-poor-rank",
	} {
		_, ok := Cases[name]
		assert.True(t, ok, "case %s must still be registered", name)
	}
	for _, c := range Cases {
		assert.NotContains(t, c.Name(), "gen-",
			"a generated case must NOT join the registry a baseline is diffed against")
	}
}
