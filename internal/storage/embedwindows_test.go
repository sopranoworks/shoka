package storage

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The window rule (embedwindows.go), pinned at the STORE's side: what a file's chunks
// are laid out as, and how an index maps back to the chunk's source. The rule itself —
// P1–P3, the one-sentence overlap, the ladder — is chunking.Indexes' and is pinned in
// internal/chunking (indexes_test.go); what is asserted here is that the store's layout
// IS that rule's output, over the store's own shapes, and that the texts sent are the
// spans' own bytes.
//
// RESTATED 2026-09-06. Until then these pinned the ARITHMETIC — stride W/2 and the
// guarantee that every passage of W − S + 1 bytes lies in some window — as
// TestWindows_TheGuaranteeHoldsAtEveryOffset and TestWindows_TheStrideIsHalfTheWidth. An
// index is cut at a sentence now (reports/progress/2026-09-06-a-chunk-is-a-paragraph.md
// §3), so those two are re-pinned below as the sentence properties; the guarantee they
// asserted no longer exists and is not asserted. None is deleted: each old name is given
// beside the pin that replaces it.

// shapes are the texts the layout is asserted over: prose in two writing systems, a text
// with no sentence at all, four-byte runes, and a text under the width.
func shapes() map[string]string {
	return map[string]string{
		"ascii":   strings.Repeat("the bound is a bound. it is a bound! ", 60),
		"han":     strings.Repeat("灯台の記録は港の実装に従うものであり。", 40),
		"emoji":   strings.Repeat("😀🚀", 300),
		"none":    strings.Repeat("x", 700),
		"short":   "under the width",
		"exactly": strings.Repeat("x", 64),
		"empty":   "",
	}
}

// TestWindows_EverySentenceAndAdjacentPairIsWholeInSomeIndex (was
// TestWindows_TheGuaranteeHoldsAtEveryOffset): the layout the store makes for a chunk is
// chunking.Indexes' own output — within the width, rune-aligned, first at 0, last at the
// end, no gap — and it holds P1 and P2 over the chunk's sentences. The guarantee the old
// name asserted, a passage of W − S + 1 bytes at every offset, is gone with the stride.
func TestWindows_EverySentenceAndAdjacentPairIsWholeInSomeIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_EverySentenceAndAdjacentPairIsWholeInSomeIndex")()
	for name, text := range shapes() {
		for _, width := range []int{7, 16, 64, 100, 257} {
			ch := chunking.Chunk{Text: text, EndByte: len(text)}
			layout, texts := chunkWindows([]chunking.Chunk{ch}, width)
			require.Len(t, layout, 1)
			ws := layout[0]
			require.Equal(t, chunking.Indexes(text, width), ws, "%s @%d: the layout is not the rule's output", name, width)
			require.NotEmpty(t, ws, "%s @%d", name, width)
			require.Equal(t, 0, ws[0].Off, "%s @%d: the first index starts at 0", name, width)
			last := ws[len(ws)-1]
			require.Equal(t, len(text), last.End(), "%s @%d: the last index ends at the end", name, width)
			require.Len(t, texts, len(ws))
			for i, w := range ws {
				require.Equal(t, text[w.Off:w.End()], texts[i], "%s @%d: the text sent is not the span's bytes", name, width)
				if utf8.RuneCountInString(texts[i]) > 1 {
					require.LessOrEqual(t, w.Len, width, "%s @%d: index %d is wider than the width", name, width, i)
				}
				require.True(t, w.Off == 0 || utf8.RuneStart(text[w.Off]), "%s @%d: index %d starts inside a rune", name, width, i)
				require.True(t, w.End() == len(text) || utf8.RuneStart(text[w.End()]), "%s @%d: index %d ends inside a rune", name, width, i)
				if i > 0 {
					require.Greater(t, w.Off, ws[i-1].Off, "%s @%d: indexes advance", name, width)
					require.LessOrEqual(t, w.Off, ws[i-1].End(), "%s @%d: a gap between indexes %d and %d", name, width, i-1, i)
				}
			}
			held := func(start, end int) bool {
				for _, w := range ws {
					if w.Off <= start && end <= w.End() {
						return true
					}
				}
				return false
			}
			sents := chunking.Sentences(text)
			for i, s := range sents {
				if s.Len <= width {
					require.Truef(t, held(s.Off, s.End()), "%s @%d: P1: sentence %d is in no index", name, width, i)
				}
				if i > 0 && sents[i-1].Len+s.Len <= width {
					require.Truef(t, held(sents[i-1].Off, s.End()), "%s @%d: P2: sentences %d and %d are whole in no index", name, width, i-1, i)
				}
			}
		}
	}
}

// TestWindows_OneWindowIsWhatTheRuleProducesForAChunkThatFits is §2.1's question,
// answered: there is no branch on fitting. The same function, at the same width, gives
// one index for a text under the width, one for a text exactly at it, and several past
// it — and the one index IS the whole text at offset 0.
func TestWindows_OneWindowIsWhatTheRuleProducesForAChunkThatFits(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_OneWindowIsWhatTheRuleProducesForAChunkThatFits")()
	for _, text := range []string{"", "x", strings.Repeat("y", 63), strings.Repeat("z", 64), "灯台の記録"} {
		layout, _ := chunkWindows([]chunking.Chunk{{Text: text, EndByte: len(text)}}, 64)
		require.Len(t, layout[0], 1, "%q at 64", text)
		require.Equal(t, chunking.IndexSpan{Off: 0, Len: len(text)}, layout[0][0])
	}
	layout, _ := chunkWindows([]chunking.Chunk{{Text: strings.Repeat("z", 65), EndByte: 65}}, 64)
	require.Greater(t, len(layout[0]), 1, "one byte over: several")
	// No bound at all is one index too, whatever the length.
	layout, _ = chunkWindows([]chunking.Chunk{{Text: strings.Repeat("z", 10000), EndByte: 10000}}, 0)
	require.Len(t, layout[0], 1)
}

// TestWindows_EveryJoinRepeatsOneSentence (was TestWindows_TheStrideIsHalfTheWidth): the
// consequence over a text is no longer "every byte in exactly two windows" but "every
// join repeats exactly one sentence, and no byte is in more than two indexes". The stride
// function the old pin named is gone, and a grep for it in production sources finds
// nothing.
func TestWindows_EveryJoinRepeatsOneSentence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_EveryJoinRepeatsOneSentence")()
	text := strings.Repeat("one sentence here. and another one. ", 60)
	layout, _ := chunkWindows([]chunking.Chunk{{Text: text, EndByte: len(text)}}, 100)
	ws := layout[0]
	require.Greater(t, len(ws), 2, "the fixture is not posed: fewer than two joins")
	for i := 1; i < len(ws); i++ {
		a, b := ws[i-1], ws[i]
		require.Less(t, b.Off, a.End(), "join %d carries no overlap although the sentences are short", i)
		require.Len(t, chunking.Sentences(text[b.Off:a.End()]), 1, "join %d repeats more than one sentence", i)
		if i+1 < len(ws) {
			require.GreaterOrEqual(t, ws[i+1].Off, a.End(), "a byte is in three indexes")
		}
	}
}

// TestWindows_TheOffsetIsOfTheSourceNotOfThePrefixedText: a paragraph piece of a
// one-chunk document is embedded with its heading in front (chunking.paragraphs; until
// RuleVersion 4, a sub-split continuation piece was), and the window offset the store
// records is measured from the chunk's SOURCE bytes, so StartByte + Offset is a byte of
// the document. A window that begins inside the prefix records 0.
func TestWindows_TheOffsetIsOfTheSourceNotOfThePrefixedText(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_TheOffsetIsOfTheSourceNotOfThePrefixedText")()
	doc := "# Heading here\n\nA first paragraph.\n\n" + strings.Repeat("灯台の記録は港の実装に従う。", 40) + "\n"
	chunks := chunking.SplitHeadings(doc)
	var pieces []chunking.Chunk
	for _, c := range chunks {
		if strings.HasPrefix(c.Text, "# Heading here\n") && c.StartByte > len("# Heading here\n\n") {
			pieces = append(pieces, c)
		}
	}
	require.NotEmpty(t, pieces, "the fixture makes no continuation piece; nothing carries a prefix")
	for _, ch := range pieces {
		prefix := len(ch.Text) - (ch.EndByte - ch.StartByte)
		require.Equal(t, len("# Heading here\n"), prefix, "the prefix is the heading and a newline")
		for _, w := range chunking.Indexes(ch.Text, 120) {
			off, length := sourceWindow(ch, w)
			require.GreaterOrEqual(t, off, 0)
			require.LessOrEqual(t, off+length, ch.EndByte-ch.StartByte, "a window ends inside the source")
			if w.Off >= prefix {
				require.Equal(t, w.Off-prefix, off, "a window past the prefix is shifted by it")
				require.Equal(t, w.Len, length)
			} else {
				require.Equal(t, 0, off, "a window beginning inside the prefix starts at the source's start")
			}
			// And the bytes named ARE the document's: the window's source text is a
			// suffix of the window's embedded text.
			src := doc[ch.StartByte+off : ch.StartByte+off+length]
			require.True(t, strings.HasSuffix(ch.Text[w.Off:w.End()], src),
				"the source window %q is not the tail of the embedded window", src)
		}
	}
	// A chunk with no prefix: the identity.
	plain := chunking.SplitHeadings("one line of text")[0]
	for _, w := range chunking.Indexes(plain.Text, 5) {
		off, length := sourceWindow(plain, w)
		require.Equal(t, w.Off, off)
		require.Equal(t, w.Len, length)
	}
}

// TestWindows_TheOffsetOfAStrippedChunkIsItsSourceByte (2026-09-06): a chunk of the YAML
// or JSON rule embeds its key path and its retained text — shorter than its span, with
// escapes decoded — and the window the store records for it is where, in the SOURCE,
// the index's first retained byte was taken from: inside the chunk's span, at a byte of
// the run the index begins in, and monotone across the indexes. Until 2026-09-06
// sourceWindow subtracted a prefix computed as len(Text) − span, which is negative for
// a stripped chunk and was clamped to 0, so a stripped offset went through unshifted.
func TestWindows_TheOffsetOfAStrippedChunkIsItsSourceByte(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWindows_TheOffsetOfAStrippedChunkIsItsSourceByte")()
	var y strings.Builder
	y.WriteString("# The comment run explaining the key, sentence by sentence.\n")
	for i := 0; i < 40; i++ {
		y.WriteString("# Sentence number " + strings.Repeat("x", i%9) + " of the run. It says something.\n")
	}
	y.WriteString("key: \"a value with an escaped \\u00e9 in it\"\n")
	doc := y.String()
	chunks := chunking.Split("a.yaml", doc, 0)
	require.Len(t, chunks, 1)
	ch := chunks[0]
	require.True(t, ch.Closed)
	span := doc[ch.StartByte:ch.EndByte]
	require.Less(t, len(ch.Text), len(span), "the fixture is not posed: the chunk is not stripped")
	ws := chunking.Indexes(ch.Text, 300)
	require.Greater(t, len(ws), 2, "the fixture is not posed: one index")
	prev := -1
	for i, w := range ws {
		off, length := sourceWindow(ch, w)
		require.GreaterOrEqual(t, off, 0)
		require.LessOrEqual(t, off+length, len(span), "index %d's window ends past the source", i)
		require.GreaterOrEqual(t, off, prev, "index %d's window is before the previous one's", i)
		prev = off
		if i == 0 {
			require.Equal(t, 0, off, "the first window begins inside the prefix and is held at 0")
			continue
		}
		// The index begins on a retained byte, and that byte's source is where the
		// window begins: for this fixture every index begins inside a comment line, so
		// the source there is the comment's own text.
		first := ch.Text[w.Off : w.Off+1]
		require.Equal(t, first, span[off:off+1], "index %d: the window's first source byte is not the index's first text byte", i)
	}
}
