package librarian

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The not-found detector must observe RETRIEVAL, not the deployment (2026-08-07).
//
// a10282e measured the detector reaching uncovered_run=2 with reranking off and never
// exceeding 1 with it on, and the not-in-corpus question turned from an honest "searched
// and did not find" into a fabricated deployment story. Coverage is read before the
// rerank call, so reordering cannot reach it — but the search tool asks retrieval for a
// WIDER set when a reranker is configured (max(limit, 30)), and coverage counts how many
// of the returned documents carry a BM25 score. Widening the return can therefore change
// the count for a query whose lexical matches all sit below the caller's limit.
//
// These pin that it cannot: the same retrieval must produce the same coverage whether or
// not a reranker is installed.

// covCorpus reports a fixed lexical-membership pattern, in retrieval's order, and honours
// the window. It records the limit it was searched with so the widening is observable.
type covCorpus struct {
	lexical    []bool // per result, in retrieval order: was it in the BM25 set?
	known      bool
	gotLimits  []int
	windowCall int
}

func (c *covCorpus) Search(_ context.Context, _ string, limit int) ([]Hit, error) {
	c.gotLimits = append(c.gotLimits, limit)
	// Mirrors the production corpus: a caller who names no limit gets the default.
	n := limit
	if n <= 0 {
		n = covCorpusDefaultLimit
	}
	if n > len(c.lexical) {
		n = len(c.lexical)
	}
	out := make([]Hit, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Hit{Path: "doc-" + itoa(i) + ".md", Snippet: "body"})
	}
	return out, nil
}

func (c *covCorpus) Read(_ context.Context, _ string, _, _ int) ([]byte, error) {
	return []byte("body"), nil
}
func (c *covCorpus) List(_ context.Context, _ string) ([]Entry, error) { return nil, nil }

// CoverageOfLastSearch reports over everything the last search returned — the pre-window
// behaviour, and what a corpus without the window capability would give.
func (c *covCorpus) CoverageOfLastSearch() SearchCoverage {
	if !c.known {
		return SearchCoverage{}
	}
	return c.count(c.effective())
}

// CoverageOfLastSearchTop honours the convention: n <= 0 means the window a caller who
// named no limit would have got — this corpus's own default, not everything the search
// returned.
func (c *covCorpus) CoverageOfLastSearchTop(n int) SearchCoverage {
	c.windowCall++
	if !c.known {
		return SearchCoverage{}
	}
	if n <= 0 {
		n = covCorpusDefaultLimit
	}
	last := c.effective()
	if n > last {
		n = last
	}
	return c.count(n)
}

// effective is how many results the last search actually returned.
func (c *covCorpus) effective() int {
	last := c.gotLimits[len(c.gotLimits)-1]
	if last <= 0 {
		last = covCorpusDefaultLimit
	}
	if last > len(c.lexical) {
		last = len(c.lexical)
	}
	return last
}

// covCorpusDefaultLimit mirrors the production corpus's defaultSearchLimit.
const covCorpusDefaultLimit = 20

func (c *covCorpus) count(n int) SearchCoverage {
	cov := SearchCoverage{Total: n, Known: true}
	for _, ok := range c.lexical[:n] {
		if ok {
			cov.Covered++
		}
	}
	return cov
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

// theBiteCase: nothing in the first ten results is lexically matched, and something at
// position twenty is. Read over ten it is UNCOVERED; read over thirty it is covered. This
// is the shape whose verdict used to depend on whether a reranker was configured.
func theBiteCase() []bool {
	lex := make([]bool, 30)
	lex[20], lex[25] = true, true
	return lex
}

func runSearch(t *testing.T, c Corpus) SearchCoverage {
	t.Helper()
	mem := newServedMemo()
	tools := buildTools(NewGuard(".", nil), c, mem)
	var search tool
	for _, tl := range tools {
		if tl.def.Name == "search" {
			search = tl
		}
	}
	require.NotNil(t, search.dispatch, "the search tool must exist")
	res := search.dispatch(context.Background(), []byte(`{"query":"anything","limit":10}`))
	require.False(t, res.isError, "search must succeed: %s", res.content)
	obs := mem.coverage()
	require.Len(t, obs, 1)
	return obs[0]
}

// TestCoverageWindow_SameRetrievalSameObservationWithAndWithoutAReranker was
// ...SameVerdict... until 2026-09-09, and the rename is the whole of what changed here.
// There is no verdict: nothing reads this. What it pins is unchanged and is now the
// reason the observation is worth recording at all — the same retrieval must be
// OBSERVED identically whether or not a reranker is configured, so two log lines from
// two deployments are comparable.
func TestCoverageWindow_SameRetrievalSameObservationWithAndWithoutAReranker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageWindow_SameRetrievalSameObservationWithAndWithoutAReranker")()
	plain := &covCorpus{lexical: theBiteCase(), known: true}
	off := runSearch(t, plain)

	reranked := &covCorpus{lexical: theBiteCase(), known: true}
	on := runSearch(t, reranked)

	assert.Equal(t, []int{10}, plain.gotLimits, "the caller's limit is what retrieval is asked for")
	assert.Equal(t, []int{10}, reranked.gotLimits,
		"and it stays the caller's limit: the widened fetch existed for a reranker this "+
			"tool no longer runs, and the ranking's own judge sees the halves' seats "+
			"whatever number is asked for here")

	assert.Equal(t, off, on,
		"the same retrieval must yield the same coverage in either arm")
	assert.Zero(t, off.Covered, "and the observation is retrieval's: nothing in the top ten matched")
	assert.True(t, off.Known)
	assert.Equal(t, 10, on.Total, "the window is the caller's limit")
	assert.Positive(t, reranked.windowCall, "the windowed capability is the one consulted")
}

// TestCoverageWindow_ALimitlessSearchIsObservedTheSameWay is the second half of the same
// property, and it is where the first version of this fix still leaked: the model often
// omits `limit`, and a limit-less search was then observed over the corpus default
// unreranked and over the widened fetch reranked. The window for n <= 0 has to be the
// default, not "everything that came back".
func TestCoverageWindow_ALimitlessSearchIsObservedTheSameWay(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageWindow_ALimitlessSearchIsObservedTheSameWay")()
	// Uncovered through the default window, covered only beyond it.
	lex := make([]bool, 30)
	lex[25] = true

	plain := &covCorpus{lexical: append([]bool(nil), lex...), known: true}
	off := runSearchNoLimit(t, plain)

	reranked := &covCorpus{lexical: append([]bool(nil), lex...), known: true}
	on := runSearchNoLimit(t, reranked)

	assert.Equal(t, off, on, "a limit-less search must be observed identically in both arms")
	assert.Zero(t, off.Covered, "nothing in the default window matched")
	assert.Equal(t, covCorpusDefaultLimit, on.Total)
}

func runSearchNoLimit(t *testing.T, c Corpus) SearchCoverage {
	t.Helper()
	mem := newServedMemo()
	tools := buildTools(NewGuard(".", nil), c, mem)
	var search tool
	for _, tl := range tools {
		if tl.def.Name == "search" {
			search = tl
		}
	}
	require.NotNil(t, search.dispatch)
	res := search.dispatch(context.Background(), []byte(`{"query":"anything"}`))
	require.False(t, res.isError, "search must succeed: %s", res.content)
	obs := mem.coverage()
	require.Len(t, obs, 1)
	return obs[0]
}

// TestCoverageWindow_UnknownStaysUnknownAtEveryWindow: narrowing must never turn "no
// measurement was possible" into "found nothing". Nothing fires on that any more; a reader
// of the trace still must not be able to confuse the two (coverage.go, Known).
func TestCoverageWindow_UnknownStaysUnknownAtEveryWindow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageWindow_UnknownStaysUnknownAtEveryWindow")()
	c := &covCorpus{lexical: theBiteCase(), known: false}
	got := runSearch(t, c)
	assert.False(t, got.Known)
	assert.Equal(t, "?", formatCoverage([]SearchCoverage{got}),
		"an unmeasurable search never renders as a covered count")
}

// TestCoverageWindow_CorpusWithoutTheCapabilityFallsBack: optional-by-absence, both ways.
func TestCoverageWindow_CorpusWithoutTheCapability(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverageWindow_CorpusWithoutTheCapability")()
	t.Run("neither capability yields no signal", func(t *testing.T) {
		got := coverageOfLastSearch(&plainCoverageless{}, 10)
		assert.False(t, got.Known)
	})
	t.Run("only the unwindowed capability is still used", func(t *testing.T) {
		c := &covCorpus{lexical: []bool{true, false}, known: true}
		_, _ = c.Search(context.Background(), "q", 2)
		var narrow Corpus = &onlyUnwindowed{c}
		got := coverageOfLastSearch(narrow, 1)
		assert.True(t, got.Known)
		assert.Equal(t, 2, got.Total, "no window capability means the whole result, as before")
	})
}

type plainCoverageless struct{}

func (plainCoverageless) Search(context.Context, string, int) ([]Hit, error) { return nil, nil }
func (plainCoverageless) Read(context.Context, string, int, int) ([]byte, error) {
	return nil, nil
}
func (plainCoverageless) List(context.Context, string) ([]Entry, error) { return nil, nil }

type onlyUnwindowed struct{ c *covCorpus }

func (o *onlyUnwindowed) Search(ctx context.Context, q string, n int) ([]Hit, error) {
	return o.c.Search(ctx, q, n)
}
func (o *onlyUnwindowed) Read(ctx context.Context, p string, a, b int) ([]byte, error) {
	return o.c.Read(ctx, p, a, b)
}
func (o *onlyUnwindowed) List(ctx context.Context, d string) ([]Entry, error) {
	return o.c.List(ctx, d)
}
func (o *onlyUnwindowed) CoverageOfLastSearch() SearchCoverage { return o.c.CoverageOfLastSearch() }

// ProjectDocuments: this stand-in's project holds no documents.
func (c *covCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

// ProjectDocuments: this stand-in's project holds no documents.
func (c *plainCoverageless) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

// ProjectDocuments: this stand-in's project holds no documents.
func (c *onlyUnwindowed) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }
