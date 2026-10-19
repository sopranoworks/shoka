package libbench

import (
	"context"
	"fmt"
	"hash/fnv"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/search"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// A land per ranking stage, each posing that stage's own question, each VERIFIED
// before any stage result is measured — the rule the road report states
// (reports/2026-08-24-the-road-to-the-spread.md): a negative result about a stage is
// only worth what the fixture is worth, and the fixture is checked first, on what the
// question actually retrieves, not on the corpus at large.
//
// The arithmetic itself — the objective's argmax step by step, every fused score's
// reciprocal-rank sum, the judge's score order over the pool — is held beside the
// stages (pkg/search/stages_arithmetic_test.go), where the halves and
// the pools are visible. What these lands hold is the part no hand case can: that the
// generator can pose each stage's question in a corpus, that the property is there
// before anything is concluded, and — where the door exposes the stage's effect —
// that the effect follows the definition through the real path.

// landEmbed is the pin's own offline embedder over a whole text, for the
// verification-side measurements (pairwise document cosines). It is the same
// embedder the index is built with, so the verification measures the space the
// stages actually ran in.
func landEmbed(t *testing.T, text string) *vector.EvaluationVector {
	t.Helper()
	v, err := spreadTFEmbedder{dims: 256}.Embed(context.Background(), text)
	require.NoError(t, err)
	return v
}

func landCos(t *testing.T, a, b *vector.EvaluationVector) float64 {
	t.Helper()
	c, err := vector.Cosine(a, b)
	require.NoError(t, err)
	return c
}

// stageLand generates one corpus for these pins at a stated seed, applies the
// caller's shape, lets the caller plant documents beside the generated ones, and
// indexes it with the pin's offline embedder.
func stageLand(t *testing.T, seed uint64, shape func(*Spec), plant func(*GenCorpus)) (*indexedCorpus, GenQuestion, *GenCorpus) {
	t.Helper()
	spec := DefaultSpec()
	spec.Seed = seed
	spec.Questions = 1
	spec.NotFoundFraction = 0
	spec.SupersededFraction = 0
	spec.OverlapLevels = []float64{0}
	spec.NearMissLevels = []int{0}
	shape(&spec)
	corpus, err := Generate(spec)
	require.NoError(t, err)
	require.Len(t, corpus.Questions, 1)
	require.True(t, corpus.Questions[0].Answerable)
	if plant != nil {
		plant(corpus)
	}
	cfg := Config{Vector: true, EmbedModel: "pin-tf-256"}
	ic, err := buildIndexedCorpus(context.Background(), cfg, corpus,
		nil, llm.Embedder(spreadTFEmbedder{dims: 256}), 5*time.Minute, nil)
	require.NoError(t, err)
	t.Cleanup(ic.Close)
	return ic, corpus.Questions[0], corpus
}

// docText finds a document's full text in the manifest, for the verification-side
// embeddings.
func docText(t *testing.T, corpus *GenCorpus, path string) string {
	t.Helper()
	for _, d := range corpus.Docs {
		if d.Path == path {
			return d.Text()
		}
	}
	t.Fatalf("retrieved path %q is not in the manifest", path)
	return ""
}

// plantDoc appends one hand-planted document to a generated corpus, deterministic
// like everything around it: a stated path, lines the test states, and a commit time
// copied from a generated document so the corpus's clock stays the generator's.
func plantDoc(corpus *GenCorpus, path string, lines []string) {
	corpus.Docs = append(corpus.Docs, GenDocument{
		Path:  path,
		Kind:  "filler",
		Time:  corpus.Docs[0].Time,
		Lines: lines,
	})
}

// alienWords is a fixed pool of words no generated vocabulary contains (the
// generator mints from its own syllable tables; these are stated here), used to give
// a planted document mass that is neither the question's nor any topic's.
var alienWords = []string{
	"vexquill", "brontlepad", "snurfwick", "glimmerdap", "quozzleben", "fritherloam",
	"dapplegurn", "wintquell", "sombrelick", "crastenfow", "peldrunia", "moxtravane",
	"jorbelquist", "flennomarsh", "gruttlebine", "swaddleknot", "yarrowplint", "oskitrell",
	"dwimberlash", "cravenmoss", "tunkerbelt", "plimsofern", "quandrelbit", "hexlowick",
	"barnstiquel", "fervidknoll", "sagemorrow", "twindleburr", "ashgrovelin", "pemberwick",
	"corvantrel", "duskmallow", "eldritchbay", "fenwickmoor", "gorsehollow", "hintersedge",
	"ivorydell", "junipergale", "kestrelford", "lanternwood",
}

// questionContentWords is the question's tokens as the pin's embedder reads them —
// lowercased, trimmed, length ≥ 3 — which is also a superset of what the term
// retrieval can match on. A planted document that must be term-favoured repeats one
// of the minted ones; one that must carry no term signal contains none of them.
func questionContentWords(text string) []string {
	var out []string
	for _, w := range strings.Fields(strings.ToLower(text)) {
		w = strings.Trim(w, ".,;:!?#*-—()[]`'\"")
		if len(w) >= 3 {
			out = append(out, w)
		}
	}
	return out
}

// topicWords is the question's minted subject and relation — read from the
// manifest, off the answering document's topic, the way anything else reads the
// manifest. They are the question's content terms: what a term-stuffing decoy
// repeats, and what a document that must carry no term signal avoids.
func topicWords(t *testing.T, c *GenCorpus) (subject, relation string) {
	t.Helper()
	for _, d := range c.Docs {
		if d.Path == c.Questions[0].AnswerPath {
			topic := c.Lexicon.Topics[d.Topic]
			return topic.Subject, topic.Relation
		}
	}
	t.Fatal("the answering document is not in the manifest")
	return "", ""
}

// TestStageLand_MMR_TheTradeoffIsLiveInWhatTheQuestionRetrieves is Land A's
// verification: the property Land A must have for MMR's question to be posed at all,
// measured on what the question retrieves and quoted BEFORE any conclusion about the
// stage is drawn anywhere.
//
// The property, from the objective λ·rel − (1−λ)·max-sim: it decides only where the
// similarity term is comparable to the relevance term. At cosine 0.999 every λ
// declines; at 0.4 none does. So the land must put, IN THE RETRIEVED SET:
//   - near-duplicate pairs whose mutual similarity sits in a live band — high enough
//     to carry a penalty, not so high that the case is degenerate;
//   - enough relevance spread that a diverse candidate can overtake a redundant one.
//
// Both are measured here in the pin's own embedding space (the space the stages ran
// in), and the "can overtake" claim is demonstrated as arithmetic on the measured
// values, at the shipped lambda (derive.go's mmrLambda, 0.7 — the shipped
// configuration referenced, not a number measured here).
func TestStageLand_MMR_TheTradeoffIsLiveInWhatTheQuestionRetrieves(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStageLand_MMR_TheTradeoffIsLiveInWhatTheQuestionRetrieves")()
	ic, q, corpus := stageLand(t, 0x57A6E001, func(s *Spec) {
		s.Documents = 24
		s.NearMissLevels = []int{4}
		s.MinLines, s.MaxLines = 40, 40
		s.AnswerDupLevels = []int{6}
		s.AnswerDupSimilarity = 0.6
	}, nil)

	res, err := ic.store.SearchFilesHybrid(context.Background(), genRunNS, genRunProject, q.Text, "content", 10, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded)
	require.GreaterOrEqual(t, len(res.Matches), 6, "the land's question retrieves a set worth measuring")

	// The retrieved set's relevance spread, from the door's own instrument.
	rels := map[string]float64{}
	minRel, maxRel := 1.0, 0.0
	for _, m := range res.Matches {
		require.NotNil(t, m.Similarity, "every retrieved row carries the meaning instrument's number: %s", m.Path)
		rels[m.Path] = *m.Similarity
		if *m.Similarity < minRel {
			minRel = *m.Similarity
		}
		if *m.Similarity > maxRel {
			maxRel = *m.Similarity
		}
	}

	// The retrieved set's pairwise similarity distribution, in the pin's own space.
	vecs := map[string]*vector.EvaluationVector{}
	for _, m := range res.Matches {
		vecs[m.Path] = landEmbed(t, docText(t, corpus, m.Path))
	}
	var pairs []float64
	live, saturated := 0, 0
	for i := 0; i < len(res.Matches); i++ {
		for j := i + 1; j < len(res.Matches); j++ {
			c := landCos(t, vecs[res.Matches[i].Path], vecs[res.Matches[j].Path])
			pairs = append(pairs, c)
			if c >= 0.50 && c <= 0.97 {
				live++
			}
			if c >= 0.995 {
				saturated++
			}
		}
	}
	sort.Float64s(pairs)
	t.Logf("MMR land: %d retrieved rows, relevance [%.4f, %.4f] (spread %.4f); pairwise cosine min=%.4f med=%.4f max=%.4f; %d/%d pairs in the [0.50,0.97] band, %d at >=0.995",
		len(res.Matches), minRel, maxRel, maxRel-minRel,
		pairs[0], pairs[len(pairs)/2], pairs[len(pairs)-1], live, len(pairs), saturated)

	// The verification the stage result depends on. If any of these fails, the land
	// is not built yet — fix the generator or the shape, never the assertion.
	require.GreaterOrEqual(t, live, 3,
		"the retrieved set holds near-duplicate pairs whose similarity sits where the tradeoff is live")
	require.Zero(t, saturated,
		"no retrieved pair is degenerate (>=0.995): at that similarity every lambda declines and the land poses nothing")
	require.Greater(t, maxRel-minRel, 0.05,
		"the retrieved set carries relevance spread for a diverse candidate to overtake with")

	// The overtaking, as arithmetic on the measured values: after the top pick,
	// there is a pair where the LESS relevant candidate wins the objective at the
	// shipped lambda — the tradeoff decides, on this material.
	const lambda = 0.7 // derive.go's shipped mmrLambda, referenced not measured
	top := res.Matches[0].Path
	for _, m := range res.Matches[1:] {
		require.Greater(t, rels[top], rels[m.Path]-1e-12, "the door's first row is the meaning instrument's top here")
	}
	found := false
	for i := 1; i < len(res.Matches) && !found; i++ {
		for j := 1; j < len(res.Matches) && !found; j++ {
			u, v := res.Matches[i].Path, res.Matches[j].Path
			if u == v || rels[u] <= rels[v] {
				continue
			}
			su := lambda*rels[u] - (1-lambda)*landCos(t, vecs[u], vecs[top])
			sv := lambda*rels[v] - (1-lambda)*landCos(t, vecs[v], vecs[top])
			if sv > su {
				t.Logf("MMR land: %s (rel %.4f, sim-to-top %.4f, objective %.4f) is overtaken by %s (rel %.4f, sim-to-top %.4f, objective %.4f)",
					u, rels[u], landCos(t, vecs[u], vecs[top]), su,
					v, rels[v], landCos(t, vecs[v], vecs[top]), sv)
				found = true
			}
		}
	}
	require.True(t, found,
		"a diverse candidate overtakes a more relevant redundant one at the shipped lambda — the band is live, not decorative")
}

// TestStageLand_RRF_TheHalvesDisagreeAndBothReachTheRows is Land B: the term half
// and the meaning half must rank the same documents DIFFERENTLY, or the fusion has
// no question to answer.
//
// The land plants, beside a generated corpus: a decoy that stuffs one minted
// question term into alien text — strongly term-matched, meaning-weak — while the
// answering document stays meaning-strong. The disagreement is verified from the
// door's own two instruments (each row's `lexical` and `similarity`), quoted per
// document, BEFORE the stage-level fact is asserted: that the fused answer holds
// both sides of the disagreement — neither instrument's favourite shadows the
// other's. The fused SCORES are not a wire fact; their arithmetic is held where the
// halves are visible (stages_arithmetic_test.go).
func TestStageLand_RRF_TheHalvesDisagreeAndBothReachTheRows(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStageLand_RRF_TheHalvesDisagreeAndBothReachTheRows")()
	var stuffed = "plants/2026-06-01-stuffed-decoy.md"
	var meaning = "plants/2026-06-05-meaning-sibling.md"
	ic, q, _ := stageLand(t, 0x57A6E002, func(s *Spec) {
		s.Documents = 12
		s.NearMissLevels = []int{3}
		s.MinLines, s.MaxLines = 12, 12
	}, func(c *GenCorpus) {
		// Both minted question terms plus ONE rare frame word from the question,
		// repeated in a short document and diluted with alien mass. BM25's
		// term-frequency saturation means the matched-term COUNT and the length
		// normalization carry its score, while the cosine — which follows the
		// token distribution, dominated by the question's frame — stays low: the
		// document lexically matches strongly and means something else.
		subject, relation := topicWords(t, c)
		frame := ""
		for _, w := range questionContentWords(c.Questions[0].Text) {
			if w != subject && w != relation && w != "the" {
				frame = w
				break
			}
		}
		lines := []string{subject + " " + relation + " " + frame + " " + strings.Join(alienWords[0:6], " ")}
		for i := 1; i < 6; i++ {
			lines = append(lines, subject+" "+relation+" "+strings.Join(alienWords[i*6:i*6+6], " "))
		}
		plantDoc(c, stuffed, lines)

		// The REVERSE side: a document whose one small section carries the
		// question's LOW-IDF mass — "the", which dominates the question's token
		// distribution and so the cosine, and is worth nothing to BM25 — plus
		// the subject alone. The meaning instrument scores the BEST PART, so its
		// similarity is that section's; the term instrument scores the WHOLE
		// document, where one matched content term is drowned by thirty alien
		// lines and the length normalization. The same numbers, scoped
		// differently, is what decouples the two instruments here; under a
		// term-frequency embedder nothing else does.
		var echoWords []string
		for _, w := range questionContentWords(c.Questions[0].Text) {
			if w == "the" || w == subject {
				echoWords = append(echoWords, w)
			}
		}
		echo := strings.Join(echoWords, " ")
		mlines := []string{"# " + alienWords[36] + " register"}
		for i := 0; i < 10; i++ {
			mlines = append(mlines, strings.Join(alienWords[i*3:i*3+3], " "))
		}
		mlines = append(mlines, "# "+alienWords[37]+" echo", echo, echo, echo)
		mlines = append(mlines, "# "+alienWords[38]+" appendix")
		for i := 0; i < 10; i++ {
			mlines = append(mlines, strings.Join(alienWords[9+i*3:9+i*3+3], " "))
		}
		plantDoc(c, meaning, mlines)
	})

	res, err := ic.store.SearchFilesHybrid(context.Background(), genRunNS, genRunProject, q.Text, "content", 12, "", "")
	require.NoError(t, err)
	require.False(t, res.Degraded)

	byPath := map[string]storage.SearchMatch{}
	for _, m := range res.Matches {
		byPath[m.Path] = m
		lex, sim := -1.0, -1.0
		if m.Lexical != nil {
			lex = *m.Lexical
		}
		if m.Similarity != nil {
			sim = *m.Similarity
		}
		t.Logf("RRF land row: %-46s lexical=%.4f similarity=%.4f match=%s", m.Path, lex, sim, m.Match)
	}

	// Verify the disagreement BEFORE asserting anything about the fusion: the two
	// instruments invert on the planted pair. A land where the halves agree poses
	// no question.
	dec, inRows := byPath[stuffed]
	require.True(t, inRows, "the term-favoured decoy is retrieved at all")
	mea, inRows := byPath[meaning]
	require.True(t, inRows, "the meaning-favoured sibling is retrieved at all")
	require.NotNil(t, dec.Lexical, "the decoy is term-matched")
	require.NotNil(t, mea.Lexical, "the sibling is term-matched too — weakly, over its whole length")
	require.NotNil(t, dec.Similarity)
	require.NotNil(t, mea.Similarity)
	require.Greater(t, *dec.Lexical, *mea.Lexical,
		"the term instrument favours the decoy: repeated terms in a short document against the same terms drowned in a long one")
	require.Greater(t, *mea.Similarity, *dec.Similarity,
		"the meaning instrument favours the sibling: its best part sits at the question's own distribution, the decoy's mass is alien")
	t.Logf("RRF land: instruments invert on the planted pair — decoy lexical %.4f > sibling %.4f, sibling similarity %.4f > decoy %.4f",
		*dec.Lexical, *mea.Lexical, *mea.Similarity, *dec.Similarity)

	// The stage-level fact the door exposes: the fusion is of BOTH — each
	// instrument's favourite reaches the rows, neither shadows the other.
	require.Contains(t, keysOf(res.Matches), stuffed, "the term half's favourite reaches the rows")
	require.Contains(t, keysOf(res.Matches), meaning, "the meaning half's favourite reaches the rows")
	require.Contains(t, keysOf(res.Matches), q.AnswerPath, "and the answering document is not lost between them")
}

func keysOf(ms []storage.SearchMatch) []string {
	out := make([]string, 0, len(ms))
	for _, m := range ms {
		out = append(out, m.Path)
	}
	return out
}

// recordingJudge is a deterministic judge: it records exactly what it was shown, and
// scores each passage by a stated rule — the answer value's presence dominates, and
// an FNV digest of the passage separates the rest — so the expected order is
// computable from its own record, and nothing about it changes between runs.
type recordingJudge struct {
	needle   string
	gotQuery string
	gotPass  []string
	scores   []float64
	calls    int
}

func (j *recordingJudge) Rerank(_ context.Context, query string, passages []string) ([]float64, error) {
	j.calls++
	j.gotQuery = query
	j.gotPass = append([]string{}, passages...)
	out := make([]float64, len(passages))
	for i, p := range passages {
		h := fnv.New32a()
		h.Write([]byte(p))
		out[i] = float64(h.Sum32()%1000) / 1000.0
		if strings.Contains(strings.ToLower(p), strings.ToLower(j.needle)) {
			out[i] += 10.0
		}
	}
	j.scores = append([]float64{}, out...)
	return out, nil
}

// TestStageLand_Rerank_TheJudgeMovesTheOrderItWasGiven is Land C: a retrieval order
// the judge must move — the answering document sits low, documents the retrieval
// favours do not answer — verified by quoting the no-judge order BEFORE the judge
// runs. Then a deterministic judge is installed through the exported seam
// (storage.SetRerankJudge — the seam the stage exists for, nil in the shipped
// server), and the answer out of the door is checked, position by position, against
// the rule the stage defines, applied to the scores the judge itself returned over
// the passages it was itself shown:
//
//	retrieval's order plus a bonus of one mean step for each place the judge raised
//	a candidate, ties to the lower fused place; place 1 cannot be passed.
//
// The land is sized so the pool covers every ranked candidate and the caller's
// limit cuts nothing: the whole permutation is then visible in the rows, and the
// expected order is computable with nothing hidden.
func TestStageLand_Rerank_TheJudgeMovesTheOrderItWasGiven(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStageLand_Rerank_TheJudgeMovesTheOrderItWasGiven")()
	ic, q, _ := stageLand(t, 0x57A6E003, func(s *Spec) {
		s.Documents = 10
		s.NearMissLevels = []int{4}
		// Six-line documents: the located passage the judge is shown is a bounded
		// window, and the land needs the answer VALUE inside the answering
		// document's passage — a short document holds its whole body in it.
		s.MinLines, s.MaxLines = 6, 6
		s.MinAnswerGap, s.MaxAnswerGap = 0, 0
	}, func(c *GenCorpus) {
		// Three decoys the RETRIEVAL must favour and that do NOT answer: their
		// mass is mostly the question's own minted terms, so both instruments
		// rank them high, and the answer value appears in none of them. This is
		// the land's whole point — the first-stage order is wrong.
		// Their token distribution mirrors the QUESTION's own — its content words
		// in its own proportions, frame and all — which is what both instruments
		// score highest: at the query's distribution on cosine, every term
		// matched on BM25, in a short document. One alien word apiece keeps the
		// three distinct, and the answer value appears in none of them.
		subject, _ := topicWords(t, c)
		echo := strings.Join(questionContentWords(c.Questions[0].Text), " ")
		for i := 0; i < 3; i++ {
			lines := make([]string, 0, 4)
			for l := 0; l < 4; l++ {
				lines = append(lines, echo+" "+alienWords[i])
			}
			plantDoc(c, fmt.Sprintf("plants/2026-06-0%d-%s-digest.md", i+2, subject), lines)
		}
	})

	const limit = 10
	// The retrieval order, BEFORE the judge exists: quoted, and the land is only
	// built when the answering document is not already first — a first-placed
	// answer poses the reranker nothing.
	before, err := ic.store.SearchFilesHybrid(context.Background(), genRunNS, genRunProject, q.Text, "content", limit, "", "")
	require.NoError(t, err)
	for _, m := range before.Matches {
		lex, sim := -1.0, -1.0
		if m.Lexical != nil {
			lex = *m.Lexical
		}
		if m.Similarity != nil {
			sim = *m.Similarity
		}
		t.Logf("rerank land row: %-50s lexical=%.4f similarity=%.4f match=%s", m.Path, lex, sim, m.Match)
	}
	pre := keysOf(before.Matches)
	posBefore := -1
	for i, p := range pre {
		if p == q.AnswerPath {
			posBefore = i
		}
	}
	t.Logf("rerank land: retrieval order before the judge = %v; answering document %q at index %d", pre, q.AnswerPath, posBefore)
	require.GreaterOrEqual(t, posBefore, 1,
		"the land poses the question only when the retrieval puts the answering document behind something that does not answer")
	require.LessOrEqual(t, len(pre), limit,
		"the land is sized so the limit cuts nothing and the whole permutation is visible")

	// The judge, installed through the stage's own seam. Its needle is the planted
	// answer value, which sits in the answering document's best part because the
	// land was generated at answer-gap zero.
	require.NotEmpty(t, q.MustContain)
	judge := &recordingJudge{needle: q.MustContain[0]}
	ic.store.SetRerankJudge(search.Sending(judge))
	defer ic.store.SetRerankJudge(nil)

	after, err := ic.store.SearchFilesHybrid(context.Background(), genRunNS, genRunProject, q.Text, "content", limit, "", "")
	require.NoError(t, err)
	got := keysOf(after.Matches)

	require.Equal(t, 1, judge.calls, "one search, one verdict")
	require.Len(t, judge.gotPass, len(pre),
		"the pool covers every ranked candidate here, so the judge was shown exactly the pre-judge order")

	// The expected order, from the judge's OWN record and the stage's rule — not
	// from anything this test knows about the corpus: retrieval's order plus a bonus of
	// one mean step per place the judge raised a candidate, in exact fractions.
	want := expectedByBonus(pre, judge.scores)
	require.Equal(t, want, got,
		"the order out of the door is the judge's score order over the set it was given, under the stage's rule, at every position")

	// And the move the land was built to require: the document that answers is raised
	// from where retrieval had it to the second place, which is as far as the stage lets a
	// raised candidate go — nothing passes the one at place 1 — because its passage, and
	// only its passage, carries the answer.
	require.Equal(t, q.AnswerPath, got[1],
		"the judge raised the answering document from index %d to just behind place 1", posBefore)
	require.NotEqual(t, q.AnswerPath, got[0], "and no further: place 1 is not passed")
	t.Logf("rerank land: order after the judge = %v", got)
}

// expectedByBonus is the stage's rule in exact fractions (pkg/search, byBonus), written
// here again by a different route so that a drift in the stage is a disagreement.
func expectedByBonus(pre []string, scores []float64) []string {
	p := len(scores)
	if p > len(pre) {
		p = len(pre)
	}
	if p < 2 {
		return append([]string{}, pre...)
	}
	// Exact fractions, 60 written as the literal on purpose: A(x)=1/(60+x+1), s the mean
	// step over the pool, score=A(f)+s*max(0,f-r), ties to the lower fused place.
	a := func(x int) *big.Rat { return big.NewRat(1, int64(60+x+1)) }
	s := new(big.Rat).Quo(new(big.Rat).Sub(a(0), a(p-1)), big.NewRat(int64(p-1), 1))
	score := make([]*big.Rat, p)
	for f := 0; f < p; f++ {
		r := 0
		for k := 0; k < p; k++ {
			if scores[k] > scores[f] || (scores[k] == scores[f] && k < f) {
				r++
			}
		}
		score[f] = a(f)
		if d := f - r; d > 0 {
			score[f].Add(score[f], new(big.Rat).Mul(s, big.NewRat(int64(d), 1)))
		}
	}
	idx := make([]int, p)
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(x, y int) bool { return score[idx[x]].Cmp(score[idx[y]]) > 0 })
	want := make([]string, 0, len(pre))
	for _, i := range idx {
		want = append(want, pre[i])
	}
	return append(want, pre[p:]...)
}
