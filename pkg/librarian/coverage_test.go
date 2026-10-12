package librarian

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// Lexical coverage decides NOTHING (2026-08-05; the rule over it deleted 2026-09-09).
//
// It shipped observing-only, was wired to a refusal on 2026-08-08, and is observing-only
// again. What this file used to pin, and where each pin went:
//
//   - **TestCoverage_RefusesAfterTwoUncovered** asserted that a model which would have
//     searched six times stops after two, with the honest statement instead of a synthesis.
//     RE-PINNED with the OPPOSITE assertion below (TestCoverage_UncoveredSearchesRunToCompletion):
//     it is the unit form of what 2026-09-09 measured on the product, where two searches
//     returning twenty documents each were declined over a corpus about its own subject.
//   - **TestCoverage_CountsAreRight** pinned the arithmetic of the run, the count and the
//     rendering. RE-PINNED on the rendering alone, which is all that is left; the
//     "fully uncovered" row now runs its three searches instead of stopping at two.
//   - **TestCoverage_UnmeasurableNeitherExtendsNorBreaksARun** asserted that an
//     unmeasurable search neither extended nor broke an uncovered run. RETIRED with the
//     run; the property it protected — Known false is not zero coverage — is re-pinned as
//     TestCoverage_UnmeasurableIsNotZero.
//   - **TestCoverage_UncoveredRequiresResults** asserted that a query with no terms is not
//     uncovered and that Known false never is. RETIRED with the predicate.
//
// The rest are unchanged in what they assert: a covered question is untouched, a corpus
// without the capability yields no signal, and fsCorpus does not implement it.

// coveringCorpus is a corpus that implements LexicalCoverage and reports whatever it is
// told to, so a test can drive the exact condition a refusal would key on.
type coveringCorpus struct {
	root     string
	cov      SearchCoverage
	searches int
	// hits is how many documents each search returns. It defaults to the coverage's
	// Total, which is what every case wanted while a search's result count and its term
	// count were both "how big is this". They are different questions now that emptiness
	// is what stops the loop: an UNMEASURABLE coverage has Total 0 and would otherwise
	// make its corpus return nothing, which is a different case entirely.
	hits int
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
	n := c.hits
	if n == 0 {
		n = c.cov.Total
	}
	var hits []Hit
	for i := 0; i < n; i++ {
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

// TestCoverage_UncoveredSearchesRunToCompletion is the deletion, at the unit the old rule
// fired at. Six searches, every one of them reporting that the corpus holds NONE of the
// query's terms, and every one of them returning ten documents: the loop runs all six and
// the model answers.
//
// It is the same fixture the retired TestCoverage_RefusesAfterTwoUncovered used, with the
// verdict inverted. That test asserted the loop stopped at the second search; on the
// product this shape is a corpus of 425 documents about Shoka declining "What is Shoka?"
// with twenty rows in hand (2026-09-09). A search that returned ten documents is not a
// search that found nothing, whatever a statistic over the query's terms says.
func TestCoverage_UncoveredSearchesRunToCompletion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_UncoveredSearchesRunToCompletion")()
	root := coverageCorpusRoot(t, 10)
	c := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 0, Total: 10, Known: true}}

	res, err, client := askWithCoverage(t, c, root, 6)

	require.NoError(t, err)
	assert.False(t, res.Trace.SearchExhausted,
		"nothing decides not-found from a statistic about terms")
	assert.Equal(t, "the answer is forty", res.Answer, "the model's own answer")
	assert.Equal(t, 6, c.searches, "all six searches ran")
	assert.Equal(t, 7, client.calls)
	require.Len(t, res.Trace.Coverage, 6, "and every one is still OBSERVED")
	for i, cv := range res.Trace.Coverage {
		assert.True(t, cv.Known, "search %d is measured", i)
		assert.Zero(t, cv.Covered, "search %d holds none of the query's terms", i)
	}
}

// TestCoverage_CoveredSearchesRunToCompletion is the other direction, and the one that
// matters more: when the query's terms DO appear, the loop is untouched.
func TestCoverage_CoveredSearchesRunToCompletion(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_CoveredSearchesRunToCompletion")()
	root := coverageCorpusRoot(t, 10)

	cov := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 10, Total: 10, Known: true}}
	covRes, covErr, covClient := askWithCoverage(t, cov, root, 4)

	require.NoError(t, covErr)
	assert.False(t, covRes.Trace.SearchExhausted, "a covered question is never refused")
	assert.Equal(t, "the answer is forty", covRes.Answer, "the model's own answer")
	assert.Equal(t, 4, cov.searches, "all four searches ran")
	assert.Equal(t, 5, covClient.calls)

	// A PARTIALLY covered search is not uncovered either: one lexical hit is enough.
	part := &coveringCorpus{root: root, cov: SearchCoverage{Covered: 1, Total: 10, Known: true}}
	partRes, partErr, _ := askWithCoverage(t, part, root, 4)
	require.NoError(t, partErr)
	assert.False(t, partRes.Trace.SearchExhausted)
	assert.Equal(t, 4, part.searches)
}

// TestCoverage_EveryObservationIsRecordedAndRendered pins what is left: an observation per
// search, in order, rendered for the log line. The counts are the corpus's own; nothing
// derives a verdict from them, and every row now runs its three searches.
func TestCoverage_EveryObservationIsRecordedAndRendered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_EveryObservationIsRecordedAndRendered")()
	root := coverageCorpusRoot(t, 10)
	for _, tc := range []struct {
		name         string
		cov          SearchCoverage
		wantRendered string
	}{
		{"fully covered", SearchCoverage{Covered: 10, Total: 10, Known: true}, "10/10 10/10 10/10"},
		{"fully uncovered", SearchCoverage{Covered: 0, Total: 10, Known: true}, "0/10 0/10 0/10"},
		{"partly covered", SearchCoverage{Covered: 1, Total: 10, Known: true}, "1/10 1/10 1/10"},
		// Ten documents per search, and no measurement of them: the row exists to show
		// that an unmeasurable observation is still recorded, still rendered as "?",
		// and still stops nothing.
		{"unmeasurable", SearchCoverage{}, "? ? ?"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &coveringCorpus{root: root, cov: tc.cov, hits: 10}
			res, err, _ := askWithCoverage(t, c, root, 3)
			require.NoError(t, err)
			assert.False(t, res.Trace.SearchExhausted, "no observation stops the loop")
			require.Len(t, res.Trace.Coverage, 3, "one observation per search, always")
			assert.Equal(t, tc.wantRendered, formatCoverage(res.Trace.Coverage))
		})
	}
}

// TestCoverage_UnmeasurableIsNotZero is the hazard Known is carried for, and it outlives
// the rule it was introduced against: a corpus that could not be measured must never be
// readable as one that measured zero. No rule reads this any more, so what it protects is
// the READER — a log line and a trace that could not tell the two apart would report an
// embedder-less deployment as a corpus holding none of anybody's words.
func TestCoverage_UnmeasurableIsNotZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_UnmeasurableIsNotZero")()
	unknown := SearchCoverage{}
	zero := SearchCoverage{Covered: 0, Total: 10, Known: true}

	assert.Equal(t, "?", formatCoverage([]SearchCoverage{unknown}))
	assert.Equal(t, "0/10", formatCoverage([]SearchCoverage{zero}))
	assert.Zero(t, unknown.CoveredFraction(), "an unmeasured share is zero and means nothing")
	assert.Zero(t, zero.CoveredFraction())
	assert.NotEqual(t, formatCoverage([]SearchCoverage{unknown}), formatCoverage([]SearchCoverage{zero}),
		"the two must never render alike")
}

// TestCoverage_NoTermStatisticReachesADecision is the directive's grep, as a pin. The three
// files that decide anything about stopping — the loop, the memo it reads and the outcome
// it writes — must not read a term statistic at all, and the deleted names must be back
// nowhere in the package.
//
// Comment lines are excluded on purpose: every one of these files EXPLAINS the deleted rule
// at length, and a pin that could not tell an explanation from a branch would forbid the
// record.
func TestCoverage_NoTermStatisticReachesADecision(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_NoTermStatisticReachesADecision")()
	code := func(t *testing.T, name string) []string {
		t.Helper()
		b, err := os.ReadFile(name)
		require.NoError(t, err)
		var out []string
		for _, ln := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(strings.TrimSpace(ln), "//") {
				continue
			}
			out = append(out, ln)
		}
		return out
	}

	for _, f := range []string{"loop.go", "served.go", "notfound.go"} {
		for i, ln := range code(t, f) {
			assert.NotContains(t, ln, "Covered", "%s:%d reads a coverage count", f, i+1)
			assert.NotContains(t, ln, "IDF", "%s:%d reads an idf", f, i+1)
		}
	}

	names, err := filepath.Glob("*.go")
	require.NoError(t, err)
	checked := 0
	for _, f := range names {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		checked++
		for i, ln := range code(t, f) {
			assert.NotContains(t, ln, "Uncovered", "%s:%d — the predicate is deleted", f, i+1)
			assert.NotContains(t, ln, "searchExhaustion", "%s:%d — the type is deleted", f, i+1)
		}
	}
	require.Greater(t, checked, 10, "the sweep must actually have read the package")
}

// TestCoverage_NoCapabilityYieldsNoSignal is the safety property the interface exists for.
// A corpus without a lexical half must record NOTHING as uncovered — reporting zero
// coverage would be byte-identical to the firing condition.
func TestCoverage_NoCapabilityYieldsNoSignal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_NoCapabilityYieldsNoSignal")()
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
	}
}

// TestCoverage_FSCorpusDoesNotImplementIt pins §1.3 against the real built-in corpus
// rather than a stand-in, because that is the one that ships.
func TestCoverage_FSCorpusDoesNotImplementIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCoverage_FSCorpusDoesNotImplementIt")()
	var c Corpus = NewFSCorpus(t.TempDir())
	_, ok := c.(LexicalCoverage)
	assert.False(t, ok,
		"fsCorpus has no lexical half; implementing this would make every search look uncovered")
}

// ProjectDocuments: this stand-in's project holds no documents.
func (c *coveringCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }

// ProjectDocuments: this stand-in's project holds no documents.
func (c *plainCorpus) ProjectDocuments(context.Context) ([]string, error) { return nil, nil }
