package librariansrc_test

// What the refusal rule's bar is, and what it does to a real project.
//
// # What happened
//
// `idf(d)` is `log((N+1)/(d+0.5))`, so that comparison — the best present term
// against HALF what an absent term would score — is exactly `(d+0.5)^2 < (N+1)/2`: the
// corpus has to hold one of the query's terms in fewer than `sqrt((N+1)/2)` DOCUMENTS.
//
// The bar is what a term in HALF the corpus's documents would carry: this corpus's own
// median document frequency, computed by the producer, scale-free by construction. These
// pins hold it.
//
// # Nothing here contacts anything
//
// Every corpus is built into a `t.TempDir()` store. Where a real project is used its
// documents are COPIED in, so the original is left untouched, and every figure comes from
// the shipped instrument: `Corpus.Search` then `CoverageOfLastSearch`, with `QueryTermStats`
// for the per-term table.

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"sort"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc"
	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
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
	require.True(t, s.WaitForWAL(300*time.Second))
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

// oldBarUncovered is the comparison against half an absent term's score, kept here so
// every claim about how the bars differ is measured against it rather than remembered.
//
// It is a COPY on purpose and it is the only one: it describes a rule that no longer exists,
// so there is nothing for it to drift from.
func oldBarUncovered(c librarian.SearchCoverage) bool {
	if c.Covered == 0 {
		return true
	}
	return c.IDFAbsent > 0 && 2*c.IDFPresent <= c.IDFAbsent
}

// TestGate_TheBarIsTheCorpusOwnMedianAndNotItsSize is the shape, measured on the instrument.
//
// A planted corpus of N documents in which exactly ONE holds the word `rare`: the most
// distinguishing term a corpus of that size can hold. Under the median bar `rare`
// clears it at every size, because the bar is a median and not a function of N. Under the
// half-of-absent one it clears it only from four documents up — and
// the same law is why a term in a fixed FRACTION of a corpus fails it at large N.
func TestGate_TheBarIsTheCorpusOwnMedianAndNotItsSize(t *testing.T) {
	sizes := []int{1, 2, 3, 4, 6, 10, 20, 50, 100}
	oldRefused := 0
	for _, n := range sizes {
		files := map[string]string{}
		for i := 0; i < n; i++ {
			body := fmt.Sprintf("# Doc %03d\n\ncommon own%d\n", i, i)
			if i == 0 {
				body += "rare\n"
			}
			files[fmt.Sprintf("d/%03d.md", i)] = body
		}
		p := newBarProbe(t, fmt.Sprintf("size%03d", n), files)
		require.Equal(t, n, p.docs)

		rare := p.coverage(t, "rare")
		common := p.coverage(t, "common")
		t.Logf("N=%-3d  \"rare\"   idfPresent=%.4f bar=%.4f absent=%.4f  UNCOVERED=%-5v (old rule: %v)\n"+
			"       \"common\" idfPresent=%.4f                             UNCOVERED=%-5v",
			n, rare.IDFPresent, rare.IDFHalf, rare.IDFAbsent, rare.Uncovered(), oldBarUncovered(rare),
			common.IDFPresent, common.Uncovered())

		assert.Falsef(t, rare.Uncovered(),
			"N=%d: the one word in exactly one of this corpus's documents is reported as "+
				"nothing the corpus is about, so no query against it can be covered — which "+
				"is the small-corpus defect", n)
		// A word in every document is excluded from THREE documents up. At one and two
		// there is no minority for any term to sit in, so the half is not a question this
		// corpus can answer and only "no term present at all" decides — which is why a
		// two-document project answers questions about its own contents at all.
		if n > 2 {
			assert.Truef(t, common.Uncovered(),
				"N=%d: a word in EVERY document clears the bar, so the rule no longer "+
					"excludes the terms it exists to exclude", n)
		} else {
			assert.Falsef(t, common.Uncovered(),
				"N=%d: this corpus has no minority, so the informativeness half has no "+
					"reachable yes and must return nothing rather than a refusal", n)
		}
		// The bar is the median and nothing else, so it does not move with N.
		assert.InDeltaf(t, math.Ln2, rare.IDFHalf, 1e-9,
			"N=%d: the bar is this corpus's median document frequency on its own instrument, "+
				"and that is the same value at every size — a bar that moves with N is the "+
				"square-root law this replaced", n)
		if oldBarUncovered(rare) {
			oldRefused++
		}
	}
	assert.Positivef(t, oldRefused,
		"the old bar refused none of these, so this table demonstrates no change; it refused "+
			"the sizes below four")
	t.Logf("corpus sizes at which the OLD bar refused the most distinguishing term possible: "+
		"%d of %d", oldRefused, len(sizes))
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
		t.Logf("%q over %d documents: covered=%d/%d idfPresent=%.4f bar=%.4f UNCOVERED=%v (old rule: %v)",
			q, p.docs, c.Covered, c.Total, c.IDFPresent, c.IDFHalf, c.Uncovered(), oldBarUncovered(c))
		require.Truef(t, oldBarUncovered(c),
			"the old rule answered this, so the before-and-after below shows nothing")

		res := ask(t, q)
		t.Logf("  answer: %q", res.Answer)
		assert.False(t, res.Trace.SearchExhausted,
			"a three-document project declined a question its own documents answer, so the caller is told the material is not there")
		assert.NotContains(t, res.Answer, "did not find material answering this question",
			"the caller got Shoka's not-found statement instead of an answer")
		assert.Contains(t, res.Answer, "8443", "the loop returned what the backend wrote")
	})

	t.Run("a question nothing in it touches is still DECLINED", func(t *testing.T) {
		// The FIRST half of the rule, which needs no bar at all. Without
		// this arm the arm above is indistinguishable from there being no detector.
		const q = "retention policy audit logs"
		c := p.coverage(t, q)
		t.Logf("%q over %d documents: covered=%d/%d UNCOVERED=%v", q, p.docs, c.Covered, c.Total, c.Uncovered())
		require.Zero(t, c.Covered, "this arm is about the no-term-present half")

		res := ask(t, q)
		t.Logf("  answer: %q", res.Answer)
		assert.True(t, res.Trace.SearchExhausted,
			"none of the query's terms occurs anywhere in this corpus and the loop answered anyway")
		assert.Contains(t, res.Answer, "did not find material answering this question")
	})
}
