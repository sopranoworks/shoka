package search

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// One chunk, several vectors: what the PATH does with a chunk that
// carries several. Every pin here goes through the door — Ask, then the derivation — and
// judges what comes out, never a stage called on its own; the chunk's own answers are
// pinned in pkg/document.

// windowedChunk is a stored chunk of several windows: each vector unit and along an axis,
// each window at a stated offset within the part.
func windowedChunk(t *testing.T, path string, offsets []int, vecs ...[]float64) document.Chunk {
	t.Helper()
	ws := make([]document.Window, len(vecs))
	for i, v := range vecs {
		ws[i] = document.Window{Offset: offsets[i], Length: 100, Vec: mustVec(v)}
	}
	ch, err := document.NewStoredChunk(document.NewFileRef(path), 0, document.Span{EndLine: 1, EndByte: 400}, ws, "", false)
	require.NoError(t, err)
	return ch
}

// TestTheMaximumPicksTheWindowThroughTheDoor: a chunk whose FIRST window is orthogonal to
// the question and whose second is nearly it is admitted at the second's cosine — which is
// visible through the door only in what MMR then does with it — and comes out carrying the
// second as its representative, with the second's offset. Under a break that scores a
// chunk by its first window, or forgets which window won, this is red.
//
// The number itself is not readable from the fused set (RRF replaces every evaluation
// with a reciprocal rank), so it is read through the SELECTION: with two seats and three
// meanings, D first, MMR's second pick is A at its best window's cosine and E at A's first
// window's, because A's first window scores nothing.
func TestTheMaximumPicksTheWindowThroughTheDoor(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheMaximumPicksTheWindowThroughTheDoor")()
	q := mustVec(unit(0, 1, 0, 0))
	d := windowedChunk(t, "d.md", []int{0}, unit(0, 0.5, 0, 0.866))
	a := windowedChunk(t, "a.md", []int{0, 150},
		unit(1, 0, 0, 0),   // window 0: orthogonal to the question
		unit(0, 1, 0.1, 0)) // window 1: nearly the question
	e := windowedChunk(t, "e.md", []int{0}, unit(0, 0.6, 0, 0.8))
	corpus := &testCorpus{name: "windows", vec: q, meanings: []document.Chunk{d, a, e},
		byMeaning: map[string]Retrieved{
			"d.md": {At: d, Score: 0.5}, "a.md": {At: a, Score: 0.99}, "e.md": {At: e, Score: 0.6},
		}}
	qq := askOf(t, corpus, "a question", 2)

	c, _, err := qq.ToCvec(context.Background())
	require.NoError(t, err)
	rows := c.MakeResult().Matches
	require.Len(t, rows, 2)
	require.Equal(t, "d.md", rows[0].Path, "the retrieval's first is MMR's first at every lambda")
	require.Equal(t, "a.md", rows[1].Path,
		"E was selected over A: A was admitted at its first window's cosine, not its best window's")

	var got Candidate
	for cd := range c.All() {
		if cd.Key() == "a.md" {
			got = cd
		}
	}
	require.Equal(t, unit(0, 1, 0.1, 0), got.Chunk().Vector().Values(),
		"the chunk the candidate carries represents itself by the window that won")
	require.Equal(t, 150, got.Chunk().WindowOffset(), "with that window's offset")
	require.NotNil(t, rows[1].WindowOffset)
	require.Equal(t, 150, *rows[1].WindowOffset, "and the row reports it")
}

// TestMMRAndSpreadCompareByTheRepresentative pins that both compare by the
// representative. Three documents: A and B are near-copies IN THE WINDOWS THE QUESTION
// CHOSE and orthogonal in their first windows; C is orthogonal to those chosen windows.
// MMR declines B for resembling A only if it compares the representatives, and spread's
// resemblance reads the same cosine. A break that makes either take its cosine against
// the first window turns both red: MMR would keep B over C, and B's resemblance to A
// would read as nothing.
//
// The geometry, so the arithmetic is checkable: q = (0,0,1,1)/√2. A's windows are e1 and
// (0,0,1,0.1); B's are e2 and (0,0,1,0.12); C is e4. Against q the chosen windows score
// about 0.77, 0.79 and 0.71, and among themselves A.rep·B.rep ≈ 1, C·A.rep ≈ 0.1,
// e1·e2 = 0, C·e1 = 0.
func TestMMRAndSpreadCompareByTheRepresentative(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMMRAndSpreadCompareByTheRepresentative")()
	q := mustVec(unit(0, 0, 1, 1))
	a := windowedChunk(t, "a.md", []int{0, 200}, unit(1, 0, 0, 0), unit(0, 0, 1, 0.1))
	b := windowedChunk(t, "b.md", []int{0, 200}, unit(0, 1, 0, 0), unit(0, 0, 1, 0.12))
	c := windowedChunk(t, "c.md", []int{0}, unit(0, 0, 0, 1))
	fresh := func(limit int) Q {
		corpus := &testCorpus{name: "representative", vec: q, meanings: []document.Chunk{a, b, c},
			byMeaning: map[string]Retrieved{
				"a.md": {At: a, Score: 0.77}, "b.md": {At: b, Score: 0.79}, "c.md": {At: c, Score: 0.71},
			}}
		return askOf(t, corpus, "a question", limit)
	}

	t.Run("MMR declines the near-copy it can only see through the representative", func(t *testing.T) {
		// limit 2: the meaning half is opened at 4 and MMR selects 2 of the 3 offered.
		// A is first at every lambda. Then B scores 0.7·0.79 − 0.3·cos(B.rep, A.rep)
		// ≈ 0.55 − 0.30 and C scores 0.7·0.71 − 0.3·cos(C, A.rep) ≈ 0.50 − 0.03, so C is
		// selected over B — unless the redundancy is measured against the first windows,
		// where cos(B.w0, A.w0) = 0 and B's 0.55 wins.
		res, _, err := fresh(2).ToCvec(context.Background())
		require.NoError(t, err)
		rows := res.MakeResult().Matches
		require.Len(t, rows, 2)
		require.Equal(t, "a.md", rows[0].Path)
		require.Equal(t, "c.md", rows[1].Path,
			"B was selected over C: MMR measured B's redundancy against A by a window the question did not choose")
	})

	t.Run("spread reads the representatives' cosine", func(t *testing.T) {
		// limit 3: all three are selected — A, then C, then B — and B's row carries how
		// alike it is to A: the cosine of the two winning windows, near 1. Against the
		// first windows it would read 0.
		res, _, err := fresh(3).ToCvec(context.Background())
		require.NoError(t, err)
		rows := res.MakeResult().Matches
		require.Len(t, rows, 3)
		require.Equal(t, "b.md", rows[2].Path)
		require.NotNil(t, rows[2].Resembles)
		require.Equal(t, "a.md", rows[2].Resembles.Path)
		want, _ := vector.Cosine(mustVec(unit(0, 0, 1, 0.1)), mustVec(unit(0, 0, 1, 0.12)))
		require.Equal(t, math.Float64bits(want), math.Float64bits(rows[2].Resembles.Similarity),
			"B's resemblance to A is the cosine of the two windows the question chose, to the bit")
	})
}

// TestTheOffsetReachesEveryKindOfRow pins the offset at the answer: the representative's
// offset reaches R on a meaning row, on a term row resolved to its best part, and on a
// substring row scored by its best part — and is ABSENT, not 0, on a row nothing measured.
func TestTheOffsetReachesEveryKindOfRow(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheOffsetReachesEveryKindOfRow")()
	q := mustVec(unit(0, 1, 0))
	// Every document's best part is a two-window chunk whose SECOND window wins.
	part := func(path string) document.Chunk {
		return windowedChunk(t, path, []int{0, 150}, unit(1, 0, 0), unit(0.1, 1, 0))
	}
	// What the corpus answers for a document's best part: the chunk as the question
	// measured it — which is what projectCorpus memoises and hands to Locate and
	// BestPart alike.
	met := func(path string) document.Chunk {
		m, _, err := part(path).Meets(q)
		require.NoError(t, err)
		return m
	}
	corpus := &testCorpus{
		name:     "rows",
		vec:      q,
		meanings: []document.Chunk{part("meaning.md")},
		byMeaning: map[string]Retrieved{
			"meaning.md": {At: part("meaning.md"), Score: 0.99},
		},
		terms:   []Retrieved{atNoVector("term.md", 3), atNoVector("unmeasured.md", 2)},
		byTerms: map[string]float64{"term.md": 3, "unmeasured.md": 2},
		located: map[string]document.Chunk{"term.md": met("term.md").Worded("the words")},
		phrase:  []Retrieved{{At: provisionalOf("exact.md", 4), Score: 1}},
		byPhrase: map[string]Retrieved{
			"exact.md": {At: provisionalOf("exact.md", 4), Score: 1},
		},
		bestPart: map[string]Retrieved{
			"term.md":  {At: met("term.md"), Score: 0.99},
			"exact.md": {At: met("exact.md"), Score: 0.99},
		},
	}
	qq := askOf(t, corpus, "a question", 10)
	ranked, _, err := qq.ToCvec(context.Background())
	require.NoError(t, err)
	exact, err := qq.ToCexact()
	require.NoError(t, err)
	all, err := ranked.Then(exact)
	require.NoError(t, err)
	rows := all.MakeResult().Matches

	byPath := map[string]Match{}
	for _, m := range rows {
		byPath[m.Path] = m
	}
	for _, path := range []string{"meaning.md", "term.md", "exact.md"} {
		m, ok := byPath[path]
		require.True(t, ok, "%s is not in the answer: %v", path, rows)
		require.NotNil(t, m.ChunkOffset, "%s: the part was measured", path)
		require.NotNil(t, m.WindowOffset, "%s: the offset did not reach R", path)
		require.Equal(t, 150, *m.WindowOffset, "%s: the offset is the winning window's", path)
	}
	un, ok := byPath["unmeasured.md"]
	require.True(t, ok)
	require.Nil(t, un.ChunkOffset)
	require.Nil(t, un.WindowOffset, "a row nothing measured carries absence, not 0")
}
