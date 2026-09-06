package chunking

import (
	"strings"
	"unicode/utf8"
)

// How a chunk's TEXT is divided into the INDEXES it is embedded as (2026-09-06; decided in
// reports/progress/2026-09-06-a-chunk-is-a-paragraph.md §3 and §3a).
//
// # What this is, and what it is not
//
// It is not the splitter. SplitHeadings decides what a chunk IS — a document's section, or
// a paragraph where the document has no sections — and nothing here changes a chunk's
// text, its span or its ordinal. What this decides is what is SENT to the embedder for
// one chunk: one request carrying the chunk's text, or several carrying overlapping
// stretches of it, each within the width the embedder accepts. The chunk stays one row;
// the vectors that come back are its windows, and its similarity to a question is the
// best of them (storage's document.Chunk.Meets).
//
// # An index is cut at a sentence
//
// Until 2026-09-06 the windows were arithmetic: width W, stride W/2, every start a
// multiple of the stride moved up to a rune boundary. That gave a guarantee — every
// passage of W − S + 1 bytes lies whole in some window — and it bought a containment no
// ranking used, at the price of cutting every window in the middle of whatever it
// happened to land on: a window was of half a sentence and half of the next. A sentence
// is a unit of meaning and a byte offset is not, so:
//
//   - the text is divided into SENTENCES, at the boundaries linesplit.go ranks 1 — the
//     punctuation two writing systems end a sentence with;
//   - whole sentences are packed into an index up to the width;
//   - every join repeats ONE sentence: the last sentence of index i is the first of
//     index i+1, so a pair of adjacent sentences is never split between two indexes with
//     neither holding both;
//   - a sentence wider than the width on its own is divided by the ladder — at a line
//     boundary inside it where there is one, else by bestCut's ranks — and its pieces
//     stand in for sentences.
//
// # What it promises, stated so it can be checked
//
//	(P1) Every sentence no longer than the width is whole in some index.
//	(P2) Every pair of adjacent sentences whose total is no longer than the width is
//	     whole in some index.
//	(P3) Every index is at most the width, and every index ends at a sentence boundary
//	     unless its last sentence is itself longer than the width.
//
// P1 follows from packing whole sentences; P2 from P1 plus the one-sentence overlap; P3
// is the packing rule and the over-width case. None of the three is a number from a
// measurement: the width is the embedder's and "sentence" is boundaryRank == 1. Where the
// overlap cannot be had — the next sentence does not fit beside the repeated one — the
// join carries none, and P2 is stated with exactly that exclusion. What is LOST against
// the arithmetic, said plainly: a passage that is not a sentence — half of one and half of
// the next — has no guarantee any more; the arithmetic held every such passage up to
// W/2 + 1 bytes.
//
// # Runes are never cut
//
// A sentence boundary is a rune boundary, and the ladder's last resort is a rune boundary
// (bestCut), so every index starts and ends on one: an embedder tokenises bytes, and half a
// rune is not text. A single rune wider than the width is the one degenerate case, and
// there the rune wins, as it does for the splitter (TestAnIndivisibleRuneIsNeverCut).

// IndexSpan is one index of a chunk's text: a span of Text, in bytes, Off inclusive and
// Off+Len exclusive. The first index starts at 0 and the last ends at len(Text).
type IndexSpan struct {
	Off, Len int
}

// End is the exclusive end of the span.
func (s IndexSpan) End() int { return s.Off + s.Len }

// Indexes is the rule: the indexes of text at width, in text order. A text no longer than
// the width — or a width of zero or less, which is no bound — is one index, and that is
// the rule's own output rather than a case of its own.
func Indexes(text string, width int) []IndexSpan {
	n := len(text)
	if width <= 0 || n <= width {
		return []IndexSpan{{Off: 0, Len: n}}
	}
	// The sentences, with an over-width one replaced by the ladder's pieces of it.
	var pieces []IndexSpan
	for _, s := range Sentences(text) {
		if s.Len <= width {
			pieces = append(pieces, s)
			continue
		}
		prev := s.Off
		for _, cut := range sentenceCuts(text[s.Off:s.End()], width) {
			pieces = append(pieces, IndexSpan{Off: prev, Len: s.Off + cut - prev})
			prev = s.Off + cut
		}
	}
	var out []IndexSpan
	for i := 0; i < len(pieces); {
		// Pack whole pieces from i while they fit. At least one is taken whatever its
		// size, since a piece wider than the width is a single rune the ladder could
		// not divide.
		j, total := i, 0
		for j < len(pieces) && (j == i || total+pieces[j].Len <= width) {
			total += pieces[j].Len
			j++
		}
		out = append(out, IndexSpan{Off: pieces[i].Off, Len: pieces[j-1].End() - pieces[i].Off})
		if j >= len(pieces) {
			return out
		}
		// The overlap: the next index begins at this one's last piece when that piece
		// and the following one fit together, so the pair is whole in the next index.
		// Otherwise the join carries none, and the next index begins at the next piece.
		if pieces[j-1].Len+pieces[j].Len <= width {
			i = j - 1
		} else {
			i = j
		}
	}
	return out
}

// Sentences divides text at its sentence boundaries — the rank-1 boundaries of
// linesplit.go, between two runes — into spans that cover it exactly, in order. A text
// with no such boundary is one sentence. Exported for the pins that state P1–P3 in terms
// of the rule's own sentences rather than a restatement of them.
func Sentences(text string) []IndexSpan {
	var out []IndexSpan
	start := 0
	prev, w := utf8.DecodeRuneInString(text)
	for i := w; i < len(text); {
		next, nw := utf8.DecodeRuneInString(text[i:])
		if boundaryRank(prev, next) == 1 {
			out = append(out, IndexSpan{Off: start, Len: i - start})
			start = i
		}
		prev = next
		i += nw
	}
	if len(text) > start || len(out) == 0 {
		out = append(out, IndexSpan{Off: start, Len: len(text) - start})
	}
	return out
}

// sentenceCuts returns the exclusive end offsets at which ONE sentence wider than the
// width is divided so that every piece is at most width bytes — the last entry is always
// len(s). The ladder descends where no sentence boundary is: a line boundary inside the
// window first, then bestCut's ranks (clause, word gap, structural, script change, rune).
//
// Progress is guaranteed: a line cut is strictly past the piece's start, and bestCut never
// returns an offset at or before it.
func sentenceCuts(s string, width int) []int {
	if width < 1 {
		width = 1
	}
	var cuts []int
	p := 0
	for len(s)-p > width {
		hi := p + width
		n := 0
		if nl := strings.LastIndexByte(s[p:hi], '\n'); nl >= 0 && p+nl+1 <= hi {
			n = p + nl + 1 // the piece keeps its line's separator, as a line-group piece does
		}
		if n <= p {
			n = bestCut(s, p, hi)
		}
		if n >= len(s) {
			// The last resort had to take a whole rune wider than the window, and it
			// reached the end doing so. There is no cut left to make.
			break
		}
		cuts = append(cuts, n)
		p = n
	}
	return append(cuts, len(s))
}
