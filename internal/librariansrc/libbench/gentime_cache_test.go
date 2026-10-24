package libbench

// The times a generated corpus carries reach the search as the generator chose them, and a
// cached vector is the same vector (2026-08-09). Hermetic: a real FSGitStorage and a
// deterministic embedder.

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

// runnerSpec is small enough for the gate and still carries every planted shape.
func runnerSpec(seed uint64) Spec {
	s := DefaultSpec()
	s.Seed = seed
	s.Documents = 60
	s.Questions = 4
	s.MinLines, s.MaxLines = 8, 24
	return s
}

func runnerConfig() Config {
	return Config{
		Name: "runner-test", Provider: "openai", BaseURL: "http://127.0.0.1:1",
		Model: "test", EmbedModel: "test-embed", Vector: true,
	}
}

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

// A cached vector must be the SAME vector, and the index it builds the same index.
func TestVectorCache_CachedIndexIsTheComputedIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestVectorCache_CachedIndexIsTheComputedIndex")()
	spec := runnerSpec(0xCAC4E)
	corpus, err := Generate(spec)
	require.NoError(t, err)

	cache := NewVectorCache()
	emb := &runnerEmbedder{dims: 8}

	first, err := buildIndexedCorpus(t.Context(), runnerConfig(), corpus, cache, emb, 2*time.Minute)
	require.NoError(t, err)
	t.Cleanup(first.Close)
	require.NotZero(t, first.cacheMisses)
	computedAfterFirst := emb.computedCount()

	second, err := buildIndexedCorpus(t.Context(), runnerConfig(), corpus, cache, emb, 2*time.Minute)
	require.NoError(t, err)
	t.Cleanup(second.Close)

	assert.Equal(t, computedAfterFirst, emb.computedCount(),
		"a second run of the same configuration must compute NOTHING new")
	assert.Zero(t, second.cacheMisses)
	assert.GreaterOrEqual(t, second.cacheHits, first.cacheMisses,
		"every text the first run computed, the second run found in the cache")

	// The identity is what the vectors were cached against, and it is the derived one.
	assert.NotEmpty(t, first.modelIdentity)
	assert.Equal(t, first.modelIdentity, second.modelIdentity)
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
