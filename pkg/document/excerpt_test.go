package document

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// The excerpt grows toward the higher-scoring neighbour (2026-09-06, the note
// reports/progress/2026-09-06-growing-toward-the-neighbour.md; landed by
// directives/2026-09-06-the-excerpt-lands.md): the pins on the walk itself, on chunks
// built by hand. What the door hands a reader is pinned where the door is
// (internal/storage, excerpt_door_test.go); that a one-index chunk at the cap is
// byte-identical to the head excerpt over real chunks is pinned in internal/chunking.

// laidOut is a file of parts, each a run of index texts in document order, with a wall
// flag per part. The document is the parts' texts joined; every index is one window over
// its own bytes; every window's vector lies along its own axis, so a question's
// component along that axis IS the index's score, and the question is stated as the
// scores wanted, in index order across the file.
type laidOut struct {
	doc   []byte
	parts []Chunk
	n     int // indexes so far, for the axis
}

func layout(t *testing.T, path string, closed []bool, texts ...[]string) *laidOut {
	t.Helper()
	l := &laidOut{}
	total := 0
	for _, ts := range texts {
		total += len(ts)
	}
	file := NewFileRef(path)
	var b strings.Builder
	line := 0
	for ordinal, ts := range texts {
		start := b.Len()
		ws := make([]Window, len(ts))
		for i, text := range ts {
			axis := make([]float64, total)
			axis[l.n] = 1
			l.n++
			ws[i] = Window{Offset: b.Len() - start, Length: len(text), Vec: mustVec(axis)}
			b.WriteString(text)
		}
		b.WriteString("\n")
		c, err := NewStoredChunk(file, ordinal, Span{StartLine: line, EndLine: line + 1, StartByte: start, EndByte: b.Len()}, ws, "", closed[ordinal])
		require.NoError(t, err)
		l.parts = append(l.parts, c)
		line++
	}
	l.doc = []byte(b.String())
	return l
}

// met meets every part with the question whose components are the scores wanted, and
// returns the parts and the winner — the part whose best index is highest.
func (l *laidOut) met(t *testing.T, scores ...float64) ([]Chunk, Chunk) {
	t.Helper()
	require.Len(t, scores, l.n, "one score per index")
	q := mustVec(scores)
	out := make([]Chunk, len(l.parts))
	var win Chunk
	best := -1.0
	for i, p := range l.parts {
		m, sim, err := p.Meets(q)
		require.NoError(t, err)
		out[i] = m
		if sim > best {
			best, win = sim, m
		}
	}
	return out, win
}

var open3 = []bool{false, false, false}

// TestExcerpt_TheWinnerAloneWhenItFillsTheCap is step 1: an index at or over the cap is
// served as its head, cut at a rune boundary with the mark at its tail — byte for byte
// the head excerpt every one-index chunk over the cap has always had — and the
// neighbours, whatever they scored, are not considered.
func TestExcerpt_TheWinnerAloneWhenItFillsTheCap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_TheWinnerAloneWhenItFillsTheCap")()
	long := strings.Repeat("灯台の記録。", 70) // 420 runes
	l := layout(t, "a.md", open3, []string{"前。"}, []string{long}, []string{"後。"})
	parts, win := l.met(t, 0.9, 1, 0.9)
	got := win.Excerpt(l.doc, parts, 300)
	require.Equal(t, string([]rune(long)[:300])+"…", got)
	require.NotContains(t, got, "前")
	require.NotContains(t, got, "後")

	// Exactly the cap: whole, and no mark.
	exact := strings.Repeat("x", 300)
	l = layout(t, "b.md", open3, []string{"before"}, []string{exact}, []string{"after"})
	parts, win = l.met(t, 0.9, 1, 0.9)
	require.Equal(t, exact, win.Excerpt(l.doc, parts, 300))
}

// TestExcerpt_TakesTheHigherScoringSide is step 3: with a candidate on each side, the
// one that scored higher is taken — in either direction — and the cap then bounds how
// far, cutting the side just extended.
func TestExcerpt_TakesTheHigherScoringSide(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_TakesTheHigherScoringSide")()
	l := layout(t, "a.md", open3, []string{"AAAA."}, []string{"BBBB."}, []string{"CCCC."})

	parts, win := l.met(t, 0.8, 1, 0.5)
	require.Equal(t, "AAAA.\nBBBB.", win.Excerpt(l.doc, parts, 11), "backward scored higher and was not taken")

	parts, win = l.met(t, 0.5, 1, 0.8)
	require.Equal(t, "BBBB.\nCCCC.", win.Excerpt(l.doc, parts, 11), "forward scored higher and was not taken")

	// With room for both, the second comparison has one candidate left and takes it: the
	// higher side first, then the other, and the passage is contiguous either way.
	parts, win = l.met(t, 0.8, 1, 0.5)
	require.Equal(t, "AAAA.\nBBBB.\nCCCC.", win.Excerpt(l.doc, parts, 100))

	// The cut is on the side just extended: the head of a forward index, the tail of a
	// backward one, each marked at the cut.
	parts, win = l.met(t, 0.5, 1, 0.8)
	require.Equal(t, "BBBB.\nCC…", win.Excerpt(l.doc, parts, 8), "a forward index is cut at its head")
	parts, win = l.met(t, 0.8, 1, 0.5)
	require.Equal(t, "…A.\nBBBB.", win.Excerpt(l.doc, parts, 8), "a backward index is cut at its tail")
}

// TestExcerpt_ForwardOnATie: equal scores go forward, so the excerpt is reproducible
// from the chunk and the question alone, as the representative is.
func TestExcerpt_ForwardOnATie(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_ForwardOnATie")()
	l := layout(t, "a.md", open3, []string{"AAAA."}, []string{"BBBB."}, []string{"CCCC."})
	parts, win := l.met(t, 0.7, 1, 0.7)
	require.Equal(t, "BBBB.\nCCCC.", win.Excerpt(l.doc, parts, 11))
}

// TestExcerpt_AnEndIsNoCandidate: the first index has no backward candidate and the
// last no forward one; the side that exists is taken whatever it scored, and a file of
// one index is that index. No clause names the end.
func TestExcerpt_AnEndIsNoCandidate(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_AnEndIsNoCandidate")()
	l := layout(t, "a.md", open3, []string{"AAAA."}, []string{"BBBB."}, []string{"CCCC."})
	parts, win := l.met(t, 1, 0.1, 0.1)
	require.Equal(t, "AAAA.\nBBBB.", win.Excerpt(l.doc, parts, 11), "the first index grows forward, its only side")
	parts, win = l.met(t, 0.1, 0.1, 1)
	require.Equal(t, "BBBB.\nCCCC.", win.Excerpt(l.doc, parts, 11), "the last index grows backward, its only side")

	one := layout(t, "b.md", []bool{false}, []string{"ALONE."})
	parts, win = one.met(t, 1)
	require.Equal(t, "ALONE.", win.Excerpt(one.doc, parts, 100))
}

// TestExcerpt_AWallStopsTheGrowth: a wall stands where either side of a part boundary is
// closed. A closed part's excerpt grows among its own indexes and stays inside it; an
// open part's excerpt does not enter a closed neighbour. Neither is a clause — a
// candidate across a wall does not exist.
func TestExcerpt_AWallStopsTheGrowth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_AWallStopsTheGrowth")()
	// Open, closed (two indexes), open.
	l := layout(t, "a.yaml", []bool{false, true, false},
		[]string{"AAAA."}, []string{"BBBB.", "bbbb."}, []string{"CCCC."})

	parts, win := l.met(t, 0.5, 1, 0.9, 0.5)
	require.Equal(t, "BBBB.bbbb.", win.Excerpt(l.doc, parts, 100),
		"a closed part's excerpt left the part, or did not reach its own second index")

	parts, win = l.met(t, 1, 0.9, 0.9, 0.9)
	require.Equal(t, "AAAA.", win.Excerpt(l.doc, parts, 100), "an open part's excerpt entered a closed neighbour")

	parts, win = l.met(t, 0.9, 0.9, 0.9, 1)
	require.Equal(t, "CCCC.", win.Excerpt(l.doc, parts, 100), "an open part's excerpt entered a closed neighbour, backward")

	// The same three parts all open: the same winner crosses both boundaries.
	l = layout(t, "a.md", open3, []string{"AAAA."}, []string{"BBBB.", "bbbb."}, []string{"CCCC."})
	parts, win = l.met(t, 0.5, 1, 0.9, 0.5)
	require.Equal(t, "AAAA.\nBBBB.bbbb.\nCCCC.", win.Excerpt(l.doc, parts, 100))
}

// TestExcerpt_AnUnscoredIndexIsNotEntered: a part the question did not meet has no
// scores, and its indexes are not candidates — not crossed blindly, not scored on the
// spot. The excerpt is of what was measured.
func TestExcerpt_AnUnscoredIndexIsNotEntered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_AnUnscoredIndexIsNotEntered")()
	l := layout(t, "a.md", open3, []string{"AAAA."}, []string{"BBBB."}, []string{"CCCC."})
	parts, win := l.met(t, 0.5, 1, 0.9)
	parts[2] = l.parts[2] // as read: no question has met it
	require.Equal(t, "AAAA.\nBBBB.", win.Excerpt(l.doc, parts, 100), "an unscored index was entered")
	parts[0] = l.parts[0]
	require.Equal(t, "BBBB.", win.Excerpt(l.doc, parts, 100))
}

// TestExcerpt_ASliceThatIsNotTheFilesIsRefused: parts of another file, out of order, or
// not holding the chunk are refused, and the walk is over the chunk's own indexes.
func TestExcerpt_ASliceThatIsNotTheFilesIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestExcerpt_ASliceThatIsNotTheFilesIsRefused")()
	l := layout(t, "a.md", open3, []string{"AAAA."}, []string{"BBBB.", "bbbb."}, []string{"CCCC."})
	parts, win := l.met(t, 0.5, 1, 0.9, 0.5)
	own := "BBBB.bbbb."
	require.Equal(t, "AAAA.\n"+own+"\nCCCC.", win.Excerpt(l.doc, parts, 100), "the fixture is posed: in order, the excerpt crosses")

	other := layout(t, "b.md", open3, []string{"AAAA."}, []string{"BBBB.", "bbbb."}, []string{"CCCC."})
	otherParts, _ := other.met(t, 0.5, 1, 0.9, 0.5)
	require.Equal(t, own, win.Excerpt(l.doc, otherParts, 100), "another file's parts were walked")
	require.Equal(t, own, win.Excerpt(l.doc, []Chunk{parts[2], parts[1], parts[0]}, 100), "parts out of order were walked")
	require.Equal(t, own, win.Excerpt(l.doc, []Chunk{parts[0], parts[2]}, 100), "a slice without the chunk was walked")
	require.Equal(t, own, win.Excerpt(l.doc, nil, 100))
	require.Equal(t, "", provisionalOf("c.md", 0).Excerpt(l.doc, parts, 100), "a chunk with no index has no excerpt")
}

// TestMeetsKeepsEveryScoreAndWordedCopiesThem: the numbers Meets computes to find the
// maximum are kept on the chunk it returns, one per window, and Worded carries them —
// the one place they are written and the one place they are copied.
func TestMeetsKeepsEveryScoreAndWordedCopiesThem(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMeetsKeepsEveryScoreAndWordedCopiesThem")()
	c := windowed(t, "a.md", []int{0, 40, 80}, []float64{1, 0, 0}, []float64{0, 1, 0}, []float64{0, 0, 1})
	require.Nil(t, c.scores, "a chunk no question has met carries no score")
	q := mustVec([]float64{0.2, 1, 0.5})
	met, sim, err := c.Meets(q)
	require.NoError(t, err)
	require.Len(t, met.scores, 3)
	require.Equal(t, sim, met.scores[1])
	require.Less(t, met.scores[0], met.scores[2])
	require.Less(t, met.scores[2], met.scores[1])
	require.Nil(t, c.scores, "Meets wrote the receiver")
	w := met.Worded("the words")
	require.Equal(t, met.scores, w.scores, "Worded dropped the scores")
}
