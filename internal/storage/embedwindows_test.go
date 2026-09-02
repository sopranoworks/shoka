package storage

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/chunking"
)

// The window rule (embedwindows.go), pinned as PROPERTIES over generated shapes and never
// as numbers: §5's first pin. "A chunk over the bound is embedded as several windows, at
// the derived width, with the stride §2.1 argues — and the guarantee holds: a passage of
// W − S + 1 bytes at any offset is inside some window. Assert the property, not a number."

// shapes are the texts the properties are asserted over: ASCII, three-byte runes, four-byte
// runes, a mixture, and a pseudo-random mixture — so a window that cut a rune, or a
// snapped start that broke the guarantee, has somewhere to show.
func shapes() map[string]string {
	rng := rand.New(rand.NewSource(20260902))
	alphabet := []rune("ab cd\nef、灯台の記録は港の実装に従う😀🚀é")
	var mixed strings.Builder
	for i := 0; i < 900; i++ {
		mixed.WriteRune(alphabet[rng.Intn(len(alphabet))])
	}
	return map[string]string{
		"ascii":   strings.Repeat("the bound is a bound ", 60),
		"han":     strings.Repeat("灯台の記録は港の実装に従うものであり", 40),
		"emoji":   strings.Repeat("😀🚀", 300),
		"mixed":   strings.Repeat("a灯😀b台🚀", 150),
		"random":  mixed.String(),
		"short":   "under the width",
		"exactly": strings.Repeat("x", 64),
		"empty":   "",
	}
}

// TestWindows_TheGuaranteeHoldsAtEveryOffset is the geometry, asserted by brute force:
// over every shape and several widths, every window is within the width, starts and ends
// on a rune boundary, the first starts at 0 and the last ends at the end — and every
// whole-rune passage of W − S + 1 bytes or fewer, at EVERY offset, lies inside some
// window. The width and the passage length are related by the rule's own stride, so
// nothing measured is written here.
func TestWindows_TheGuaranteeHoldsAtEveryOffset(t *testing.T) {
	for name, text := range shapes() {
		for _, width := range []int{7, 16, 64, 100, 257} {
			ws := windowsOver(text, width)
			stride := windowStride(width)
			require.NotEmpty(t, ws, "%s @%d", name, width)
			require.Equal(t, 0, ws[0].off, "%s @%d: the first window starts at 0", name, width)
			last := ws[len(ws)-1]
			require.Equal(t, len(text), last.off+last.length, "%s @%d: the last window ends at the end", name, width)
			for i, w := range ws {
				require.LessOrEqual(t, w.length, width, "%s @%d: window %d is wider than the width", name, width, i)
				require.True(t, w.off == 0 || utf8.RuneStart(text[w.off]), "%s @%d: window %d starts inside a rune", name, width, i)
				end := w.off + w.length
				require.True(t, end == len(text) || utf8.RuneStart(text[end]), "%s @%d: window %d ends inside a rune", name, width, i)
				if i > 0 {
					require.Greater(t, w.off, ws[i-1].off, "%s @%d: windows advance", name, width)
					require.LessOrEqual(t, w.off, ws[i-1].off+ws[i-1].length, "%s @%d: a gap between windows %d and %d", name, width, i-1, i)
				}
			}
			// The guarantee. Every whole-rune passage of at most W − S + 1 bytes, at
			// every rune offset, is inside some window.
			guarantee := width - stride + 1
			for start := 0; start < len(text); start++ {
				if !utf8.RuneStart(text[start]) {
					continue
				}
				for end := start + 1; end <= len(text) && end-start <= guarantee; end++ {
					if end < len(text) && !utf8.RuneStart(text[end]) {
						continue
					}
					held := false
					for _, w := range ws {
						if w.off <= start && end <= w.off+w.length {
							held = true
							break
						}
					}
					require.Truef(t, held, "%s @%d: the passage [%d,%d) of %d bytes (≤ W−S+1 = %d) is in no window",
						name, width, start, end, end-start, guarantee)
				}
			}
		}
	}
}

// TestWindows_OneWindowIsWhatTheRuleProducesForAChunkThatFits is §2.1's question,
// answered: there is no branch on fitting. The same function, at the same width, gives
// one window for a text under the width, one for a text exactly at it, and several past
// it — and the one window IS the whole text at offset 0.
func TestWindows_OneWindowIsWhatTheRuleProducesForAChunkThatFits(t *testing.T) {
	for _, text := range []string{"", "x", strings.Repeat("y", 63), strings.Repeat("z", 64), "灯台の記録"} {
		ws := windowsOver(text, 64)
		require.Len(t, ws, 1, "%q at 64", text)
		require.Equal(t, textWindow{off: 0, length: len(text)}, ws[0])
	}
	require.Greater(t, len(windowsOver(strings.Repeat("z", 65), 64)), 1, "one byte over: several")
	// No bound at all is one window too, whatever the length.
	require.Len(t, windowsOver(strings.Repeat("z", 10000), 0), 1)
}

// TestWindows_TheStrideIsHalfTheWidth pins the ratio §2.1 argues: S = W/2, so the
// guarantee is W − W/2 + 1 — at least half the width plus one — and it is a FUNCTION of
// the width, moving with it, never a constant. Asserted as the relation, over widths.
func TestWindows_TheStrideIsHalfTheWidth(t *testing.T) {
	for _, w := range []int{2, 3, 16, 17, 512, 1382, 5529, 22000} {
		s := windowStride(w)
		require.Equal(t, w/2, s, "width %d", w)
		require.GreaterOrEqual(t, w-s+1, w/2+1, "width %d: the guarantee reaches half the width", w)
	}
	require.Equal(t, 1, windowStride(1), "a width of one still advances")
	require.Equal(t, 1, windowStride(0), "and so does no bound")
	// The consequence over a text: at half-width stride every byte past the first
	// half-window and before the last is in exactly two windows.
	text := strings.Repeat("a", 1000)
	ws := windowsOver(text, 100)
	for b := 50; b < 950; b++ {
		in := 0
		for _, w := range ws {
			if w.off <= b && b < w.off+w.length {
				in++
			}
		}
		require.Equal(t, 2, in, "byte %d", b)
	}
}

// TestWindows_TheOffsetIsOfTheSourceNotOfThePrefixedText: a continuation piece is
// embedded with its section heading in front (chunking.subSplit), and the window offset
// the store records is measured from the chunk's SOURCE bytes, so StartByte + Offset is
// a byte of the document. A window that begins inside the prefix records 0.
func TestWindows_TheOffsetIsOfTheSourceNotOfThePrefixedText(t *testing.T) {
	doc := "# Heading here\n\n" + strings.Repeat("灯台の記録は港の実装に従う。", 40) + "\n"
	chunks := chunking.SplitHeadings(doc, 300)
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
		for _, w := range windowsOver(ch.Text, 120) {
			off, length := sourceWindow(ch, w)
			require.GreaterOrEqual(t, off, 0)
			require.LessOrEqual(t, off+length, ch.EndByte-ch.StartByte, "a window ends inside the source")
			if w.off >= prefix {
				require.Equal(t, w.off-prefix, off, "a window past the prefix is shifted by it")
				require.Equal(t, w.length, length)
			} else {
				require.Equal(t, 0, off, "a window beginning inside the prefix starts at the source's start")
			}
			// And the bytes named ARE the document's: the window's source text is a
			// suffix of the window's embedded text.
			src := doc[ch.StartByte+off : ch.StartByte+off+length]
			require.True(t, strings.HasSuffix(ch.Text[w.off:w.off+w.length], src),
				"the source window %q is not the tail of the embedded window", src)
		}
	}
	// A chunk with no prefix: the identity.
	plain := chunking.SplitHeadings("one line of text", 0)[0]
	for _, w := range windowsOver(plain.Text, 5) {
		off, length := sourceWindow(plain, w)
		require.Equal(t, w.off, off)
		require.Equal(t, w.length, length)
	}
	_ = fmt.Sprint
}
