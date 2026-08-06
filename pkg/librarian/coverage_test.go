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

// Lexical coverage is OBSERVING-ONLY (2026-08-05).
//
// The consolidation detector shipped active on planted evidence and was inert until a
// real question exposed it. This ships the opposite way round, and the most important
// property to pin is the negative one: recording the signal changes nothing. A test that
// only checked the counts would pass just as well on a build that had started refusing.

// coveringCorpus is a corpus that implements LexicalCoverage and reports whatever it is
// told to, so a test can drive the exact condition a refusal would key on.
type coveringCorpus struct {
	root     string
	cov      SearchCoverage
	searches int
}

func (c *coveringCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	c.searches++
	var hits []Hit
	for i := 0; i < c.cov.Total; i++ {
		hits = append(hits, Hit{Path: fmt.Sprintf("docs/d%d.md", i)})
	}
	return hits, nil
}
func (c *coveringCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *coveringCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }
func (c *coveringCorpus) CoverageOfLastSearch() SearchCoverage          { return c.cov }

// plainCorpus implements Corpus and NOT LexicalCoverage — fsCorpus's shape.
type plainCorpus struct{ root string }

func (c *plainCorpus) Search(_ context.Context, _ string, _ int) ([]Hit, error) {
	return []Hit{{Path: "docs/d0.md"}, {Path: "docs/d1.md"}}, nil
}
func (c *plainCorpus) Read(_ context.Context, path string, _, _ int) ([]byte, error) {
	return os.ReadFile(filepath.Join(c.root, path))
}
func (c *plainCorpus) List(context.Context, string) ([]Entry, error) { return nil, nil }

func coverageCorpusRoot(t *testing.T, n int) string {
	t.Helper()
	root := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(root, "docs"), 0o755))
	for i := 0; i < n; i++ {
		require.NoError(t, os.WriteFile(filepath.Join(root, fmt.Sprintf("docs/d%d.md", i)),
			[]byte("# doc\nnothing here bears on the question.\n"), 0o644))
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

// TestCoverage_NothingRefuses is the property this directive exists to guarantee. Six
// consecutive fully-uncovered searches — beyond any candidate rule discussed — and the
// loop must run to its natural end with the model's own answer.
func TestCoverage_NothingRefuses(t *testing.T) {
	root := coverageCorpusRoot(t, 10)
	c := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 0, Total: 10, Known: true}}

	res, err, client := askWithCoverage(t, c, root, 6)

	require.NoError(t, err)
	assert.Equal(t, "the answer is forty", res.Answer,
		"the model's own answer, not a not-found outcome")
	assert.False(t, res.Trace.SearchExhausted, "no refusal of any kind")
	assert.Equal(t, 7, client.calls, "the loop ran to its natural end — six searches then an answer")
	assert.Equal(t, 6, c.searches)

	// And the signal WAS recorded while changing nothing.
	require.Len(t, res.Trace.Coverage, 6)
	assert.Equal(t, 6, res.Trace.CoverageRun, "the run is recorded")
	assert.Equal(t, 6, countUncovered(res.Trace.Coverage))
}

// TestCoverage_SameTrajectoryCoveredOrNot compares the two conditions directly: an
// all-uncovered run and a fully-covered one must produce the identical trajectory. This
// is the assertion that would fail on a build that had started acting on the signal, and
// it is stronger than "no error was returned".
func TestCoverage_SameTrajectoryCoveredOrNot(t *testing.T) {
	root := coverageCorpusRoot(t, 10)

	un := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 0, Total: 10, Known: true}}
	unRes, unErr, unClient := askWithCoverage(t, un, root, 4)

	cov := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 10, Total: 10, Known: true}}
	covRes, covErr, covClient := askWithCoverage(t, cov, root, 4)

	require.NoError(t, unErr)
	require.NoError(t, covErr)
	assert.Equal(t, covRes.Answer, unRes.Answer, "same answer")
	assert.Equal(t, covClient.calls, unClient.calls, "same number of model round-trips")
	assert.Equal(t, covRes.Trace.Steps, unRes.Trace.Steps, "same step count")
	assert.Equal(t, len(covRes.Calls), len(unRes.Calls), "same tool-call sequence length")

	// Only the RECORD differs.
	assert.Equal(t, 4, unRes.Trace.CoverageRun)
	assert.Equal(t, 0, covRes.Trace.CoverageRun)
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
	}{
		{"fully covered", SearchCoverage{Covered: 10, Total: 10, Known: true}, 0, 0, "10/10 10/10 10/10"},
		{"fully uncovered", SearchCoverage{Covered: 0, Total: 10, Known: true}, 3, 3, "0/10 0/10 0/10"},
		{"partly covered is NOT uncovered", SearchCoverage{Covered: 1, Total: 10, Known: true}, 0, 0, "1/10 1/10 1/10"},
		{"unmeasurable", SearchCoverage{}, 0, 0, "? ? ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &coveringCorpus{root: root, cov: tc.cov}
			res, err, _ := askWithCoverage(t, c, root, 3)
			require.NoError(t, err)
			require.Len(t, res.Trace.Coverage, 3)
			assert.Equal(t, tc.wantUncov, countUncovered(res.Trace.Coverage))
			assert.Equal(t, tc.wantRun, res.Trace.CoverageRun)
			assert.Equal(t, tc.wantRendered, formatCoverage(res.Trace.Coverage))
		})
	}
}

// TestCoverage_UnmeasurableNeitherExtendsNorBreaksARun: an unmeasurable search says
// nothing, so it must not be read as either evidence. The searches on each side stay
// adjacent.
func TestCoverage_UnmeasurableNeitherExtendsNorBreaksARun(t *testing.T) {
	l := newCoverageLog()
	l.observe(SearchCoverage{Covered: 0, Total: 10, Known: true})
	l.observe(SearchCoverage{}) // unmeasurable
	l.observe(SearchCoverage{Covered: 0, Total: 10, Known: true})
	obs, run := l.stat()
	assert.Len(t, obs, 3)
	assert.Equal(t, 2, run, "the two uncovered searches stay adjacent across the unmeasurable one")

	// And it does not itself start a run.
	l2 := newCoverageLog()
	l2.observe(SearchCoverage{})
	l2.observe(SearchCoverage{})
	_, run2 := l2.stat()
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
	for i, cv := range res.Trace.Coverage {
		assert.False(t, cv.Known, "search %d must be UNMEASURABLE, not uncovered", i)
		assert.False(t, cv.Uncovered(), "search %d must never count as uncovered", i)
	}
	assert.Zero(t, res.Trace.CoverageRun, "no run can accumulate without the capability")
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
