package storage

import (
	"unicode/utf8"

	"github.com/sopranoworks/shoka/internal/chunking"
)

// How a chunk is EMBEDDED when the embedder would not take it whole (2026-09-02, one
// chunk, several vectors — open.md AG, decided; AH, built).
//
// # What this is, and what it is not
//
// It is not a splitter. chunking.SplitHeadings decides what a chunk IS — a document's
// section, divided at the bound the configured embedder derives, inside a line where it
// must (RuleVersion 3) — and nothing here changes a chunk's text, its span or its
// ordinal. What this decides is what is SENT to the embedder for one chunk: one request
// carrying the chunk's text, or several carrying overlapping stretches of it, each within
// the width the embedder accepts. The chunk stays one row; the vectors that come back are
// its windows (document.Window), and its similarity to a question is the best of them
// (document.Chunk.Meets).
//
// # The width is the embedder's, not a constant
//
// On the ordinary path the width is the derived bound (FSGitStorage.vectorMaxBytes) —
// the same number the splitter divided at — so every chunk is under it and the rule
// below produces ONE window per chunk, with no branch on whether it fits: a window that
// reaches the end of the text is the last, and for a text under the width the first
// window reaches it. Several windows arise where the embedder's acceptance turns out
// NARROWER than the derived bound: a refusal that states its own limit
// (llm.InputTooLarge) gives a width (embedNarrowed), and the chunk is embedded as windows
// at that width instead of the file being re-split at it. What that buys is the row set
// the splitter made — one chunk, one ordinal, one key — surviving the refusal, and a
// passage inside the chunk surviving whole in some window rather than being cut where the
// narrower bound happened to fall. What it costs is stated in
// reports/2026-09-02-ag-overlap-or-gse.md §2.2 and §3.2.
//
// # The stride, from the guarantee
//
// Windows of width W start at multiples of the stride S. A passage of L bytes beginning
// at offset p lies inside the last window starting at or before it exactly when
// (p mod S) + L ≤ W, and the worst case is p mod S = S − 1, so:
//
//	every passage of W − S + 1 bytes or fewer lies wholly inside some window, whatever
//	its offset, and nothing longer is guaranteed.
//
// The stride is HALF the width. That is the largest stride at which the guarantee still
// reaches half the width — the point where the longest passage that is sure to survive is
// as long as the step between windows — and it is the smallest overlap that still covers
// every boundary: each byte of the text, except the first and last half-window, lies in
// exactly two windows. A smaller stride buys proportionally more guarantee at
// proportionally more cost (W/4 guarantees 3W/4 at four windows per width instead of
// two); a larger one leaves a passage shorter than a window with no window that holds it.
// No number here is measured: S follows from W, and W follows from the embedder.
//
// # Runes are never cut
//
// A window's start is moved UP to a rune boundary and its end DOWN to one, exactly as the
// splitter's last resort never cuts a rune (chunking, TestAnIndivisibleRuneIsNeverCut):
// an embedder tokenises bytes, and half a rune is not text. Each start is the stride past
// the previous start, moved up, so windows advance by at least the stride and never
// exceed the width. Because a passage is itself whole runes, its start and its end are
// rune boundaries, and the guarantee above holds for it EXACTLY: a boundary below the
// next window's start is below the unmoved start it was moved up from, and a boundary at
// or below start + W is at or below the end moved down from it. A width narrower than one
// rune is the one degenerate case, and there the rune wins: the window is that rune.

// textWindow is one window of a chunk's TEXT — the bytes sent to the embedder — before
// it becomes a document.Window of the chunk's source span.
type textWindow struct {
	off, length int
}

// windowStride is the stride for a width: half of it, and never less than one byte.
func windowStride(width int) int {
	if s := width / 2; s > 0 {
		return s
	}
	return 1
}

// windowsOver is the rule: the windows of `text` at `width`, in text order. The first
// starts at 0 and the last ends at len(text); a text no longer than the width — or a
// width of zero or less, which is no bound — is one window, and that is the rule's own
// output rather than a case of its own.
func windowsOver(text string, width int) []textWindow {
	n := len(text)
	stride := windowStride(width)
	var out []textWindow
	for start := 0; ; start = runeCeil(text, start+stride) {
		end := n
		if width > 0 && start+width < n {
			end = runeFloor(text, start+width)
		}
		if end <= start {
			// A width narrower than the rune at this start: the rune wins.
			end = runeCeil(text, start+1)
		}
		out = append(out, textWindow{off: start, length: end - start})
		if end >= n {
			return out
		}
	}
}

// runeFloor is the largest rune boundary at or before i; runeCeil the smallest at or
// after it. Both are the identity at the ends of the text.
func runeFloor(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeCeil(s string, i int) int {
	for i > 0 && i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	if i > len(s) {
		return len(s)
	}
	return i
}

// chunkWindows is windowsOver applied to a file's chunks: the layout, one window set per
// chunk, and the texts to embed, one per window across every chunk in chunk order. The
// two are one traversal, so the vectors that come back for the texts map to the layout
// by position.
func chunkWindows(chunks []chunking.Chunk, width int) (layout [][]textWindow, texts []string) {
	layout = make([][]textWindow, len(chunks))
	for i, ch := range chunks {
		layout[i] = windowsOver(ch.Text, width)
		for _, w := range layout[i] {
			texts = append(texts, ch.Text[w.off:w.off+w.length])
		}
	}
	return layout, texts
}

// sourceWindow is a text window as a window of the chunk's SOURCE span: the text a
// continuation piece is embedded as carries its section heading in front
// (chunking.subSplit), which is not at that place in the file, so the offset a reader
// grows text from is the text offset less that prefix, held at zero for a window that
// begins inside the prefix. For every chunk that carries no prefix — and every first
// window — it is the identity.
func sourceWindow(ch chunking.Chunk, w textWindow) (offset, length int) {
	prefix := len(ch.Text) - (ch.EndByte - ch.StartByte)
	if prefix < 0 {
		prefix = 0
	}
	start, end := w.off-prefix, w.off+w.length-prefix
	if start < 0 {
		start = 0
	}
	if end < start {
		end = start
	}
	return start, end - start
}
