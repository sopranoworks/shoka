package librarian

// The question-anchored judged window, and the seat the judge won (2026-08-10).
//
// The reranker judges (QUESTION, passage) pairs, and until now every anchor the passage
// was built from belonged to the QUERY: the lexical hit's line and the best chunk by the
// query's cosine. On the measured failure both name the title page while the answer sits
// at line 98 — the judge was asked about a question and shown a page that cannot answer
// it. Hit.QuestionOffset carries the third anchor: the document's best stored chunk
// against the question itself. These tests pin the window construction; the recency-slot
// tests beside them pin what happens to the seat the judge's ordering wins.

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPassageLines_QuestionAnchorJoinsTheWindowSet(t *testing.T) {
	q := func(n int) *int { return &n }
	cases := []struct {
		name string
		hit  Hit
		want []int
	}{
		{"question anchor distinct from both", Hit{Offset: 5, ChunkOffset: q(20), QuestionOffset: q(94)}, []int{5, 20, 94}},
		{"question anchor equals the hit", Hit{Offset: 5, ChunkOffset: q(20), QuestionOffset: q(5)}, []int{5, 20}},
		{"question anchor equals the chunk", Hit{Offset: 5, ChunkOffset: q(20), QuestionOffset: q(20)}, []int{5, 20}},
		{"no question anchor keeps the old pair", Hit{Offset: 5, ChunkOffset: q(20)}, []int{5, 20}},
		{"only the question anchor", Hit{Offset: 5, QuestionOffset: q(94)}, []int{5, 94}},
		{"nothing but the hit", Hit{Offset: 5}, []int{5}},
		{"question anchor at line zero is a position, not a sentinel", Hit{Offset: 5, QuestionOffset: q(0)}, []int{0, 5}},
		{"all three agree", Hit{Offset: 5, ChunkOffset: q(5), QuestionOffset: q(5)}, []int{5}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, passageLines(tc.hit), "distinct, ascending — document order")
		})
	}
}

// The question anchor's window text reaches the judge inside the ONE passage the
// document sends — no second request, no second score to compare with the first.
func TestRerankPassage_QuestionWindowIsInTheOnePassage(t *testing.T) {
	body := theTwoPageDocument()
	matchLine := 0
	answerLine := -1
	for i, ln := range splitLines(body) {
		if contains(ln, "THE-ANSWER") {
			answerLine = i
		}
	}
	require.Positive(t, answerLine)

	c := &windowCorpus{body: body, under: "doc.md"}
	ce := &scoringEncoder{marks: map[string]float64{"THE-ANSWER": 9}}
	r := testReranker(ce)
	r.order(context.Background(), "q", []Hit{
		{Path: "doc.md", Offset: matchLine, QuestionOffset: &answerLine, Snippet: "x"},
		{Path: "other.md", Snippet: "y"},
	}, c.Read)

	require.Len(t, ce.seen, 1, "one scoring call")
	require.Len(t, ce.seen[0], 2, "one passage per candidate — the extra window is not an extra request")
	assert.Contains(t, ce.seen[0][0], "THE-ANSWER",
		"the question-anchored window's text is judged")
	assert.Contains(t, c.reads, answerLine, "read at the question anchor")
}

// --- §2: the seat the judge won -----------------------------------------------------

func slotHits(n int) []Hit {
	sim := 0.9
	out := make([]Hit, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, Hit{
			Path:       pathOf(i),
			Modified:   time.Date(2026, 5, 1+i, 0, 0, 0, 0, time.UTC),
			Similarity: &sim,
		})
	}
	return out
}

func pathOf(i int) string { return []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md"}[i] }

// The acceptance geometry: an eligible outsider newer than every seat, and the evictee
// (the temporally oldest non-first seat) holding the document the judge seated.
func evictionShape() []Hit {
	a := slotHits(4)
	// seats: a(05-01), b(05-02), c(05-03); outsider d(05-04) is newest ⇒ fires.
	// SlotEvictee picks the oldest of seats 1,2 ⇒ index 1 (b.md).
	return a
}

func TestSlot_DeclinesWhenTheEvicteeIsAJudgePick(t *testing.T) {
	a := evictionShape()
	picked := func(p string) bool { return p == "b.md" }
	assert.Equal(t, -1, recencySlotSwap(a, 3, picked, nil),
		"the judge seated b.md by reading the passages; a date does not unseat it")
	assert.Equal(t, "b.md", a[1].Path, "and the seats are untouched")
}

func TestSlot_FiresExactlyAsBeforeWhenNothingIsProtected(t *testing.T) {
	a := evictionShape()
	got := recencySlotSwap(a, 3, nil, nil)
	assert.Equal(t, 1, got, "no reranker: the slot behaves exactly as it always did")
	assert.Equal(t, "d.md", a[1].Path, "the newest outsider took the oldest non-first seat")
}

func TestSlot_AProtectedNonEvicteeDoesNotBlockTheSwap(t *testing.T) {
	a := evictionShape()
	picked := func(p string) bool { return p == "a.md" } // seat 0 — never the evictee anyway
	assert.Equal(t, 1, recencySlotSwap(a, 3, picked, nil),
		"protection guards the seat being spent, not the whole mechanism")
}

func TestSlot_AnAlreadyServedOutsiderIsNotPromoted(t *testing.T) {
	a := evictionShape()
	served := func(p string) bool { return p == "d.md" }
	assert.Equal(t, -1, recencySlotSwap(a, 3, nil, served),
		"promoting a served document would spend a seat on an already-served marker")
	assert.Equal(t, "b.md", a[1].Path)
}

func TestSlot_ServedNewestFallsThroughToTheNextUnservedOutsider(t *testing.T) {
	a := slotHits(5)
	// seats a,b,c; outsiders d(05-04), e(05-05). e is newest but served ⇒ d fires.
	served := func(p string) bool { return p == "e.md" }
	got := recencySlotSwap(a, 3, nil, served)
	assert.Equal(t, 1, got)
	assert.Equal(t, "d.md", a[1].Path, "the newest UNSERVED outsider is the one promoted")
}

// pickedFor is the wiring between the two: a reranker that produced picks protects
// exactly those paths, and everything else — nil reranker, degraded judge, unreranked
// query — protects nothing.
func TestPickedFor_ProtectsExactlyTheJudgesPicks(t *testing.T) {
	var nilRR *reranker
	assert.Nil(t, nilRR.pickedFor("q"), "no reranker, no protection")

	rr := testReranker(&scoringEncoder{})
	assert.Nil(t, rr.pickedFor("never-asked"), "an unreranked query protects nothing")

	rr.store("asked", []string{"x.md", "y.md"})
	p := rr.pickedFor("asked")
	require.NotNil(t, p)
	assert.True(t, p("x.md"))
	assert.True(t, p("y.md"))
	assert.False(t, p("z.md"))
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
