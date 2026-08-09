package librarian

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Judging a document on more than one window (2026-08-08).
//
// The cross-encoder saw one window per document, read at the hit's offset. 125681f measured
// a document whose match and whose answer are in different places, judged on the wrong page
// and losing a seat by 0.97 of score. These pin the second window, what "the better" means,
// and — just as important — every case where no second window is built at all.

// windowCorpus serves a document whose match and whose answer are far apart. It is
// path-aware: a corpus that returned the same body for every path would let a rival
// candidate read the document under test and score on ITS text.
type windowCorpus struct {
	body  string          // the document under test, served for any path not in bodies
	under string          // the path the body belongs to; other paths get their own text
	reads []int           // offsets read into the document under test, in order
	other map[string]bool // paths seen that were not the document under test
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

// scoringEncoder scores a passage by which marker it contains, so "the better window won"
// is exactly computable without a model.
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

// chunkAt boxes a chunk start line. nil and 0 are different things here — 0 is the
// opening chunk, which is exactly the case the pointer exists for.
func chunkAt(n int) *int { return &n }

type nopWriter struct{}

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

// An EXACT hit is the case that matters: Offset is the literal's line, ChunkOffset is the
// best chunk's, and only the second window contains the answer.
func TestRerankWindows_AnExactHitIsJudgedOnBothPages(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := strings.Count(body[:strings.Index(body, "THE-MATCH")], "\n")
	c := &windowCorpus{body: body, under: "doc.md"}
	ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9, "THE-MATCH": 1, "RIVAL": 5}}
	r := testReranker(ce)

	hits := []Hit{
		{Path: "rival.md", Offset: 0, Snippet: "RIVAL"},
		{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(4), Snippet: "THE-MATCH"},
	}
	out := r.order(context.Background(), "q", hits, c.Read)

	require.Len(t, ce.seen, 1, "one scoring call, however many windows it carries")
	assert.Len(t, ce.seen[0], 3, "two candidates, three windows")
	joined := strings.Join(ce.seen[0], "\n")
	assert.Contains(t, joined, "THE-MATCH", "the hit's own window is still judged")
	assert.Contains(t, joined, "THE-ANSWER", "and so is the best chunk's")

	assert.Equal(t, "doc.md", out[0].Path,
		"the document wins on its better window: 9 beats the rival's 5")
	assert.Contains(t, c.reads, matchLine, "read at the match")
	assert.Contains(t, c.reads, 4, "and at the best chunk")
}

// "The better" is the MAXIMUM of a document's windows, not their mean. A mean would
// penalise a document for being long enough to need a second window, which is the property
// correctives have.
func TestRerankWindows_TheScoreIsTheBestWindowNotTheAverage(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := strings.Count(body[:strings.Index(body, "THE-MATCH")], "\n")
	c := &windowCorpus{body: body, under: "doc.md"}
	// The rival scores 5. The two-window document averages (9+1)/2 = 5 and maxes at 9,
	// so mean and max disagree on the order and the test can tell them apart.
	ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9, "THE-MATCH": 1, "RIVAL": 5}}
	r := testReranker(ce)
	out := r.order(context.Background(), "q", []Hit{
		{Path: "rival.md", Offset: 0, Snippet: "RIVAL"},
		{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(4), Snippet: "THE-MATCH"},
	}, c.Read)
	assert.Equal(t, "doc.md", out[0].Path, "max=9 wins; a mean of 5 would have tied and kept the input order")
}

// Nothing extra is built when there is no second position — the common case, and the one
// that must cost nothing.
func TestRerankWindows_OnePositionIsScoredOnce(t *testing.T) {
	cases := []struct {
		name string
		hit  Hit
	}{
		{"no chunk position determined", Hit{Path: "d.md", Offset: 4, ChunkOffset: nil}},
		{"the offset IS the best chunk", Hit{Path: "d.md", Offset: 4, ChunkOffset: chunkAt(4)}},
		{"both at line 0", Hit{Path: "d.md", Offset: 0, ChunkOffset: chunkAt(0)}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &windowCorpus{body: theTwoPageDocument(), under: "d.md"}
			ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9}}
			r := testReranker(ce)
			tc.hit.Snippet = "x"
			r.order(context.Background(), "q", []Hit{tc.hit, {Path: "other.md", Snippet: "y"}}, c.Read)
			require.Len(t, ce.seen, 1)
			assert.Len(t, ce.seen[0], 2, "two candidates, two windows — nothing extra built")
		})
	}
}

// A SEMANTIC hit gets no extra window, because its offset already IS its best chunk —
// and this is the measured limit of this change, not an oversight. On the pinned
// `CreateRepo bare` set the corrective is a semantic hit whose best chunk is chunk 1 while
// the passage stating the current value is in chunk 0, so the second window adds nothing
// there. Adding the document's OPENING as a further window does reach it, and was measured:
// it improves the reranker's acceptance case and regresses this one from 5 of 5 to 1 of 5.
// See extraWindowLines.
func TestRerankWindows_ASemanticHitGetsNoExtraWindow(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := strings.Count(body[:strings.Index(body, "THE-MATCH")], "\n")
	c := &windowCorpus{body: body, under: "doc.md"}
	ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9, "THE-MATCH": 1}}
	r := testReranker(ce)

	r.order(context.Background(), "q", []Hit{
		{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(matchLine), Snippet: "THE-MATCH"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)

	require.Len(t, ce.seen, 1)
	assert.Len(t, ce.seen[0], 2, "the two positions coincide, so there is nothing to add")
	assert.NotContains(t, strings.Join(ce.seen[0], "\n"), "THE-ANSWER",
		"the opening is NOT a window under this rule")
}

// A best chunk AT line 0 is the opening, and the two rules must not both add it. This is
// also where nil and 0 have to be different things: a zero sentinel would have read "the
// best chunk is the opening" as "no chunk was determined", and the first version of this
// change did exactly that.
func TestRerankWindows_ABestChunkAtTheOpeningIsAddedOnce(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := strings.Count(body[:strings.Index(body, "THE-MATCH")], "\n")
	c := &windowCorpus{body: body, under: "doc.md"}
	ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9, "THE-MATCH": 1}}
	r := testReranker(ce)

	r.order(context.Background(), "q", []Hit{
		{Path: "doc.md", Offset: matchLine, ChunkOffset: chunkAt(0), Snippet: "THE-MATCH"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)

	require.Len(t, ce.seen, 1)
	assert.Len(t, ce.seen[0], 3, "the hit and its best chunk, which here IS the opening")
	assert.Contains(t, strings.Join(ce.seen[0], "\n"), "title: the conversion report")
}

// Windows whose text repeats are collapsed: a document is never paid for twice for the
// same passage, however many positions point at it.
func TestRerankWindows_RepeatedTextIsCollapsed(t *testing.T) {
	c := &windowCorpus{body: "---\ntitle: short\n---\nonly a few lines here\nand here\n", under: "d.md"}
	ce := &scoringEncoder{marks: map[string]float64{"few": 3}}
	r := testReranker(ce)
	// Both stated positions fall past the end, so both reads return nothing and both
	// fall back to the same snippet; only the opening is new.
	r.order(context.Background(), "q", []Hit{
		{Path: "d.md", Offset: 99, ChunkOffset: chunkAt(98), Snippet: "a few lines"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)
	require.Len(t, ce.seen, 1)
	assert.Len(t, ce.seen[0], 2,
		"both positions fall past the end and fall back to the same snippet, so they collapse")
}

// Every degrade path returns the ranked order and the search succeeds. A reranker that
// cannot rerank must never fail a search — including now that it sends more passages than
// there are candidates.
func TestRerankWindows_DegradesToTheRankedOrder(t *testing.T) {
	body := theTwoPageDocument()
	hits := []Hit{
		{Path: "a.md", Offset: 5, ChunkOffset: chunkAt(1), Snippet: "x"},
		{Path: "b.md", Offset: 0, Snippet: "y"},
	}

	t.Run("backend down", func(t *testing.T) {
		c := &windowCorpus{body: body, under: "doc.md"}
		r := testReranker(failingEncoder{})
		out := r.order(context.Background(), "q", hits, c.Read)
		assert.Equal(t, hits[0].Path, out[0].Path)
		_, degraded := r.stat()
		assert.Equal(t, 1, degraded)
	})

	t.Run("wrong number of scores", func(t *testing.T) {
		c := &windowCorpus{body: body, under: "doc.md"}
		r := testReranker(shortEncoder{})
		out := r.order(context.Background(), "q", hits, c.Read)
		assert.Equal(t, hits[0].Path, out[0].Path,
			"the count is checked against the WINDOWS, not the candidates")
		_, degraded := r.stat()
		assert.Equal(t, 1, degraded)
	})
}

type failingEncoder struct{}

func (failingEncoder) Rerank(context.Context, string, []string) ([]float64, error) {
	return nil, ErrNoCrossEncoder
}

// shortEncoder returns one score per CALL rather than per passage — the shape that would
// silently mis-assign scores if the count were checked against the candidate list.
type shortEncoder struct{}

func (shortEncoder) Rerank(_ context.Context, _ string, passages []string) ([]float64, error) {
	return make([]float64, len(passages)-1), nil
}
