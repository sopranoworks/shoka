package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// One document, one passage (2026-08-08).
//
// /v1/rerank returns an ORDERING over a set of documents. fe4c0a4 sent the same document
// twice — the hit's window and its best chunk — and took the MAX of the two scores, which
// asks the endpoint how a passage compares to itself. The consequences were measured: two
// byte-identical pairs in one request score differently by position, and the acceptance
// table read 11/13 on some runs and 12/13 on others from an unchanged tree.
//
// These pin the replacement: the positions are joined into ONE passage within ONE budget,
// every document appears exactly once, and no score is ever compared with another score for
// the same document.

// windowCorpus serves a document whose match and whose answer are far apart. It is
// path-aware: a corpus that returned the same body for every path would let a rival
// candidate read the document under test and score on ITS text.
type windowCorpus struct {
	body  string
	under string
	reads []int
	other map[string]bool
}

func (c *windowCorpus) Search(context.Context, string, int) ([]Hit, error) { return nil, nil }
func (c *windowCorpus) List(context.Context, string) ([]Entry, error)      { return nil, nil }
func (c *windowCorpus) Read(_ context.Context, path string, offset, limit int) ([]byte, error) {
	if c.under != "" && path != c.under {
		if c.other == nil {
			c.other = map[string]bool{}
		}
		c.other[path] = true
		return nil, fmt.Errorf("no such document: %s", path)
	}
	c.reads = append(c.reads, offset)
	return []byte(SliceLines(c.body, offset, limit)), nil
}

// scoringEncoder scores a passage by which marker it contains, and records every passage
// list it was sent, so "how many passages for how many candidates" is checkable.
type scoringEncoder struct {
	marks map[string]float64
	calls int
	seen  [][]string
}

func (e *scoringEncoder) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	e.calls++
	e.seen = append(e.seen, append([]string(nil), passages...))
	out := make([]float64, len(passages))
	for i, p := range passages {
		for mark, s := range e.marks {
			if strings.Contains(p, mark) && s > out[i] {
				out[i] = s
			}
		}
	}
	return out, nil
}

// theTwoPageDocument is the measured shape: the answer near the top, the literal match in
// the trailer, and a great deal of unrelated body between them.
func theTwoPageDocument() string {
	var b strings.Builder
	b.WriteString("---\ntitle: the conversion report\n---\n\nTHE-ANSWER: the value is now true.\n\n")
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&b, "unrelated body line %03d\n", i)
	}
	b.WriteString("## 7. Commit\nTHE-MATCH: the literal the query looked for.\n")
	return b.String()
}

func testReranker(ce CrossEncoder) *reranker {
	return newCrossEncoderReranker(ce, "does the document state the value?",
		slog.New(slog.NewTextHandler(nopWriter{}, &slog.HandlerOptions{Level: slog.LevelError})))
}

// chunkAt boxes a chunk start line. nil and 0 are different things: 0 is the opening chunk,
// which is exactly the case the pointer exists for.
func chunkAt(n int) *int { return &n }

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

// THE CONTRACT: one passage per candidate, always. This is what fe4c0a4 broke and what the
// endpoint requires — a document appears once in the set it is ordered within.
func TestRerankPassage_OneDocumentOnePassage(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := strings.Count(body[:strings.Index(body, "THE-MATCH")], "\n")
	cases := []struct {
		name string
		hit  Hit
	}{
		{"two determined positions", Hit{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(0)}},
		{"one position", Hit{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(matchLine)}},
		{"no chunk position", Hit{Path: "doc.md", Offset: matchLine, ChunkOffset: nil}},
		{"both at line 0", Hit{Path: "doc.md", Offset: 0, ChunkOffset: chunkAt(0)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &windowCorpus{body: body, under: "doc.md"}
			ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9}}
			r := testReranker(ce)
			tc.hit.Snippet = "x"
			hits := []Hit{tc.hit, {Path: "other.md", Snippet: "y"}}
			r.order(context.Background(), "q", hits, c.Read)

			require.Len(t, ce.seen, 1, "one scoring call")
			assert.Len(t, ce.seen[0], len(hits),
				"exactly one passage per candidate — a document never appears twice")
			assert.Len(t, unique(ce.seen[0]), len(ce.seen[0]),
				"and no two candidates send the same passage text")
		})
	}
}

// The passage carries BOTH positions when the corpus determined two, so the case fe4c0a4's
// second window existed for is still covered — without asking the endpoint twice.
func TestRerankPassage_CarriesBothPositionsInOnePassage(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := strings.Count(body[:strings.Index(body, "THE-MATCH")], "\n")
	c := &windowCorpus{body: body, under: "doc.md"}
	ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9}}
	r := testReranker(ce)

	r.order(context.Background(), "q", []Hit{
		{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(0), Snippet: "THE-MATCH"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)

	require.Len(t, ce.seen, 1)
	require.Len(t, ce.seen[0], 2)
	p := ce.seen[0][0]
	assert.Contains(t, p, "THE-ANSWER", "the best chunk's text is in the passage")
	assert.Contains(t, p, "THE-MATCH", "and so is the hit's own window")
	assert.Contains(t, p, passageJoin, "with the elision between them marked")
	assert.Contains(t, c.reads, 0, "the best chunk was read")
	assert.Contains(t, c.reads, matchLine, "and so was the hit")
}

// The budget is per DOCUMENT, not per window: joining two positions must not send more text
// than one position would have.
func TestRerankPassage_TheBudgetIsPerDocument(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&b, "line %03d with enough text on it to overflow any per-window budget\n", i)
	}
	body := b.String()
	c := &windowCorpus{body: body, under: "doc.md"}
	ce := &scoringEncoder{marks: map[string]float64{"line 000": 1}}
	r := testReranker(ce)

	r.order(context.Background(), "q", []Hit{
		{Path: "doc.md", Offset: 200, ChunkOffset: chunkAt(0), Snippet: "x"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)

	require.Len(t, ce.seen, 1)
	two := ce.seen[0][0]
	assert.Contains(t, two, passageJoin)

	// The comparison that matters is against ONE position on the same document: joining
	// two must not buy more text than one would have. Measured rather than bounded by a
	// hand-computed constant, because TruncateToChars appends a marker naming what it
	// dropped and that marker's length is not fixed.
	c2 := &windowCorpus{body: body, under: "doc.md"}
	ce2 := &scoringEncoder{marks: map[string]float64{"line 000": 1}}
	r2 := testReranker(ce2)
	r2.order(context.Background(), "q", []Hit{
		{Path: "doc.md", Offset: 200, ChunkOffset: chunkAt(200), Snippet: "x"},
		{Path: "other.md", Snippet: "y"},
	}, c2.Read)
	require.Len(t, ce2.seen, 1)
	one := ce2.seen[0][0]

	assert.LessOrEqual(t, contentChars(two), rerankPassageChars,
		"the document's text budget is per DOCUMENT, not per window")
	assert.LessOrEqual(t, contentChars(two), contentChars(one),
		"two positions carry no more text than one")
}

// Document order, not hit-first: the passage reads the way the document does.
func TestRerankPassage_PositionsAreJoinedInDocumentOrder(t *testing.T) {
	assert.Equal(t, []int{0, 179}, passageLines(Hit{Offset: 179, ChunkOffset: chunkAt(0)}))
	assert.Equal(t, []int{5, 40}, passageLines(Hit{Offset: 5, ChunkOffset: chunkAt(40)}))
	assert.Equal(t, []int{7}, passageLines(Hit{Offset: 7, ChunkOffset: chunkAt(7)}),
		"one position when the two coincide")
	assert.Equal(t, []int{7}, passageLines(Hit{Offset: 7}),
		"one position when no chunk was determined")
	assert.Equal(t, []int{0}, passageLines(Hit{Offset: 0, ChunkOffset: chunkAt(0)}),
		"line 0 is a position, and coinciding at 0 is still one position")
}

// Identical text from two positions is not repeated inside one passage.
func TestRerankPassage_RepeatedTextIsNotDuplicated(t *testing.T) {
	c := &windowCorpus{body: "---\ntitle: short\n---\nonly a few lines here\nand here\n", under: "d.md"}
	ce := &scoringEncoder{marks: map[string]float64{"few": 3}}
	r := testReranker(ce)
	// Both positions fall past the end, so both reads return nothing and both fall back to
	// the same snippet.
	r.order(context.Background(), "q", []Hit{
		{Path: "d.md", Offset: 99, ChunkOffset: chunkAt(98), Snippet: "a few lines"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)
	require.Len(t, ce.seen, 1)
	assert.NotContains(t, ce.seen[0][0], passageJoin, "one text, so nothing to join")
	assert.Equal(t, 1, strings.Count(ce.seen[0][0], "a few lines"))
}

// Every degrade path returns the ranked order and the search succeeds.
func TestRerankPassage_DegradesToTheRankedOrder(t *testing.T) {
	body := theTwoPageDocument()
	hits := []Hit{
		{Path: "a.md", Offset: 5, ChunkOffset: chunkAt(1), Snippet: "x"},
		{Path: "b.md", Offset: 0, Snippet: "y"},
	}

	t.Run("backend down", func(t *testing.T) {
		c := &windowCorpus{body: body}
		r := testReranker(failingEncoder{})
		out := r.order(context.Background(), "q", hits, c.Read)
		assert.Equal(t, hits[0].Path, out[0].Path)
		_, degraded := r.stat()
		assert.Equal(t, 1, degraded)
	})

	t.Run("wrong number of scores", func(t *testing.T) {
		c := &windowCorpus{body: body}
		r := testReranker(shortEncoder{})
		out := r.order(context.Background(), "q", hits, c.Read)
		assert.Equal(t, hits[0].Path, out[0].Path,
			"a count that does not match the candidates degrades; no score is fabricated")
		_, degraded := r.stat()
		assert.Equal(t, 1, degraded)
	})
}

type failingEncoder struct{}

func (failingEncoder) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, ErrNoCrossEncoder
}

// shortEncoder returns one score fewer than there are passages.
type shortEncoder struct{}

func (shortEncoder) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	return make([]float64, len(passages)-1), nil
}

func unique(ss []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range ss {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// contentChars counts a passage's text, excluding the join and the marker TruncateToChars
// appends to name what it dropped. Those are overhead that predates this change; the budget
// this asserts is over the document text itself.
var passageMarkerRe = regexp.MustCompile(`\n?\[… truncated \d+ chars …\]`)

func contentChars(p string) int {
	p = passageMarkerRe.ReplaceAllString(p, "")
	p = strings.ReplaceAll(p, passageJoin, "")
	p = strings.ReplaceAll(p, "…", "")
	return len([]rune(p))
}
