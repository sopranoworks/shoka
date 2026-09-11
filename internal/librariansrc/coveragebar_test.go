package librariansrc_test

// What a real project does with a question about its own subject.
//
// # Why there is no bar
//
// `idf(d)` is `log((N+1)/(d+0.5))`, so the rule's comparison — the best present
// term against HALF what an absent term would score — was exactly `(d+0.5)^2 < (N+1)/2`.
//
// # Nor a bar at the median
//
// There is no bar and no predicate (pkg/librarian/coverage.go). A bar at the median
// document frequency declines `What is Shoka?` over hundreds of documents every
// one of which holds `shoka`. The pins are as follows:
//
//   - No test is of a bar, because there is no bar. The arithmetic of one is written out
//     in coverage.go.
//   - **TestGate_ARealProjectIsNotDeclinedForItsSize** drives one real project, one
//     question, at six sizes through `librarian.Ask` — the loop ANSWERS, and the caller
//     never sees Shoka's statement.
//   - **TestGate_ASmallProjectAnswersAQuestionAboutItsOwnContents** drives a three-document
//     project through the real path, both directions. The second arm
//     declines through EMPTINESS rather than through a predicate: the loop is given
//     nothing to read.
//
// # Nothing here contacts anything
//
// Every corpus is built into a `t.TempDir()` store.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// barProbe is a corpus built into a real store, with the coverage of any query measurable
// through the path the loop reads.
type barProbe struct {
	s        *storage.FSGitStorage
	ns, proj string
	docs     int
}

func newBarProbe(t *testing.T, name string, files map[string]string) *barProbe {
	t.Helper()
	s, err := storage.NewFSGitStorage(t.TempDir())
	require.NoError(t, err)
	t.Cleanup(func() { s.Close() })
	const ns = "bar"
	require.NoError(t, s.CreateProject(ns, name))
	w := libbench.NewStoreWriter(s, ns, name)
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		require.NoError(t, w.Write(p, files[p]))
	}
	require.True(t, s.WaitForWAL(storage.WALDrainCeilingBulk))
	return &barProbe{s: s, ns: ns, proj: name, docs: w.Count()}
}

func (p *barProbe) coverage(t *testing.T, query string) librarian.SearchCoverage {
	t.Helper()
	cp := librariansrc.NewCorpus(p.s, p.ns, p.proj)
	_, err := cp.Search(context.Background(), query, 20)
	require.NoError(t, err)
	c := cp.CoverageOfLastSearch()
	require.Truef(t, c.Known, "the coverage of %q was not measurable, so this measures nothing", query)
	return c
}

// searchingClient issues n searches with one query and then answers with a fixed text.
//
// Two searches, because one uncovered search is one observation and the rule declines to
// treat it as evidence. The answer it would give is the point of the "before and after": when
// the loop declines, this text never reaches the caller and Shoka's own statement does.
type searchingClient struct {
	query    string
	searches int
	answer   string
	at       int
}

func (c *searchingClient) CreateMessage(_ context.Context, _ llm.CreateMessageParams) (llm.Message, error) {
	if c.at < c.searches {
		c.at++
		in, err := json.Marshal(map[string]any{"query": c.query, "limit": 5})
		if err != nil {
			return llm.Message{}, err
		}
		return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{
			Type: llm.BlockToolUse, ID: fmt.Sprintf("s%d", c.at), Name: "search", Input: in,
		}}}, nil
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{
		{Type: llm.BlockText, Text: c.answer},
	}}, nil
}

// TestGate_ASmallProjectAnswersAQuestionAboutItsOwnContents drives a three-document project
// through the real path and quotes what the caller gets.
//
// This is the product statement, asserted rather than argued: `librarian.Ask`,
// the real guard, the real corpus adapter, the real loop, a real store. Only the chat backend
// is a stand-in, and what it stands in for is irrelevant here — the question is whether the
// loop lets it answer at all.
func TestGate_ASmallProjectAnswersAQuestionAboutItsOwnContents(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_ASmallProjectAnswersAQuestionAboutItsOwnContents")()
	p := newBarProbe(t, "threedocs", map[string]string{
		"notes/setup.md":  "# Setup\n\nThe deployment runs on port 8443 behind the reverse proxy.\n",
		"notes/people.md": "# People\n\nThe rota for the week is in the shared calendar.\n",
		"notes/budget.md": "# Budget\n\nThe hardware order was approved in March.\n",
	})
	require.Equal(t, 3, p.docs)

	ask := func(t *testing.T, question string) librarian.Result {
		t.Helper()
		l := librarian.New(&searchingClient{query: question, searches: 2,
			answer: "The deployment listens on port 8443."}, 6).
			WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
		res, err := l.Ask(context.Background(), librarian.Request{
			Question: question, Root: ".",
			Corpus: librariansrc.NewCorpus(p.s, p.ns, p.proj)})
		require.NoError(t, err)
		return res
	}

	t.Run("a question its own documents answer is ANSWERED", func(t *testing.T) {
		const q = "Which port does the deployment listen on?"
		c := p.coverage(t, q)
		t.Logf("%q over %d documents: covered=%d/%d idfPresent=%.4f half=%.4f",
			q, p.docs, c.Covered, c.Total, c.IDFPresent, c.IDFHalf)

		res := ask(t, q)
		t.Logf("  answer: %q", res.Answer)
		assert.False(t, res.Trace.SearchExhausted,
			"a three-document project declined a question its own documents answer, so the caller is told the material is not there")
		assert.NotContains(t, res.Answer, "did not find material answering this question",
			"the caller got Shoka's not-found statement instead of an answer")
		assert.Contains(t, res.Answer, "8443", "the loop returned what the backend wrote")
	})

	t.Run("a question with no material at all is still DECLINED", func(t *testing.T) {
		// Without this arm the arm above is indistinguishable from there being no such
		// outcome at all. It declines through EMPTINESS: retrieval returns nothing twice,
		// the loop has been given nothing to read, and Shoka states what was searched.
		const q = "retention policy audit logs"
		c := p.coverage(t, q)
		t.Logf("%q over %d documents: covered=%d/%d", q, p.docs, c.Covered, c.Total)
		require.Zero(t, c.Covered,
			"the fixture must hold none of these words, or the retrieval is not empty")

		res := ask(t, q)
		t.Logf("  answer: %q", res.Answer)
		assert.True(t, res.Trace.SearchExhausted,
			"both halves returned nothing and the loop synthesised anyway")
		assert.Contains(t, res.Answer, "did not find material answering this question")
		assert.Contains(t, res.Answer, "NOT a claim that the corpus does not contain the answer")
		assert.Zero(t, res.Trace.DistinctDocs, "nothing was admitted, so nothing was asked of the model")
	})
}
