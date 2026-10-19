package document

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// One chunk, several vectors (2026-09-02, open.md AG decided, AH built): the pins on the
// type that owns them. Each is a statement about document.Chunk alone; what the path does
// with the answers is pinned where the path is (pkg/search, windows_test.go)
// and what the store keeps is pinned in internal/storage/vectorindex.

// windowed is a chunk of several windows, for these pins: each vector is unit and lies
// along one axis, so a cosine against a question is read straight off the question.
func windowed(t *testing.T, path string, offsets []int, vecs ...[]float64) Chunk {
	t.Helper()
	ws := make([]Window, len(vecs))
	for i, v := range vecs {
		ws[i] = Window{Offset: offsets[i], Length: 10, Vec: mustVec(v)}
	}
	ch, err := NewStoredChunk(NewFileRef(path), 0, Span{EndLine: 1, EndByte: 100}, ws, "", false)
	require.NoError(t, err)
	return ch
}

// TestMeetsIsTheMaximumOverTheWindowsAndTheWinnerRepresents: the chunk's similarity to a
// question is the best of its windows, the chunk that comes back has that window as its
// representative — Vector returns its vector, WindowOffset its offset — and a caller that
// asked nothing sees the first window, which is what "no question has met it" means.
func TestMeetsIsTheMaximumOverTheWindowsAndTheWinnerRepresents(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMeetsIsTheMaximumOverTheWindowsAndTheWinnerRepresents")()
	c := windowed(t, "a.md", []int{0, 40, 80},
		[]float64{1, 0, 0}, // window 0: along x
		[]float64{0, 1, 0}, // window 1: along y
		[]float64{0, 0, 1}) // window 2: along z

	// Before any question: the first window represents, and its offset is 0.
	require.Same(t, c.Vector(), c.Vector())
	require.Equal(t, []float64{1, 0, 0}, c.Vector().Values())
	require.Equal(t, 0, c.WindowOffset())

	// A question along y with a little x: window 1 wins, and the number is ITS cosine.
	q := mustVec([]float64{0.2, 1, 0})
	met, sim, err := c.Meets(q)
	require.NoError(t, err)
	want, _ := vector.Cosine(q, mustVec([]float64{0, 1, 0}))
	require.Equal(t, math.Float64bits(want), math.Float64bits(sim), "the maximum is window 1's own cosine, to the bit")
	require.Equal(t, []float64{0, 1, 0}, met.Vector().Values(), "the winner represents")
	require.Equal(t, 40, met.WindowOffset(), "and its offset is the chunk's answer")

	// The chunk it was asked of is unchanged — Meets returns, it does not mutate — and
	// everything else about the returned chunk is the same chunk.
	require.Equal(t, 0, c.WindowOffset())
	require.Same(t, c.File(), met.File())
	require.Equal(t, c.Part(), met.Part())
	require.Equal(t, c.Span(), met.Span())

	// Asked again, along z: the representative moves with the question.
	met2, _, err := met.Meets(mustVec([]float64{0, 0, 1}))
	require.NoError(t, err)
	require.Equal(t, 80, met2.WindowOffset())
}

// TestMeetsKeepsTheEarliestWindowOnATie: reproducible from the chunk and the question
// alone — two windows that score alike are represented by the earlier.
func TestMeetsKeepsTheEarliestWindowOnATie(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMeetsKeepsTheEarliestWindowOnATie")()
	c := windowed(t, "a.md", []int{0, 50}, []float64{1, 0}, []float64{1, 0})
	met, _, err := c.Meets(mustVec([]float64{1, 0}))
	require.NoError(t, err)
	require.Equal(t, 0, met.WindowOffset())
}

// TestAOneWindowChunkAnswersIdentically is §2.5's requirement: a chunk of one window
// answers Meets with exactly what vector.Cosine answers for that vector, represents
// itself, and carries offset 0 — and nothing about the call says how many windows there
// were, because nothing can.
func TestAOneWindowChunkAnswersIdentically(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAOneWindowChunkAnswersIdentically")()
	v := mustVec([]float64{0.3, 0.4, 0.5})
	one, err := NewStoredChunk(NewFileRef("a.md"), 3, Span{StartLine: 2, EndLine: 3}, []Window{{Vec: v}}, "", false)
	require.NoError(t, err)
	q := mustVec([]float64{1, 1, 0})
	met, sim, err := one.Meets(q)
	require.NoError(t, err)
	want, _ := vector.Cosine(q, v)
	require.Equal(t, math.Float64bits(want), math.Float64bits(sim))
	require.Same(t, v, met.Vector(), "the one window represents, and it is the very vector given")
	require.Equal(t, 0, met.WindowOffset())
}

// TestMeetsRefusesWhatCosineRefuses: the judgements are vector.Cosine's, unchanged, and
// the chunk comes back as it was rather than as a zero value.
func TestMeetsRefusesWhatCosineRefuses(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMeetsRefusesWhatCosineRefuses")()
	c := windowed(t, "a.md", []int{0, 40}, []float64{1, 0}, []float64{0, 1})

	_, _, err := c.Meets(nil)
	require.ErrorIs(t, err, vector.ErrNilVector, "no question")
	_, _, err = c.Meets(mustVec([]float64{1, 0, 0}))
	require.ErrorIs(t, err, vector.ErrDimensionMismatch, "a question of another width")

	none := provisionalOf("b.md", 3)
	back, _, err := none.Meets(mustVec([]float64{1, 0}))
	require.ErrorIs(t, err, vector.ErrNilVector, "a chunk carrying no vector")
	require.Equal(t, none, back, "and it comes back as it was")
	require.Nil(t, none.Vector())
	require.Equal(t, 0, none.WindowOffset())
}

// TestWordedKeepsTheRepresentative: adding the words a retrieval read does not lose which
// window won — the shape Locate rebuilt a chunk in before, through the constructor with
// one vector, would have.
func TestWordedKeepsTheRepresentative(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWordedKeepsTheRepresentative")()
	c := windowed(t, "a.md", []int{0, 40}, []float64{1, 0}, []float64{0, 1})
	met, _, err := c.Meets(mustVec([]float64{0, 1}))
	require.NoError(t, err)
	w := met.Worded("the words")
	require.Equal(t, "the words", w.Text())
	require.Equal(t, 40, w.WindowOffset())
	require.Same(t, met.Vector(), w.Vector())
	require.Equal(t, met.Span(), w.Span())
	require.Same(t, met.File(), w.File())
}

// TestNewStoredChunkRequiresAnOrderedWindowSet: at least one window, every one with a
// vector, the first at the part's start, the rest in text order.
func TestNewStoredChunkRequiresAnOrderedWindowSet(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewStoredChunkRequiresAnOrderedWindowSet")()
	f := NewFileRef("a.md")
	v := mustVec([]float64{1})
	_, err := NewStoredChunk(f, 0, Span{}, nil, "", false)
	require.ErrorIs(t, err, vector.ErrNilVector, "no windows is no vector")
	_, err = NewStoredChunk(f, 0, Span{}, []Window{{Vec: v}, {Offset: 5}}, "", false)
	require.ErrorIs(t, err, vector.ErrNilVector, "a window with no vector")
	_, err = NewStoredChunk(f, 0, Span{}, []Window{{Offset: 3, Vec: v}}, "", false)
	require.ErrorIs(t, err, ErrWindowOrder, "the first window must start where the part does")
	_, err = NewStoredChunk(f, 0, Span{}, []Window{{Vec: v}, {Offset: 9, Vec: v}, {Offset: 4, Vec: v}}, "", false)
	require.ErrorIs(t, err, ErrWindowOrder, "windows are in text order")
	_, err = NewStoredChunk(f, 0, Span{}, []Window{{Vec: v}, {Offset: -1, Vec: v}}, "", false)
	require.ErrorIs(t, err, ErrNegativeOffset)
	_, err = NewStoredChunk(f, 0, Span{}, []Window{{Vec: v}, {Offset: 4, Vec: v}, {Offset: 4, Vec: v}}, "", false)
	require.NoError(t, err, "two windows starting alike — a prefix clamped to 0 twice — are in order")
}

// TestClosedIsTheChunksAndEveryMakerKeepsIt (2026-09-06): closed is a fact of the part,
// entered by the store's constructor and by nothing else, and every maker that produces a
// chunk from a chunk — Meets, Worded — carries it; a provisional chunk, which has no ends,
// is never closed.
func TestClosedIsTheChunksAndEveryMakerKeepsIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClosedIsTheChunksAndEveryMakerKeepsIt")()
	v := mustVec([]float64{1, 0})
	closed, err := NewStoredChunk(NewFileRef("a.yaml"), 2, Span{EndLine: 1, EndByte: 40}, []Window{{Length: 40, Vec: v}}, "", true)
	require.NoError(t, err)
	require.True(t, closed.Closed())
	open, err := NewStoredChunk(NewFileRef("a.md"), 2, Span{EndLine: 1, EndByte: 40}, []Window{{Length: 40, Vec: v}}, "", false)
	require.NoError(t, err)
	require.False(t, open.Closed())

	met, _, err := closed.Meets(mustVec([]float64{0, 1}))
	require.NoError(t, err)
	require.True(t, met.Closed(), "Meets dropped the fact")
	require.True(t, closed.Worded("the words").Closed(), "Worded dropped the fact")
	require.True(t, met.Worded("the words").Closed())
	require.False(t, open.Worded("the words").Closed(), "Worded invented the fact")
	require.False(t, provisionalOf("b.md", 0).Closed(), "a provisional chunk has no ends to be closed at")
}

// TestEachWindowIsInTextOrder is the store's view, the one exported walk: every window,
// in the order they were given.
func TestEachWindowIsInTextOrder(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEachWindowIsInTextOrder")()
	c := windowed(t, "a.md", []int{0, 40, 80}, []float64{1, 0, 0}, []float64{0, 1, 0}, []float64{0, 0, 1})
	var offs []int
	c.EachWindow(func(w Window) { offs = append(offs, w.Offset) })
	require.Equal(t, []int{0, 40, 80}, offs)
	var none []int
	provisionalOf("b.md", 0).EachWindow(func(w Window) { none = append(none, w.Offset) })
	require.Empty(t, none)
}
