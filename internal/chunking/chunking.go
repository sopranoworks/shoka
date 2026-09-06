// Package chunking splits document content into chunks for embedding. It is
// deliberately dependency-free (pure string work — no storage, git, or LLM
// imports) so the storage vector worker can index chunk vectors without a
// layering cycle: the splitter lives below the storage layer.
//
// One splitter is provided: SplitHeadings, heading-anchored chunks for the
// persistent chunk index. One chunk per Markdown ATX heading; this is the
// granularity the measurement recommended (see
// design/2026-07-25-embedding-and-semantic-search-findings.md). A second,
// paragraph/size splitter (SplitParagraphs) existed for the librarian's
// chunk filter until 2026-08; the filter's production gate had been
// unsatisfiable since the day the filter was added, so the filter and the
// paragraph splitter were removed together.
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
// It covers the INDEX rule too (indexes.go): how a chunk's text is divided into the
// indexes it is embedded as is a rule of this package, a stored vector is a function of
// it, and it is invalidated by the same integer.
//
// 2 adds the byte span (StartByte/EndByte) to every emitted chunk.
//
// 3 divides INSIDE a line. Until 3, a single source line longer than the bound was
// emitted whole and the documented no-truncation guarantee was false for it — see
// linesplit.go. Output changes only for a section holding such a line; every other
// document splits byte for byte as it did at 2. The bump is required anyway, because
// the chunks that DO change are keyed by ordinal and every ordinal after one of them
// shifts. What it costs an operator is nothing beyond what is already being paid: the
// derived bound is itself a BuildCondition (storage.BuildConditions.MaxBytes), and the
// bound moved on every endpoint that states or reveals a limit, so the same open
// already invalidates the same indexes.
//
// 4 (2026-09-06) is the chunking decisions landing as ONE rebuild
// (reports/2026-09-06-the-chunking-decisions-land.md): an index is cut at a sentence
// instead of at a stride (indexes.go), a section is a chunk whatever its length and a
// document of one chunk is divided at paragraphs, and JSON and YAML divide at their own
// structure. The bump is taken in the first of those commits so that the whole range is
// one rebuild under one integer; between the commits of that range the version does not
// move again, and a store built at an intermediate commit is not a supported state.
const RuleVersion = 4

// Chunk is one unit of content to embed. StartLine is the 0-based inclusive line
// of the chunk's first source line; EndLine is exclusive. Ordinal is the chunk's
// 0-based position in document order — the stable key component in the store.
//
// # The byte span, and what it is a span OF
//
// StartByte is the offset in the ORIGINAL content at which the chunk's source text
// begins and EndByte is exclusive: content[StartByte:EndByte] IS the chunk's source
// text, on every branch.
//
// It is a span of the SOURCE, not of Text. The two differ for a sub-split continuation
// piece, which gets its section's heading prefixed to Text so it keeps its topical
// anchor; the heading is not at that place in the file and the span does not claim it
// is. So the standing relation is that Text ENDS WITH the span's bytes, and what
// precedes them is either nothing or the section heading and a newline.
//
// CORRECTED 2026-09-02 (RuleVersion 3). This comment used to state the invariant as
//
//	content[StartByte:EndByte] == strings.Join(lines[StartLine:EndLine], "\n")
//
// which was true while a chunk was always a whole number of lines. It stopped being
// true when a line longer than the bound began to be divided (linesplit.go): two
// chunks can now share one line span, and only the byte span tells them apart. The
// line span's meaning is unchanged and is now a CONTAINMENT rather than an equality —
// StartLine is the line StartByte falls on and EndLine is one past the line EndByte-1
// falls on — so a chunk that is a whole number of lines still satisfies the old
// equality, and TestByteSpansAreTheSourceBytes asserts both halves.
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
// It reconstructs what strings.Split removed. The splitter splits on "\n" and
// joins on "\n", so a line's offset is the running sum of the preceding lines'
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
// maxBytes is sub-split (paragraph, then newline, then WITHIN a line) so no chunk
// ever exceeds maxBytes — the no-truncation guarantee; maxBytes is the CONFIGURED
// embedder's derived input bound, never a hardcoded constant. maxBytes <= 0 means
// "no bound" (sections are never sub-split). Deterministic: identical content
// yields identical spans and ordinals.
func SplitHeadings(content string, maxBytes int) []Chunk {
	if content == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	starts := lineStarts(lines)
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
		for _, seg := range subSplit(lines, starts, startLine, endLine, heading, maxBytes) {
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
	return out
}

// subSplit returns the chunks for one section [startLine,endLine). If the section
// fits within maxBytes (or maxBytes<=0) it is a single chunk. Otherwise it is
// split on blank-line paragraph boundaries, then any still-oversize paragraph on
// single newlines, and finally — for a line that is longer than the budget on its
// own — WITHIN the line (linesplit.go). Every piece after the first is prefixed
// with the section heading (if any) so each sub-chunk keeps its topical anchor.
//
// # It is the only place a Chunk is made
//
// So the byte span is set here rather than derived afterwards. Until RuleVersion 3 a
// separate pass (fillByteSpans) computed every span from the line span at the end of
// SplitHeadings, which was one rule for every emit path — but that rule only exists
// while a chunk is a whole number of lines, and an intra-line piece has a byte span
// its line span cannot express. Setting it here keeps the one-rule property for the
// reason the pass had it: this function is the sole producer, so there is no path
// that can emit a chunk and forget its bytes.
//
// A whole-line piece's span is starts[first] to starts[last+1]-1: the joined text
// stops one byte short of the following line's start, and that byte is the separator.
func subSplit(lines []string, starts []int, startLine, endLine int, heading string, maxBytes int) []Chunk {
	whole := strings.Join(lines[startLine:endLine], "\n")
	if maxBytes <= 0 || len(whole) <= maxBytes {
		return []Chunk{{
			Text: whole, StartLine: startLine, EndLine: endLine,
			StartByte: starts[startLine], EndByte: starts[endLine] - 1,
		}}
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

	// A group exceeds the budget only by being ONE line: a line joins a group only
	// when the group is empty or the line fits in what is left, so a group of two or
	// more lines is within budget by construction. That line is divided inside itself;
	// every other group is emitted exactly as it was at RuleVersion 2.
	out := make([]Chunk, 0, len(groups))
	add := func(text string, sl, el, sb, eb int) {
		if strings.TrimSpace(text) == "" {
			return
		}
		if len(out) > 0 && heading != "" {
			text = heading + "\n" + text
		}
		out = append(out, Chunk{Text: text, StartLine: sl, EndLine: el, StartByte: sb, EndByte: eb})
	}
	for _, g := range groups {
		if g[1]-g[0] == 1 && len(lines[g[0]]) > budget {
			ln := g[0]
			base, prev := starts[ln], 0
			for _, cut := range lineCuts(lines[ln], budget) {
				add(lines[ln][prev:cut], ln, ln+1, base+prev, base+cut)
				prev = cut
			}
			continue
		}
		add(strings.Join(lines[g[0]:g[1]], "\n"), g[0], g[1], starts[g[0]], starts[g[1]]-1)
	}
	if len(out) == 0 {
		// Every group was whitespace-only, so the section has nothing to embed but is
		// not empty (SplitHeadings already rejected that). Keep it whole rather than
		// lose it; it is within the bound or the section would have had a non-blank
		// line to divide.
		out = append(out, Chunk{
			Text: whole, StartLine: startLine, EndLine: endLine,
			StartByte: starts[startLine], EndByte: starts[endLine] - 1,
		})
	}
	return out
}
