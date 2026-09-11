package libbench

// Build once; tables, not git (2026-08-09).
//
// Three properties, each checked against the thing it is about rather than a proxy:
//
//  1. the librarian reads back exactly the times the generator chose — measured through the
//     real corpus adapter's real search path, not by inspecting the table;
//  2. a cached vector is the same vector, and the index built with the cache is the same
//     index — same spans, same scores, same order;
//  3. one build and one indexing pass however many questions and trials are asked.
//
// All hermetic: a real FSGitStorage, a deterministic embedder, a scripted client.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// --- deterministic backends ------------------------------------------------------------

// runnerEmbedder is a deterministic embedder that also counts what it was ASKED to compute,
// so "was this text embedded twice" is answerable.
type runnerEmbedder struct {
	dims int

	mu       sync.Mutex
	computed []string
}

func (e *runnerEmbedder) vector(text string) []float64 {
	v := make([]float64, e.dims)
	for i := range v {
		if i < len(text) {
			v[i] = float64(text[i]) / 255.0
		}
	}
	v[0] = float64(len(text)%251) / 251.0
	return v
}

func (e *runnerEmbedder) Embed(_ context.Context, text string) (*vector.EvaluationVector, error) {
	e.mu.Lock()
	e.computed = append(e.computed, text)
	e.mu.Unlock()
	return vector.New(e.vector(text))
}

func (e *runnerEmbedder) EmbedBatch(_ context.Context, texts []string) ([]*vector.EvaluationVector, error) {
	e.mu.Lock()
	e.computed = append(e.computed, texts...)
	e.mu.Unlock()
	out := make([]*vector.EvaluationVector, len(texts))
	for i, t := range texts {
		ev, err := vector.New(e.vector(t))
		if err != nil {
			return nil, err
		}
		out[i] = ev
	}
	return out, nil
}

func (e *runnerEmbedder) computedCount() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.computed)
}

// answeringClient replies in one step with the answer the question's manifest row names, so
// the runner's grading is exercised end to end rather than only its plumbing.
type answeringClient struct {
	byQuestion map[string]string

	mu    sync.Mutex
	calls int
}

func (c *answeringClient) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	c.mu.Lock()
	c.calls++
	c.mu.Unlock()

	question := ""
	for _, m := range p.Messages {
		if m.Role != llm.RoleUser {
			continue
		}
		for _, b := range m.Content {
			if b.Type == llm.BlockText && b.Text != "" {
				question = b.Text
			}
		}
	}
	answer := "I could not find that in the documents."
	for q, val := range c.byQuestion {
		if strings.Contains(question, q) {
			answer = "The recorded value is " + val + "."
			break
		}
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: answer}}}, nil
}

func (c *answeringClient) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// runnerSpec is small enough for the gate and still carries every planted shape.
func runnerSpec(seed uint64) Spec {
	s := DefaultSpec()
	s.Seed = seed
	s.Documents = 60
	s.Questions = 4
	s.MinLines, s.MaxLines = 8, 24
	return s
}

func clientFor(t *testing.T, c *GenCorpus) *answeringClient {
	t.Helper()
	m := map[string]string{}
	for _, q := range c.Questions {
		if q.Answerable {
			m[q.Text] = q.MustContain[0]
		}
	}
	return &answeringClient{byQuestion: m}
}

// --- §3: one build, one indexing pass ----------------------------------------------------

// THE PROPERTY THE RUNNER EXISTS FOR. Four questions at three trials is twelve asks, and it
// must still be one corpus written once and embedded once. If the corpus were rebuilt per
// trial these counts would be twelve times larger, so they are the property rather than a
// stand-in for it.
func TestGenRunner_OneBuildOneIndexHoweverManyTrials(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRunner_OneBuildOneIndexHoweverManyTrials")()
	spec := runnerSpec(0xB011D0)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	emb := &runnerEmbedder{dims: 8}
	cli := clientFor(t, corpus)

	const trials = 3
	rep, err := RunGenerated(t.Context(), runnerConfig(), spec, trials, GenRunOptions{
		Client: cli, Embedder: emb, IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
	})
	require.NoError(t, err)

	assert.Equal(t, 1, rep.Builds, "one corpus, generated once")
	assert.Equal(t, 1, rep.IndexPasses, "and indexed once")
	assert.Equal(t, len(corpus.Docs), rep.DocumentsWritten,
		"each document written exactly once, not once per trial")
	assert.Equal(t, len(corpus.Questions)*trials, len(rep.Rows),
		"one row per question per trial")

	// The embedder is the expensive half: it must have seen the corpus once. The extra
	// texts are the queries — the readiness probe and one chunk-filter/search embed per
	// ask — which scale with the ASKS, not with the corpus, and that is the distinction
	// that matters.
	assert.Less(t, emb.computedCount(), 2*rep.EmbedComputed,
		"the corpus was embedded once; only per-question query embeds are on top")
	assert.Greater(t, cli.callCount(), 0)
}

// The rows carry the grade AND the question's varied properties, so a result slices without
// re-deriving anything from the corpus.
func TestGenRunner_RowsCarryTheVariedProperties(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRunner_RowsCarryTheVariedProperties")()
	spec := runnerSpec(0x511CE)
	corpus, err := Generate(spec)
	require.NoError(t, err)
	byID := map[string]GenQuestion{}
	for _, q := range corpus.Questions {
		byID[q.ID] = q
	}

	rep, err := RunGenerated(t.Context(), runnerConfig(), spec, 2, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: &runnerEmbedder{dims: 8},
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
	})
	require.NoError(t, err)
	require.NotEmpty(t, rep.Rows)

	seenTrials := map[int]bool{}
	answerable, correct := 0, 0
	for _, row := range rep.Rows {
		q, ok := byID[row.QuestionID]
		require.True(t, ok, "row names a question that is not in the manifest: %s", row.QuestionID)
		seenTrials[row.Trial] = true
		assert.Equal(t, corpus.Seed, row.Seed)
		assert.Equal(t, q.Answerable, row.Answerable)
		assert.Equal(t, q.AnswerPath, row.AnswerPath)
		assert.Equal(t, q.AnswerLine, row.AnswerLine)
		assert.Equal(t, q.AnswerGapLines, row.AnswerGapLines)
		assert.Equal(t, q.Shape, row.Shape)
		assert.Equal(t, q.NearMisses, row.NearMisses)
		assert.Equal(t, q.Overlap, row.Overlap)
		assert.Equal(t, q.Facets, row.Facets)
		assert.Equal(t, q.SupersededPath != "", row.Superseded)
		assert.Equal(t, q.AnswerTime, row.AnswerTime)
		if row.Answerable {
			answerable++
			if row.Correct {
				correct++
			}
		}
	}
	assert.Equal(t, map[int]bool{0: true, 1: true}, seenTrials)
	assert.Equal(t, answerable, correct,
		"a client that answers with the planted value must grade correct on every answerable row")

	ac, at, dec, nf, exc := rep.Summary()
	assert.Zero(t, exc)
	assert.Equal(t, at, ac)
	assert.Equal(t, nf, dec, "and a client that declines must grade correct on every not-found row")
}

// §2.3 — A RESULT SLICES BY CONDITION WITHOUT A SECOND CORPUS.
//
// This is the whole directive in one test. One corpus, one write, one indexing pass, one set
// of trials — and the rows group by two different conditions, each of which used to be a
// property of the corpus and so used to cost a second 1000-document build and a second index
// pass to compare across.
//
// What is asserted is the INSTRUMENT, not a mechanism: that both groupings partition the same
// rows, that each carries more than one condition value, and that the two groupings are
// genuinely different cuts of the same trials. What the grades mean is not asked here and
// could not be answered by a scripted client anyway.
func TestGenRunner_ResultSlicesByTwoConditionsFromOneCorpus(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRunner_ResultSlicesByTwoConditionsFromOneCorpus")()
	spec := runnerSpec(0x511CE2)
	spec.Documents = 90
	spec.Questions = 8
	corpus, err := Generate(spec)
	require.NoError(t, err)

	const trials = 2
	rep, err := RunGenerated(t.Context(), runnerConfig(), spec, trials, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: &runnerEmbedder{dims: 8},
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
	})
	require.NoError(t, err)

	// One corpus. Everything below is read off it.
	require.Equal(t, 1, rep.Builds)
	require.Equal(t, 1, rep.IndexPasses)
	require.Equal(t, len(corpus.Questions)*trials, len(rep.Rows))

	axes := map[string]GenAxis{}
	for _, a := range GenAxes() {
		axes[a.Name] = a
	}

	// The two conditions: one that was a corpus-wide constant (near-misses per question) and
	// one that was a corpus-wide constant recorded nowhere at all (shared-vocabulary level).
	for _, name := range []string{"near_misses", "overlap"} {
		axis, ok := axes[name]
		require.True(t, ok)

		slices := rep.SliceBy(axis)
		total := 0
		for _, s := range slices {
			total += s.Rows
			assert.Equal(t, s.Rows, s.Answerable+s.NotFound+s.Excluded,
				"%s=%s: every row is answerable, not-found or excluded", name, s.Value)
		}
		assert.Equal(t, len(rep.Rows), total,
			"grouping by %s must partition the rows, losing none", name)
		assert.Greater(t, len(slices), 1,
			"one corpus must carry more than one %s condition, or there is nothing to slice by", name)

		for _, line := range rep.SliceReport(axis) {
			t.Log(line)
		}
	}

	// And the two cuts are different ones: a row's near-miss level does not determine its
	// overlap level. If it did, "two conditions" would be one condition twice.
	seen := map[string]map[string]bool{}
	for _, row := range rep.Rows {
		nm, ov := axes["near_misses"].Of(row), axes["overlap"].Of(row)
		if seen[nm] == nil {
			seen[nm] = map[string]bool{}
		}
		seen[nm][ov] = true
	}
	crossed := 0
	for _, ovs := range seen {
		crossed += len(ovs)
	}
	assert.Greater(t, crossed, len(seen),
		"the two conditions must cross: %v", seen)
}

func runnerConfig() Config {
	return Config{
		Name: "runner-test", Provider: "openai", BaseURL: "http://127.0.0.1:1",
		Model: "test", EmbedModel: "test-embed", MaxSteps: 4, Vector: true,
	}
}

// --- §1: the librarian reads back the times the generator chose ---------------------------

// Measured through the REAL adapter and the REAL search path: populateModified is what
// copies a time into Hit.Modified, and that is the only route by which a time reaches
// DateLabel or HitLater.
func TestGenTime_LibrarianReadsBackTheChosenTimes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenTime_LibrarianReadsBackTheChosenTimes")()
	spec := runnerSpec(0x71E5)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	s, ns, proj := writeCorpusForTest(t, corpus)
	c := librariansrc.NewCorpus(NewTimedStore(s, corpus.Times()), ns, proj).WithLogger(discardLogger())

	// A subject that is certainly planted: an ANSWERABLE question's, whose answering document
	// carries it whatever near-miss level the question drew, and the one with the most
	// near-misses so the search returns a wide field.
	//
	// It used to be Topics[0].Subject, which stopped being safe when the near-miss count
	// became a per-question condition: a question can now draw zero, and for a NOT-FOUND
	// question that means its subject appears in no document at all. That is the condition
	// working rather than a corpus defect — see TestGen_NotFoundQuestionsHaveNoAnswer — but
	// it makes topic 0 a poor choice of query, since topic 0 is on the not-found side.
	subject, most := "", -1
	for _, q := range corpus.Questions {
		if q.Answerable && q.NearMisses > most {
			subject, most = corpus.Lexicon.Topics[qIndex(q)].Subject, q.NearMisses
		}
	}
	require.NotEmpty(t, subject, "the corpus must plant at least one answerable question")

	hits, err := c.Search(t.Context(), subject, 30)
	require.NoError(t, err)
	require.NotEmpty(t, hits, "need hits to read times off")

	table := corpus.Times()
	checked := 0
	for _, h := range hits {
		want, ok := table[h.Path]
		require.True(t, ok, "hit on a path the generator did not create: %s", h.Path)
		assert.True(t, want.Equal(h.Modified),
			"%s: generator chose %s, librarian read %s", h.Path, want, h.Modified)
		checked++
	}
	assert.Greater(t, checked, 0)
}

// §1.3, the distribution: a same-second GROUP and a minutes-apart pair both exist and both
// survive the round trip. The same-second group is the whole reason the time is a table —
// git gives one only by accident, and HitLater's tie-break has nothing to break without it.
func TestGenTime_SameSecondGroupAndMinutesApartPair(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenTime_SameSecondGroupAndMinutesApartPair")()
	spec := runnerSpec(0x5EC0)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	groups := corpus.SameSecondGroups()
	require.NotEmpty(t, groups, "the default spread must produce documents inside one second")
	var group []string
	for _, g := range groups {
		if len(g) >= 3 {
			group = g
			break
		}
	}
	require.NotNil(t, group, "the default spread plants groups of three inside one second")

	table := corpus.Times()
	// Same second, DIFFERENT instants: that is exactly what the tie-break needs, and what a
	// write loop that lands everything on the same millisecond cannot supply.
	distinct := map[int64]bool{}
	for _, p := range group {
		assert.Equal(t, table[group[0]].Unix(), table[p].Unix(), "the group shares a second")
		distinct[table[p].UnixNano()] = true
	}
	assert.Equal(t, len(group), len(distinct), "and each document within it has its own instant")

	// The group also shares a filename DAY, so HitLater reaches the tie-break at all
	// instead of deciding on the day.
	days := map[string]bool{}
	for _, p := range group {
		days[genDateOf(table[p])] = true
	}
	assert.Len(t, days, 1, "a same-second group necessarily shares a day")

	// And HitLater actually orders them.
	a := librarian.Hit{Path: group[0], Modified: table[group[0]]}
	b := librarian.Hit{Path: group[1], Modified: table[group[1]]}
	assert.True(t, librarian.HitLater(a, b) || librarian.HitLater(b, a),
		"two documents in the same second must still be orderable by commit time")

	// A minutes-apart pair, from the same cycle.
	minutesApart := 0
	for i := 0; i < len(corpus.Docs); i++ {
		for j := i + 1; j < len(corpus.Docs); j++ {
			d := corpus.Docs[i].Time.Sub(corpus.Docs[j].Time)
			if d < 0 {
				d = -d
			}
			if d >= time.Minute && d < time.Hour {
				minutesApart++
			}
		}
	}
	assert.Greater(t, minutesApart, 0, "the default spread must contain a minutes-apart pair")
}

// A path the table does not know falls through rather than being reported as the zero time:
// DateLabel reads a zero as "unknown" while HitLater reads it as "older than everything",
// and inventing that disagreement is worse than not answering.
func TestGenTime_UnknownPathFallsThrough(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenTime_UnknownPathFallsThrough")()
	spec := runnerSpec(0xFA11)
	corpus, err := Generate(spec)
	require.NoError(t, err)
	s, ns, proj := writeCorpusForTest(t, corpus)

	known := corpus.Docs[0].Path
	ts := NewTimedStore(s, map[string]time.Time{known: corpus.Docs[0].Time})

	other := corpus.Docs[1].Path
	got, err := ts.LastCommitTimes(ns, proj, []string{known, other})
	require.NoError(t, err)
	assert.True(t, corpus.Docs[0].Time.Equal(got[known]), "the table answers what it knows")
	assert.False(t, got[other].IsZero(), "and an unknown path falls through to the real store")
}

// The superseded document is EARLIER than its answer, in both the day and the instant —
// otherwise the corpus states the opposite of what the question is for. Generate refuses a
// corpus that breaks this, so this checks the refusal is doing something.
func TestGenTime_SupersededIsEarlier(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenTime_SupersededIsEarlier")()
	for seed := uint64(1); seed <= 12; seed++ {
		s := runnerSpec(seed)
		s.SupersededFraction = 1.0
		corpus, err := Generate(s)
		require.NoError(t, err)
		table := corpus.Times()
		n := 0
		for _, q := range corpus.Questions {
			if q.SupersededPath == "" {
				continue
			}
			n++
			assert.True(t, table[q.SupersededPath].Before(table[q.AnswerPath]),
				"seed %d, %s: superseded document is not earlier", seed, q.ID)
			assert.LessOrEqual(t, genDateOf(table[q.SupersededPath]), genDateOf(table[q.AnswerPath]),
				"seed %d, %s: superseded document carries a later filename day", seed, q.ID)
		}
		require.Greater(t, n, 0, "seed %d planted no supersession", seed)
	}
}

// writeCorpusForTest writes a corpus into a fresh store and waits for the fulltext index.
func writeCorpusForTest(t *testing.T, corpus *GenCorpus) (*storage.FSGitStorage, string, string) {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	const ns, proj = "gentime", "corpus"
	require.NoError(t, s.CreateProject(ns, proj))
	for _, d := range corpus.Docs {
		_, werr := s.WriteFileVersioned(ns, proj, d.Path, d.Text(), "")
		require.NoError(t, werr)
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeiling), "WAL drain timed out")
	return s, ns, proj
}

// --- §2: the vector cache ----------------------------------------------------------------

// A cached vector must be the SAME vector, and the index it builds the same index.
func TestVectorCache_CachedIndexIsTheComputedIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorCache_CachedIndexIsTheComputedIndex")()
	spec := runnerSpec(0xCAC4E)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	cache := NewVectorCache()
	emb := &runnerEmbedder{dims: 8}

	first, err := RunGenerated(t.Context(), runnerConfig(), spec, 1, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: emb, Cache: cache,
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
	})
	require.NoError(t, err)
	require.NotZero(t, first.EmbedComputed)
	computedAfterFirst := emb.computedCount()

	second, err := RunGenerated(t.Context(), runnerConfig(), spec, 1, GenRunOptions{
		Client: clientFor(t, corpus), Embedder: emb, Cache: cache,
		IndexTimeout: 2 * time.Minute, AskTimeout: time.Minute,
	})
	require.NoError(t, err)

	assert.Equal(t, computedAfterFirst, emb.computedCount(),
		"a second run of the same configuration must compute NOTHING new")
	assert.Greater(t, second.CacheHitRate, first.CacheHitRate)
	assert.Equal(t, first.EmbedTexts, second.EmbedTexts,
		"the same corpus asks for the same number of embeddings either way")

	// The identity is what the vectors were cached against, and it is the derived one.
	assert.NotEmpty(t, first.ModelIdentity)
	assert.Equal(t, first.ModelIdentity, second.ModelIdentity)
}

// The key: anything that would change the vector must MISS.
func TestVectorCache_KeyMissesOnAnythingThatChangesTheVector(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorCache_KeyMissesOnAnythingThatChangesTheVector")()
	cache := NewVectorCache()
	inner := &runnerEmbedder{dims: 4}
	e := NewCachingEmbedder(inner, cache)
	e.SetIdentity("local:host:model@digestA")

	ctx := context.Background()
	v1, err := e.Embed(ctx, "the same text")
	require.NoError(t, err)
	v2, err := e.Embed(ctx, "the same text")
	require.NoError(t, err)
	assert.Equal(t, v1.Values(), v2.Values())
	assert.Equal(t, 1, inner.computedCount(), "the second ask was served from the cache")

	_, err = e.Embed(ctx, "a different text")
	require.NoError(t, err)
	assert.Equal(t, 2, inner.computedCount(), "different text must miss")

	// A changed model identity — the digest moved under the same tag — must miss. This is
	// the failure the key exists to prevent: a stale vector surviving new weights.
	e.SetIdentity("local:host:model@digestB")
	_, err = e.Embed(ctx, "the same text")
	require.NoError(t, err)
	assert.Equal(t, 3, inner.computedCount(), "a changed model identity must miss")
}

// With no identity the cache is INERT. A caller that forgets must recompute, never pool two
// models' vectors under one key.
func TestVectorCache_FailsClosedWithoutAnIdentity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorCache_FailsClosedWithoutAnIdentity")()
	cache := NewVectorCache()
	inner := &runnerEmbedder{dims: 4}
	e := NewCachingEmbedder(inner, cache)

	ctx := context.Background()
	for i := 0; i < 3; i++ {
		_, err := e.Embed(ctx, "text")
		require.NoError(t, err)
	}
	assert.Equal(t, 3, inner.computedCount(), "no identity, no caching")
	h, m, entries := cache.Stat()
	assert.Zero(t, h)
	assert.Zero(t, m)
	assert.Zero(t, entries)
}

// A partially-cached batch serves the hits and sends only the misses on, in order.
func TestVectorCache_PartialBatchKeepsOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorCache_PartialBatchKeepsOrder")()
	cache := NewVectorCache()
	inner := &runnerEmbedder{dims: 4}
	e := NewCachingEmbedder(inner, cache)
	e.SetIdentity("id")

	ctx := context.Background()
	texts := []string{"alpha", "beta", "gamma", "delta"}
	first, err := e.EmbedBatch(ctx, texts[:2])
	require.NoError(t, err)
	require.Len(t, first, 2)

	before := inner.computedCount()
	all, err := e.EmbedBatch(ctx, texts)
	require.NoError(t, err)
	require.Len(t, all, len(texts))
	assert.Equal(t, before+2, inner.computedCount(), "only the two new texts were computed")
	for i, text := range texts {
		assert.Equal(t, inner.vector(text), all[i].Values(),
			"entry %d must be the embedding of %q whether it was cached or computed", i, text)
	}
}

// Cases and RunTrial are untouched: the registry is still the fixed set a baseline is
// diffed against, and no generated machinery joined it.
func TestGenRunner_CasesRegistryUnchanged(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGenRunner_CasesRegistryUnchanged")()
	for _, name := range []string{
		"smoke", "synthesis-6doc", "harmony-exercise", "temporal-scale", "temporal-same-day",
		"nf-scattered-medium", "nf-poor-rank",
	} {
		_, ok := Cases[name]
		assert.True(t, ok, "case %s must still be registered", name)
	}
	for name := range Cases {
		assert.False(t, strings.HasPrefix(name, "gen-"), "no generated case may join the registry")
	}
	assert.NotNil(t, RunTrial, "RunTrial is still the per-case runner")
	_ = fmt.Sprint(TierSynthesis)
}
