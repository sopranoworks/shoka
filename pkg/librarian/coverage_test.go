package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// Lexical coverage decides the not-found outcome (2026-08-05).
//
// It shipped observing-only first and was measured across the planted matrix before
// anything read it — longest uncovered run 0 for all ten answerable trials, up to 3 on the
// unanswerable side — and only then was the refusal wired. These pin both directions: that
// two consecutive uncovered searches DO stop the loop, and that the conditions which must
// never stop it still do not.

// coveringCorpus is a corpus that implements LexicalCoverage and reports whatever it is
// told to, so a test can drive the exact condition a refusal would key on.
type coveringCorpus struct {
	root     string
	cov      SearchCoverage
	searches int
}

// Search returns a DIFFERENT result set per search, which is what a corpus does when
// asked different questions — searchThenAnswer below issues "term 1", "term 2" and so on.
//
// The constancy this replaced was incidental to what these tests measure (coverage) but
// not incidental to the loop: a corpus that answers every query with the same ten paths
// has, by any reading, stopped surfacing new material, and since 2026-08-07 the loop
// stops when it observes that (served.go). Keeping the fixture constant would have made
// these coverage tests fail for a retrieval reason, and — worse — would have hidden the
// convergence rule behind a stub no real corpus resembles. Convergence has its own tests.
func (c *coveringCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.searches++
	var hits []Hit
	for i := 0; i < c.cov.Total; i++ {
		hits = append(hits, Hit{Path: fmt.Sprintf("docs/s%d-d%d.md", c.searches, i)})
	}
	return hits, nil
}
func (c *coveringCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *coveringCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }
func (c *coveringCorpus) CoverageOfLastSearch() SearchCoverage          { return c.cov }

// plainCorpus implements Corpus and NOT LexicalCoverage — fsCorpus's shape.
type plainCorpus struct {
	root     string
	searches int
}

// Fresh paths per search, for the reason given on coveringCorpus.Search.
func (c *plainCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.searches++
	return []Hit{
		{Path: fmt.Sprintf("docs/s%d-d0.md", c.searches)},
		{Path: fmt.Sprintf("docs/s%d-d1.md", c.searches)},
	}, nil
}
func (c *plainCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *plainCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

// coverageCorpusRoot writes n documents for each of the searches the fixtures above can
// make, since those name their hits by (search, index).
func coverageCorpusRoot(t *testing.T, n int) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	for s := 1; s <= 8; s++ {
		for i := 0; i < n; i++ {
			require.NoError(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("docs/s%d-d%d.md", s, i)),
				[]byte("# doc\nnothing here bears on the question.\n"), 0o644))
		}
	}
	return root
}

// searchThenAnswer searches a fixed number of times, then answers. It is the shape of a
// loop that would be cut short if anything acted on coverage.
type searchThenAnswer struct {
	searches int
	calls    int
}

func (s *searchThenAnswer) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	s.calls++
	if s.calls <= s.searches {
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: fmt.Sprintf("c%d", s.calls), Name: "search",
			Input: json.RawMessage(fmt.Sprintf(`{"query":"term %d","limit":10}`, s.calls)),
		}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: BlockTextForTest, Text: "the answer is forty"},
	}}, nil
}

// BlockTextForTest keeps the literal in one place; llm.BlockText is the real constant.
const BlockTextForTest = llm.BlockText

func askWithCoverage(t *testing.T, c Corpus, root string, searches int) (Result, error, *searchThenAnswer) {
	t.Helper()
	client := &searchThenAnswer{searches: searches}
	l := New(client, 8).WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
	res, err := l.Ask(context.Background(), Request{Question: "q", Root: root, Corpus: c})
	return res, err, client
}

// TestCoverage_RefusesAfterTwoUncovered is the change this directive makes. A model that
// would have searched six times stops after two, and the caller gets the honest statement
// instead of whatever the model would have invented.
func TestCoverage_RefusesAfterTwoUncovered(t *testing.T) {
	root := coverageCorpusRoot(t, 10)
	c := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 0, Total: 10, Known: true}}

	res, err, client := askWithCoverage(t, c, root, 6)

	require.NoError(t, err, "searched-and-did-not-find is a successful outcome, not an error")
	assert.True(t, res.Trace.SearchExhausted)
	assert.Contains(t, res.Answer, "did not find material answering this question")
	assert.Equal(t, 2, c.searches, "it stopped at the second uncovered search, not the sixth")
	assert.Equal(t, 2, client.calls, "and spent two model round-trips, not seven")
	require.Len(t, res.Trace.Coverage, 2)
	assert.Equal(t, 2, res.Trace.CoverageUncovered)
}

// TestCoverage_CoveredSearchesRunToCompletion is the other direction, and the one that
// matters more: when the query's terms DO appear, the loop is untouched.
func TestCoverage_CoveredSearchesRunToCompletion(t *testing.T) {
	root := coverageCorpusRoot(t, 10)

	cov := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 10, Total: 10, Known: true}}
	covRes, covErr, covClient := askWithCoverage(t, cov, root, 4)

	require.NoError(t, covErr)
	assert.False(t, covRes.Trace.SearchExhausted, "a covered question is never refused")
	assert.Equal(t, "the answer is forty", covRes.Answer, "the model's own answer")
	assert.Equal(t, 4, cov.searches, "all four searches ran")
	assert.Equal(t, 5, covClient.calls)
	assert.Zero(t, covRes.Trace.CoverageUncovered)

	// A PARTIALLY covered search is not uncovered either: one lexical hit is enough.
	part := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 1, Total: 10, Known: true}}
	partRes, partErr, _ := askWithCoverage(t, part, root, 4)
	require.NoError(t, partErr)
	assert.False(t, partRes.Trace.SearchExhausted)
	assert.Equal(t, 4, part.searches)
}

// TestCoverage_CountsAreRight pins the arithmetic, including the mixed case.
func TestCoverage_CountsAreRight(t *testing.T) {
	root := coverageCorpusRoot(t, 10)
	for _, tc := range []struct {
		name         string
		cov          SearchCoverage
		wantUncov    int
		wantRun      int
		wantRendered string
		wantSearches int
	}{
		{"fully covered", SearchCoverage{Covered: 10, Total: 10, Known: true}, 0, 0, "10/10 10/10 10/10", 3},
		// Stops at the second, so only two observations exist to count.
		{"fully uncovered", SearchCoverage{Covered: 0, Total: 10, Known: true}, 2, 2, "0/10 0/10", 2},
		{"partly covered is NOT uncovered", SearchCoverage{Covered: 1, Total: 10, Known: true}, 0, 0, "1/10 1/10 1/10", 3},
		{"unmeasurable", SearchCoverage{}, 0, 0, "? ? ?", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &coveringCorpus{root: root, cov: tc.cov}
			res, err, _ := askWithCoverage(t, c, root, 3)
			require.NoError(t, err)
			require.Len(t, res.Trace.Coverage, tc.wantSearches)
			assert.Equal(t, tc.wantUncov, countUncovered(res.Trace.Coverage))
			assert.Equal(t, tc.wantRun, res.Trace.CoverageUncovered)
			assert.Equal(t, tc.wantRendered, formatCoverage(res.Trace.Coverage))
		})
	}
}

// TestCoverage_UnmeasurableNeitherExtendsNorBreaksARun: an unmeasurable search says
// nothing, so it must not be read as either evidence. The searches on each side stay
// adjacent.
func TestCoverage_UnmeasurableNeitherExtendsNorBreaksARun(t *testing.T) {
	l := newSearchExhaustion()
	l.observe("q", nil, SearchCoverage{Covered: 0, Total: 10, Known: true})
	l.observe("q", nil, SearchCoverage{}) // unmeasurable
	l.observe("q", nil, SearchCoverage{Covered: 0, Total: 10, Known: true})
	obs, run, _ := l.stat()
	assert.Len(t, obs, 3)
	assert.Equal(t, 2, run, "the two uncovered searches stay adjacent across the unmeasurable one")

	// And it does not itself start a run.
	l2 := newSearchExhaustion()
	l2.observe("q", nil, SearchCoverage{})
	l2.observe("q", nil, SearchCoverage{})
	_, run2, _ := l2.stat()
	assert.Zero(t, run2)
}

// TestCoverage_NoCapabilityYieldsNoSignal is the safety property the interface exists for.
// A corpus without a lexical half must record NOTHING as uncovered — reporting zero
// coverage would be byte-identical to the firing condition.
func TestCoverage_NoCapabilityYieldsNoSignal(t *testing.T) {
	root := coverageCorpusRoot(t, 2)
	c := &plainCorpus{root: root}

	var asLexical any = c
	_, ok := asLexical.(LexicalCoverage)
	require.False(t, ok, "precondition: this corpus must NOT implement the capability")

	res, err, _ := askWithCoverage(t, c, root, 3)
	require.NoError(t, err)

	require.Len(t, res.Trace.Coverage, 3, "an observation per search, so the shape is stable")
	assert.False(t, res.Trace.SearchExhausted, "and — the point — it never refuses")
	for i, cv := range res.Trace.Coverage {
		assert.False(t, cv.Known, "search %d must be UNMEASURABLE, not uncovered", i)
		assert.False(t, cv.Uncovered(), "search %d must never count as uncovered", i)
	}
	assert.Zero(t, res.Trace.CoverageUncovered, "no run can accumulate without the capability")
	assert.Zero(t, countUncovered(res.Trace.Coverage))
}

// TestCoverage_FSCorpusDoesNotImplementIt pins §1.3 against the real built-in corpus
// rather than a stand-in, because that is the one that ships.
func TestCoverage_FSCorpusDoesNotImplementIt(t *testing.T) {
	var c Corpus = NewFSCorpus(t.TempDir())
	_, ok := c.(LexicalCoverage)
	assert.False(t, ok,
		"fsCorpus has no lexical half; implementing this would make every search look uncovered")
}

// TestCoverage_UncoveredRequiresResults: a search that returned NOTHING is not "uncovered"
// — there was nothing to cover. Zero results is its own condition and conflating the two
// would double-count it.
func TestCoverage_UncoveredRequiresResults(t *testing.T) {
	assert.False(t, SearchCoverage{Covered: 0, Total: 0, Known: true}.Uncovered())
	assert.True(t, SearchCoverage{Covered: 0, Total: 1, Known: true}.Uncovered())
	assert.False(t, SearchCoverage{Covered: 0, Total: 10}.Uncovered(), "not Known")
}
