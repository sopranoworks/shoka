// Package chunking splits document content into chunks for embedding. It is
// deliberately dependency-free (pure string work — no storage, git, or LLM
// imports) so BOTH the storage vector worker (which indexes chunk vectors) and
// internal/librariansrc (which filters chunks transiently) can import it without
// a layering cycle: the storage layer cannot import librariansrc, so the shared
// splitter lives here, below both.
//
// Two splitters are provided:
//   - SplitHeadings: heading-anchored chunks for the persistent chunk index. One
//     chunk per Markdown ATX heading; this is the granularity the measurement
//     recommended (see design/2026-07-25-embedding-and-semantic-search-findings.md).
//   - SplitParagraphs: the original paragraph/size splitter, used transiently by
//     the librarian's chunkFilter. Kept here so there is exactly one copy.
package chunking

import "strings"

// RuleVersion identifies the splitting RULE. It is recorded in the vector store's
// BuildConditions (_meta) and compared at project open: a change to the splitting
// logic that alters output for some input invalidates every stored chunk vector,
// so this MUST be bumped whenever SplitHeadings' output can change for any input
// (heading detection, frontmatter/preamble handling, the no-min-merge decision,
// ordinal assignment, the sub-chunk heading-prefix, or the sub-split algorithm).
// A golden snapshot test (chunking_golden_test.go) fails when the output changes
// without a bump, so this is enforced rather than merely remembered.
//
// 2 adds the byte span (StartByte/EndByte) to every emitted chunk.
const RuleVersion = 2

// Chunk is one unit of content to embed. StartLine is the 0-based inclusive line
// of the chunk's first source line; EndLine is exclusive. Ordinal is the chunk's
// 0-based position in document order — the stable key component in the store.
//
// # The byte span, and what it is a span OF
//
// StartByte is the offset in the ORIGINAL content at which the chunk's first
// source line begins; EndByte is exclusive and lands on the newline that ends the
// last source line (or on len(content) for the final line). The invariant, which
// TestByteSpansAreTheSourceBytes asserts over every branch:
//
//	content[StartByte:EndByte] == strings.Join(lines[StartLine:EndLine], "\n")
//
// It is a span of the SOURCE, exactly as the line span is — not of Text. The two
// differ for a sub-split continuation piece, which gets its section's heading
// prefixed to Text so it keeps its topical anchor; the heading is not at that
// place in the file and the span does not claim it is. One rule, both splitters,
// no branch where the unit of the span depends on how the chunk was produced.
//
// # Why it is stored at all
//
// Because a search knows a BYTE offset — that is what scanning a document
// produces — and had to open the document and count newlines to find out which
// part that offset was in. With the span recorded, the part is a comparison
// against records the search is already reading. See storage.chunkVecsForPath.
type Chunk struct {
	Text          string
	StartLine     int
	EndLine       int
	StartByte     int
	EndByte       int
	Ordinal       int
	IsFrontmatter bool
}

// lineStarts returns the byte offset at which each line begins, with one extra
// entry past the end: starts[i] for i in [0,len(lines)] and starts[len(lines)] ==
// len(content)+1.
//
// It reconstructs what strings.Split removed. Both splitters split on "\n" and
// join on "\n", so a line's offset is the running sum of the preceding lines'
// lengths plus one separator each — no rescan of the content, and one int slice
// per document rather than per chunk.
func lineStarts(lines []string) []int {
	starts := make([]int, len(lines)+1)
	n := 0
	for i, l := range lines {
		starts[i] = n
		n += len(l) + 1 // the separator strings.Split consumed
	}
	starts[len(lines)] = n
	return starts
}

// fillByteSpans derives every chunk's byte span from its line span.
//
// Done once, at the end, for both splitters: the line span is the thing each
// emit path already computes correctly (including the sub-split's line groups
// and the paragraph splitter's merges), so deriving from it is one rule rather
// than a rule per emit site — and there is no path that can emit a chunk with a
// line span and forget the bytes.
//
// EndByte is starts[EndLine]-1 because the joined text stops one byte short of
// the following line's start: that byte is the separator. A chunk always has
// EndLine >= 1 (every emit path rejects an empty span), and the indices are
// clamped anyway rather than trusted.
func fillByteSpans(chunks []Chunk, starts []int) {
	last := len(starts) - 1
	for i := range chunks {
		s, e := chunks[i].StartLine, chunks[i].EndLine
		if s < 0 {
			s = 0
		}
		if e > last {
			e = last
		}
		if e <= s {
			chunks[i].StartByte, chunks[i].EndByte = starts[s], starts[s]
			continue
		}
		chunks[i].StartByte = starts[s]
		chunks[i].EndByte = starts[e] - 1
	}
}

// isATXHeading reports whether a line is a Markdown ATX heading: 1-6 '#' followed
// by a space. Setext headings ('=='/'--' underlines) are deliberately NOT treated
// as headings — '---' is ambiguous with frontmatter and horizontal rules, and ATX
// is unambiguous and deterministic.
func isATXHeading(line string) bool {
	i := 0
	for i < len(line) && line[i] == '#' {
		i++
	}
	return i >= 1 && i <= 6 && i < len(line) && line[i] == ' '
}

// frontmatterEnd returns the exclusive line index at which a leading YAML
// frontmatter block (opening "---" on line 0, closing "---") ends, or 0 if the
// content does not begin with frontmatter.
func frontmatterEnd(lines []string) int {
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return 0
	}
	for i := 1; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "---" {
			return i + 1
		}
	}
	return 0
}

// SplitHeadings splits content into heading-anchored chunks: frontmatter (if any)
// is chunk 0; a preamble before the first heading is its own chunk; each ATX
// heading starts a new chunk spanning to the next heading. Empty/whitespace-only
// sections are skipped, but small non-empty chunks are KEPT (no min-size merging —
// a short heading/title is signal, not noise). A section whose byte length exceeds
// maxBytes is sub-split (paragraph then newline boundaries) so no chunk ever
// exceeds maxBytes — the no-truncation guarantee; maxBytes is the CONFIGURED
// embedder's derived input bound, never a hardcoded constant. maxBytes <= 0 means
// "no bound" (sections are never sub-split). Deterministic: identical content
// yields identical spans and ordinals.
func SplitHeadings(content string, maxBytes int) []Chunk {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	var out []Chunk
	emit := func(startLine, endLine int, isFM bool) {
		if startLine >= endLine {
			return
		}
		text := strings.Join(lines[startLine:endLine], "\n")
		if strings.TrimSpace(text) == "" {
			return
		}
		heading := ""
		if isATXHeading(lines[startLine]) {
			heading = lines[startLine]
		}
		for _, seg := range subSplit(lines, startLine, endLine, heading, maxBytes) {
			seg.Ordinal = len(out)
			seg.IsFrontmatter = isFM
			out = append(out, seg)
		}
	}

	body := frontmatterEnd(lines)
	if body > 0 {
		// Frontmatter is chunk 0, always (title/tags/summary are high-signal).
		emit(0, body, true)
	}

	// Preamble: content between frontmatter and the first heading.
	i := body
	for i < len(lines) && !isATXHeading(lines[i]) {
		i++
	}
	emit(body, i, false)

	// One chunk per heading section.
	for i < len(lines) {
		start := i
		i++
		for i < len(lines) && !isATXHeading(lines[i]) {
			i++
		}
		emit(start, i, false)
	}
	fillByteSpans(out, lineStarts(lines))
	return out
}

// subSplit returns the chunks for one section [startLine,endLine). If the section
// fits within maxBytes (or maxBytes<=0) it is a single chunk. Otherwise it is
// split on blank-line paragraph boundaries, then any still-oversize paragraph on
// single newlines, so no piece exceeds maxBytes; every piece after the first is
// prefixed with the section heading (if any) so each sub-chunk keeps its topical
// anchor. Spans always point at the piece's real source lines.
func subSplit(lines []string, startLine, endLine int, heading string, maxBytes int) []Chunk {
	whole := strings.Join(lines[startLine:endLine], "\n")
	if maxBytes <= 0 || len(whole) <= maxBytes {
		return []Chunk{{Text: whole, StartLine: startLine, EndLine: endLine}}
	}

	// Budget for the piece body, leaving room for a prefixed heading on
	// continuation pieces.
	budget := maxBytes
	if heading != "" {
		budget = maxBytes - len(heading) - 1
	}
	if budget < 1 {
		budget = 1
	}

	// Break the section into line-groups no larger than budget bytes, breaking at
	// blank lines where possible and otherwise at every line.
	var groups [][2]int // [start,end) line ranges
	gStart := startLine
	cur := 0
	flush := func(end int) {
		if end > gStart {
			groups = append(groups, [2]int{gStart, end})
		}
		gStart = end
		cur = 0
	}
	for ln := startLine; ln < endLine; ln++ {
		lb := len(lines[ln])
		if strings.TrimSpace(lines[ln]) == "" {
			// Prefer to break at the blank line if we already have content.
			if cur > 0 {
				flush(ln)
			}
			gStart = ln + 1 // drop the blank separator
			continue
		}
		if cur > 0 && cur+1+lb > budget {
			flush(ln)
		}
		if cur > 0 {
			cur++ // the '\n'
		}
		cur += lb
	}
	flush(endLine)

	out := make([]Chunk, 0, len(groups))
	for gi, g := range groups {
		text := strings.Join(lines[g[0]:g[1]], "\n")
		if strings.TrimSpace(text) == "" {
			continue
		}
		if gi > 0 && heading != "" {
			text = heading + "\n" + text
		}
		out = append(out, Chunk{Text: text, StartLine: g[0], EndLine: g[1]})
	}
	if len(out) == 0 {
		// Pathological: a single line longer than budget. Keep it whole rather
		// than lose it (the embedder wrapper's WARN backstop covers truncation).
		out = append(out, Chunk{Text: whole, StartLine: startLine, EndLine: endLine})
	}
	return out
}

// --- Paragraph splitter (moved from librariansrc/chunk.go; one shared copy) ---

// SplitParagraphs splits content into paragraph/size chunks: frontmatter is a
// separate leading chunk; the body is split on blank-line paragraph boundaries;
// pieces smaller than minChars are merged with the next; pieces larger than
// maxChars are split on single newlines. This is the transient chunk-filter
// granularity used by the librarian; it is NOT the persistent-index granularity
// (that is SplitHeadings).
func SplitParagraphs(content string, minChars, maxChars int) []Chunk {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")

	var fm *Chunk
	body := frontmatterEnd(lines)
	if body > 0 {
		fm = &Chunk{Text: strings.Join(lines[:body], "\n"), StartLine: 0, EndLine: body, IsFrontmatter: true}
	}

	var raw []Chunk
	var para []string
	paraStart := body
	for i := body; i < len(lines); i++ {
		if strings.TrimSpace(lines[i]) == "" {
			if len(para) > 0 {
				raw = append(raw, Chunk{Text: strings.Join(para, "\n"), StartLine: paraStart, EndLine: paraStart + len(para)})
				para = nil
			}
			paraStart = i + 1
		} else {
			if len(para) == 0 {
				paraStart = i
			}
			para = append(para, lines[i])
		}
	}
	if len(para) > 0 {
		raw = append(raw, Chunk{Text: strings.Join(para, "\n"), StartLine: paraStart, EndLine: paraStart + len(para)})
	}

	var sized []Chunk
	for _, c := range raw {
		if len(c.Text) > maxChars {
			sized = append(sized, splitLargeChunk(lines[c.StartLine:c.EndLine], c.StartLine, maxChars)...)
		} else {
			sized = append(sized, c)
		}
	}
	merged := mergeSmallChunks(sized, minChars)
	if fm != nil {
		merged = append([]Chunk{*fm}, merged...)
	}
	for i := range merged {
		merged[i].Ordinal = i
	}
	fillByteSpans(merged, lineStarts(lines))
	return merged
}

func splitLargeChunk(cLines []string, absStart, maxChars int) []Chunk {
	var result []Chunk
	var cur []string
	curStart := absStart
	curLen := 0
	for i, line := range cLines {
		ll := len(line)
		if curLen > 0 && curLen+1+ll > maxChars {
			result = append(result, Chunk{Text: strings.Join(cur, "\n"), StartLine: curStart, EndLine: absStart + i})
			cur = nil
			curLen = 0
			curStart = absStart + i
		}
		cur = append(cur, line)
		if curLen > 0 {
			curLen++
		}
		curLen += ll
	}
	if len(cur) > 0 {
		result = append(result, Chunk{Text: strings.Join(cur, "\n"), StartLine: curStart, EndLine: absStart + len(cLines)})
	}
	return result
}

func mergeSmallChunks(chunks []Chunk, minChars int) []Chunk {
	if len(chunks) <= 1 {
		return chunks
	}
	var result []Chunk
	for i := 0; i < len(chunks); i++ {
		c := chunks[i]
		for len(c.Text) < minChars && i+1 < len(chunks) {
			i++
			c.Text += "\n" + chunks[i].Text
			c.EndLine = chunks[i].EndLine
		}
		result = append(result, c)
	}
	return result
}
