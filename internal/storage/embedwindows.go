package storage

import (
	"github.com/sopranoworks/shoka/internal/chunking"
)

// How a chunk is EMBEDDED (2026-09-02, one chunk, several vectors — open.md AG, decided;
// AH, built; 2026-09-06, the indexes cut at sentences — a-chunk-is-a-paragraph §3, §3a).
//
// # What this is, and what it is not
//
// It is not a splitter. chunking.SplitHeadings decides what a chunk IS, and nothing here
// changes a chunk's text, its span or its ordinal. What this decides is what is SENT to
// the embedder for one chunk: one request carrying the chunk's text, or several carrying
// overlapping stretches of it, each within the width the embedder accepts. The chunk stays
// one row; the vectors that come back are its windows (document.Window), and its
// similarity to a question is the best of them (document.Chunk.Meets).
//
// # The width is the embedder's, not a constant
//
// The width is the derived request width (FSGitStorage.vectorMaxBytes) — what one
// embedding request may carry, a fact about the endpoint. A chunk is not sized to it: a
// chunk is a section or a paragraph, whatever its length, and a chunk wider than a
// request is embedded as several indexes of its text, each within the width, so a row is
// never cut to fit a request. K > 1 is therefore ORDINARY — every chunk over the width
// carries several — and it also arises where the embedder's acceptance turns out narrower
// than the derived width: a chunk the endpoint answered with an error instead of a vector
// is embedded again at a narrower width (embedNarrowed) instead of the file being re-split
// at it. What that buys is the row set the splitter made — one chunk, one ordinal, one key
// — surviving the refusal.
//
// # The rule is the chunking package's
//
// chunking.Indexes divides a text into the indexes it is embedded as: whole sentences
// packed to the width, one sentence repeated at each join, the ladder descending inside a
// sentence wider than the width. It lives beside the boundary ranks it is made of, and
// this file only applies it to a file's chunks and maps each index back to the chunk's
// SOURCE span. There is no stride and no offset arithmetic here any more: an index's
// position is its own span, computed once by the rule and stored with its vector.

// chunkWindows is chunking.Indexes applied to a file's chunks: the layout, one index set
// per chunk, and the texts to embed, one per index across every chunk in chunk order. The
// two are one traversal, so the vectors that come back for the texts map to the layout by
// position.
func chunkWindows(chunks []chunking.Chunk, width int) (layout [][]chunking.IndexSpan, texts []string) {
	layout = make([][]chunking.IndexSpan, len(chunks))
	for i, ch := range chunks {
		layout[i] = chunking.Indexes(ch.Text, width)
		for _, w := range layout[i] {
			texts = append(texts, ch.Text[w.Off:w.End()])
		}
	}
	return layout, texts
}

// sourceWindow is a text index as a window of the chunk's SOURCE span: where, in the
// chunk's own bytes, the text the index is of begins and ends. It is a question put to
// the chunk (chunking.Chunk.SourceOffset), which owns the map from its Text to its
// source — the heading-prefix shift for a Markdown chunk, the run table the strip walk
// recorded for a JSON or YAML chunk — and this function no longer knows how the map is
// made. Until 2026-09-06 it subtracted the prefix here, which was the Markdown map
// written into the store; a stripped chunk's text offset would have gone through
// unshifted (reports/progress/2026-09-06-the-pointer-is-the-index.md §2.6).
func sourceWindow(ch chunking.Chunk, w chunking.IndexSpan) (offset, length int) {
	start := ch.SourceOffset(w.Off)
	end := ch.SourceOffset(w.End())
	if end < start {
		end = start
	}
	return start, end - start
}
