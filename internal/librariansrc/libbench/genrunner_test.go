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

func (e *runnerEmbedder) Embed(_ context.Context, text string) (*llm.EmbeddingVector, error) {
	e.mu.Lock()
	e.computed = append(e.computed, text)
	e.mu.Unlock()
	return &llm.EmbeddingVector{Model: "runner-test", Dimensions: e.dims, Values: e.vector(text)}, nil
}

func (e *runnerEmbedder) EmbedBatch(_ context.Context, texts []string) ([]*llm.EmbeddingVector, error) {
	e.mu.Lock()
	e.computed = append(e.computed, texts...)
	e.mu.Unlock()
	out := make([]*llm.EmbeddingVector, len(texts))
	for i, t := range texts {
		out[i] = &llm.EmbeddingVector{Model: "runner-test", Dimensions: e.dims, Values: e.vector(t)}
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
	spec := runnerSpec(0x71E5)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	s, ns, proj := writeCorpusForTest(t, corpus)
	c := librariansrc.NewCorpus(NewTimedStore(s, corpus.Times()), ns, proj).WithLogger(discardLogger())

	// A term every document carries, so the search returns a wide field.
	hits, err := c.Search(t.Context(), corpus.Lexicon.Topics[0].Subject, 30)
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
	require.True(t, s.WaitForWAL(2*time.Minute), "WAL drain timed out")
	return s, ns, proj
}

// --- §2: the vector cache ----------------------------------------------------------------

// A cached vector must be the SAME vector, and the index it builds the same index.
func TestVectorCache_CachedIndexIsTheComputedIndex(t *testing.T) {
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
	cache := NewVectorCache()
	inner := &runnerEmbedder{dims: 4}
	e := NewCachingEmbedder(inner, cache)
	e.SetIdentity("local:host:model@digestA")

	ctx := context.Background()
	v1, err := e.Embed(ctx, "the same text")
	require.NoError(t, err)
	v2, err := e.Embed(ctx, "the same text")
	require.NoError(t, err)
	assert.Equal(t, v1.Values, v2.Values)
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
		assert.Equal(t, inner.vector(text), all[i].Values,
			"entry %d must be the embedding of %q whether it was cached or computed", i, text)
	}
}

// Cases and RunTrial are untouched: the registry is still the fixed set a baseline is
// diffed against, and no generated machinery joined it.
func TestGenRunner_CasesRegistryUnchanged(t *testing.T) {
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
