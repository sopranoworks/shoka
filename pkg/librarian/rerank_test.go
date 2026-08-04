package librarian

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
)

// rerankClient returns a canned reply (or an error) and counts calls.
type rerankClient struct {
	reply  string
	err    error
	calls  int
	prompt string
}

func (c *rerankClient) CreateMessage(_ context.Context, p llm.CreateMessageParams) (llm.Message, error) {
	c.calls++
	if len(p.Messages) > 0 && len(p.Messages[0].Content) > 0 {
		c.prompt = p.Messages[0].Content[0].Text
	}
	if c.err != nil {
		return llm.Message{}, c.err
	}
	return llm.Message{Role: llm.RoleAssistant, Content: []llm.Block{{Type: llm.BlockText, Text: c.reply}}}, nil
}

func rrHits(n int) []Hit {
	out := make([]Hit, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Hit{Path: fmt.Sprintf("doc-%02d.md", i), Snippet: fmt.Sprintf("body %d", i)})
	}
	return out
}

func paths(hits []Hit) []string {
	out := make([]string, len(hits))
	for i, h := range hits {
		out[i] = h.Path
	}
	return out
}

func newTestReranker(c llm.Client) *reranker {
	return newReranker(c, "does the handler pick its own model?", slog.New(slog.DiscardHandler))
}

func TestRerank_PutsPicksFirstAndDropsNothing(t *testing.T) {
	c := &rerankClient{reply: "3,1"}
	rr := newTestReranker(c)
	in := rrHits(5)

	out := rr.order(context.Background(), "q", in, nil)

	assert.Equal(t, []string{"doc-02.md", "doc-00.md", "doc-01.md", "doc-03.md", "doc-04.md"}, paths(out),
		"picks lead in the model's order; everything else keeps its ranked order")
	assert.Len(t, out, len(in), "reranking selects an ORDER, it never filters")
}

// The failure modes. Each must return the input untouched: a reranker that cannot
// rerank must never fail a search and never empty a result set — it calls the same
// model that is already capable of returning nothing.
func TestRerank_FailureModesKeepTheRankedOrder(t *testing.T) {
	in := rrHits(6)
	for _, tc := range []struct {
		name   string
		client *rerankClient
	}{
		{"call fails", &rerankClient{err: errors.New("connection refused")}},
		{"empty reply", &rerankClient{reply: ""}},
		{"unparseable reply", &rerankClient{reply: "I am unable to help with that request."}},
		{"all indices out of range", &rerankClient{reply: "91,92,93"}},
		{"only whitespace", &rerankClient{reply: "   \n  "}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := newTestReranker(tc.client).order(context.Background(), "q", in, nil)
			assert.Equal(t, paths(in), paths(out), "the fused ordering is a perfectly good answer")
			assert.Len(t, out, len(in))
		})
	}
}

// A reasoning model narrates before answering. The numbers are on the last line.
func TestRerank_ReadsTheAnswerFromTheEnd(t *testing.T) {
	c := &rerankClient{reply: "Let me think. Passage 5 mentions 3 handlers and 2 orders.\nSo the answer is:\n4,2"}
	out := newTestReranker(c).order(context.Background(), "q", rrHits(6), nil)
	assert.Equal(t, []string{"doc-03.md", "doc-01.md"}, paths(out)[:2])
}

func TestRerank_PartialAndDuplicateIndicesAreSalvaged(t *testing.T) {
	c := &rerankClient{reply: "2,2,99,4"}
	out := newTestReranker(c).order(context.Background(), "q", rrHits(6), nil)
	assert.Equal(t, []string{"doc-01.md", "doc-03.md"}, paths(out)[:2],
		"a partially usable ordering is still an ordering")
	assert.Len(t, out, 6)
}

// A run re-issues the same query several times — the measured trajectory made 9
// searches with 6 distinct queries. A repeat must not be paid for twice.
func TestRerank_CachesPerQuery(t *testing.T) {
	c := &rerankClient{reply: "2"}
	rr := newTestReranker(c)
	in := rrHits(4)
	for i := 0; i < 3; i++ {
		out := rr.order(context.Background(), "same query", in, nil)
		assert.Equal(t, "doc-01.md", out[0].Path)
	}
	_ = rr.order(context.Background(), "different query", in, nil)
	assert.Equal(t, 2, c.calls, "one call per DISTINCT query")
}

func TestRerank_NilRerankerAndTrivialSetsAreNoOps(t *testing.T) {
	in := rrHits(3)
	var nilRR *reranker
	assert.Equal(t, paths(in), paths(nilRR.order(context.Background(), "q", in, nil)))

	c := &rerankClient{reply: "1"}
	one := rrHits(1)
	assert.Equal(t, paths(one), paths(newTestReranker(c).order(context.Background(), "q", one, nil)))
	assert.Equal(t, 0, c.calls, "nothing to reorder, nothing to spend a round-trip on")
}

// The candidate set is bounded, and the passage shown for each candidate comes
// from the hit's OFFSET — which after R1 points at the matching passage, not the
// document's title page.
func TestRerank_BoundsCandidatesAndReadsAtTheOffset(t *testing.T) {
	c := &rerankClient{reply: "1"}
	rr := newTestReranker(c)
	in := rrHits(40)
	in[7].Offset = 79

	var gotOffset int
	read := func(_ context.Context, path string, offset, limit int) ([]byte, error) {
		if path == "doc-07.md" {
			gotOffset = offset
		}
		return []byte("passage at " + path), nil
	}
	out := rr.order(context.Background(), "q", in, read)

	assert.Len(t, out, 40, "bounding the PROMPT never shrinks the result")
	assert.Equal(t, 79, gotOffset, "the excerpt is read at the matched passage")
	assert.Contains(t, c.prompt, "[30] doc-29.md", "the last candidate offered")
	assert.NotContains(t, c.prompt, "doc-30.md", "beyond rerankCandidates")
	assert.Contains(t, c.prompt, "passage at doc-07.md")
}

// A read error must not drop a candidate from the prompt — it falls back to the
// snippet the hit already carries.
func TestRerank_ReadErrorFallsBackToTheSnippet(t *testing.T) {
	c := &rerankClient{reply: "1"}
	read := func(context.Context, string, int, int) ([]byte, error) {
		return nil, errors.New("unreadable")
	}
	_ = newTestReranker(c).order(context.Background(), "q", rrHits(3), read)
	assert.Contains(t, c.prompt, "body 0")
	assert.Equal(t, 3, strings.Count(c.prompt, ".md\n"), "every candidate is still offered")
}

func TestLibrarian_RerankIsOffByDefault(t *testing.T) {
	l := New(&rerankClient{}, 4)
	require.False(t, l.RerankEnabled(),
		"measured: it improves retrieval and regresses synthesis, so it is opt-in")
	l.SetRerank(true)
	assert.True(t, l.RerankEnabled())
	l.SetRerank(false)
	assert.False(t, l.RerankEnabled())
}

// TestTruncatePreservingRecency_KeepsTheNewestAcrossTheWholeSet is the rule the
// post-rerank trim has to obey. Reranking fetches a WIDE candidate set and cuts it
// back afterwards; cutting by position alone throws away the slot reserved for the
// newest matching document, and the symptom is a stale answer given confidently.
// The temporal-same-day gate caught exactly that when this trim was first written.
func TestTruncatePreservingRecency_KeepsTheNewestAcrossTheWholeSet(t *testing.T) {
	hits := []Hit{
		{Path: "2026-01-01-a.md"},
		{Path: "2026-01-02-b.md"},
		{Path: "2026-01-03-c.md"},
		{Path: "2026-01-04-d.md"},
		{Path: "2026-07-30-corrective.md"}, // newest, beyond the cut
	}
	got := TruncatePreservingRecency(hits, 3)
	require.Len(t, got, 3)
	assert.Equal(t, []string{"2026-01-01-a.md", "2026-01-02-b.md", "2026-07-30-corrective.md"}, paths(got),
		"the last slot goes to the newest dated hit, not to the next one in order")

	// Already within the limit, or no limit: untouched.
	assert.Equal(t, paths(hits), paths(TruncatePreservingRecency(hits, 5)))
	assert.Equal(t, paths(hits), paths(TruncatePreservingRecency(hits, 0)))
}
