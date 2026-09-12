package librariansrc_test

// What a real project does with a question about its own subject (2026-09-02; the bar
// DELETED 2026-09-09).
//
// # What this file was
//
// `772ea188` established that a project of three or fewer documents declines every question
// after two searches, and `open.md` item S carried it as a small-corpus defect. Measuring the
// shape found it was not a small-corpus defect: `idf(d)` is `log((N+1)/(d+0.5))`, so the
// rule's comparison — the best present term against HALF what an absent term would score —
// was exactly `(d+0.5)^2 < (N+1)/2`. **Halving a logarithm takes a square root of a count.**
// The bar was replaced on 2026-09-02 by this corpus's own median document frequency, and
// these were the measurements that decided it.
//
// # And what happened to it
//
// The bar is gone, with the whole predicate (pkg/librarian/coverage.go). Measured on the
// product on 2026-09-09, the median bar declined `What is Shoka?` over 425 documents every
// one of which holds `shoka`. The pins go as follows, none in silence:
//
//   - **TestGate_TheBarIsTheCorpusOwnMedianAndNotItsSize** planted one `rare` word in one
//     document of corpora of 1..100 documents and asserted that `rare` clears the bar at
//     every size while `common` — a word in every document — does not from three documents
//     up, and that IDFHalf is log 2 whatever N is. RETIRED: it is a test of a bar, all of it,
//     and there is no bar. The arithmetic it establishes is not lost — it is written out in
//     coverage.go and in `reports/2026-09-02-*`.
//   - **TestGate_ARealProjectIsNotDeclinedForItsSize** measured one real 113-document project
//     at six sizes and asserted `Uncovered()` false at each. RE-PINNED below, and it is now
//     the stronger statement: the same project, the same question, the same six sizes, driven
//     through `librarian.Ask` — the loop ANSWERS, and the caller never sees Shoka's
//     statement. That is item Y's pin.
//   - **TestGate_ASmallProjectAnswersAQuestionAboutItsOwnContents** drove a three-document
//     project through the real path, both directions. KEPT, both arms, and the second arm now
//     declines through EMPTINESS rather than through a predicate — same outcome, reached by
//     the loop having been given nothing to read.
//
// # Nothing here contacts anything
//
// Every corpus is built into a `t.TempDir()` store. Where a real project is used its
// documents are COPIED in — `test_data/` is opened read-only and written by nothing, so it
// stays clean — and every figure comes from the shipped instrument.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// TestGate_ARealProjectAnswersAQuestionAboutItsOwnSubject is item Y's pin, at six sizes.
//
// One real project, one real question it answers, and the whole loop: `librarian.Ask`, the
// real guard, the real corpus adapter, a real store. `recommended` sits at df 13 of 113 —
// what a content word looks like on topically coherent writing.
//
// RE-PINNED 2026-09-09. It used to assert `Uncovered()` false at each size, which is a
// statement about a predicate; it now asserts what a reader gets, which is the statement the
// predicate was standing between the reader and. The coverage is still logged at every size,
// because the point is that it says whatever it says and the loop answers anyway.
func TestGate_ARealProjectAnswersAQuestionAboutItsOwnSubject(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_ARealProjectAnswersAQuestionAboutItsOwnSubject")()
	const root = "../../test_data/data/rohrpost/rohrpost-dev"
	const question = "What is the recommended agent harness?"

	// open.md item CE: a pin over test_data is a NOT CHECKED skip when the material is
	// absent, never a hard failure — the same rule
	// TestNoIndexExceedsTheWidthOverTheOperatorsProjects and
	// TestTheExcerptOfAOneIndexChunkAtTheCapIsTheHeadOverTheOperatorsProjects already
	// follow, applied here for the first time. Failing every clone without the
	// operator's own projects would be red on a fact about that machine, not about a
	// defect; a loud, unmissable skip says exactly what went unchecked instead.
	if _, err := os.Stat(root); err != nil {
		t.Skipf("NOT CHECKED: %s is absent, so this project's own subject was never asked (%v)", root, err)
	}

	var all []string
	require.NoError(t, filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() || !strings.HasSuffix(p, ".md") {
			return err
		}
		all = append(all, p)
		return nil
	}))
	sort.Strings(all)
	require.GreaterOrEqual(t, len(all), 113, "the fixture project shrank; this measurement is about its size")

	for _, limit := range []int{5, 10, 20, 40, 80, len(all)} {
		files := map[string]string{}
		for _, p := range all[:limit] {
			b, err := os.ReadFile(p)
			require.NoError(t, err)
			files["doc/"+strings.ReplaceAll(strings.TrimPrefix(p, root+"/"), "/", "-")] = string(b)
		}
		p := newBarProbe(t, fmt.Sprintf("real%03d", limit), files)
		c := p.coverage(t, question)

		l := librarian.New(&searchingClient{query: question, searches: 2,
			answer: "The recommended harness is the one the project's own notes name."}, 6).
			WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil)))
		res, err := l.Ask(context.Background(), librarian.Request{
			Question: question, Root: ".",
			Corpus: librariansrc.NewCorpus(p.s, p.ns, p.proj)})
		require.NoError(t, err)

		t.Logf("%-3d documents  covered=%d/%d  answered=%v",
			p.docs, c.Covered, c.Total, !res.Trace.SearchExhausted)
		assert.Falsef(t, res.Trace.SearchExhausted,
			"%d documents: a real project told the reader nothing was found, for a question "+
				"it answers", p.docs)
		assert.NotContainsf(t, res.Answer, "did not find material answering this question",
			"%d documents: the caller got Shoka's statement instead of an answer", p.docs)
	}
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
// This is the product statement item S is about, asserted rather than argued: `librarian.Ask`,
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
		t.Logf("%q over %d documents: covered=%d/%d",
			q, p.docs, c.Covered, c.Total)

		res := ask(t, q)
		t.Logf("  answer: %q", res.Answer)
		assert.False(t, res.Trace.SearchExhausted,
			"a three-document project declining a question its own documents answer is item S")
		assert.NotContains(t, res.Answer, "did not find material answering this question",
			"the caller got Shoka's not-found statement instead of an answer")
		assert.Contains(t, res.Answer, "8443", "the loop returned what the backend wrote")
	})

	t.Run("a question with no material at all is still DECLINED", func(t *testing.T) {
		// Without this arm the change above is indistinguishable from deleting the outcome
		// altogether. It declines through EMPTINESS now: retrieval returns nothing twice,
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
