// Package chunking splits document content into chunks for embedding. It is
// deliberately dependency-free (pure string work — no storage, git, or LLM
// imports) so the storage vector worker can index chunk vectors without a
// layering cycle: the splitter lives below the storage layer.
//
// One splitter is provided: SplitHeadings, heading-anchored chunks for the
// persistent chunk index. One chunk per Markdown ATX heading, whatever its length; a
// document of one chunk is divided at paragraphs (2026-09-06). This is the
// granularity the measurement recommended (see
// design/2026-07-25-embedding-and-semantic-search-findings.md). A second,
// paragraph/size splitter (SplitParagraphs) existed for the librarian's
// chunk filter until 2026-08; the filter's production gate had been
// unsatisfiable since the day the filter was added, so the filter and the
// paragraph splitter were removed together. How a chunk's text is divided into the
// INDEXES it is embedded as is this package's rule too (indexes.go).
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
// It is a span of the SOURCE, not of Text. The two differ for a paragraph piece of a
// one-chunk document (until RuleVersion 4, for a sub-split continuation piece), which
// gets its chunk's heading prefixed to Text so it keeps its topical anchor; the heading
// is not at that place in the file and the span does not claim it is. So the standing
// relation for a MARKDOWN chunk is that Text ENDS WITH the span's bytes, and what
// precedes them is either nothing or the heading and a newline. A chunk of the JSON or
// YAML rule (structured.go) does not have that relation: its Text is a key-path prefix
// and the retained runs, shorter than the span. What is claimed for EVERY chunk is the
// weaker and sufficient thing — the chunk can name the source offset of any offset in
// its Text (SourceOffset) — and storage.sourceWindow no longer knows how.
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
	// Closed is set when the chunk's ends are marks its AUTHOR made — a JSON member's
	// delimiters, a YAML element's return to column 0 — rather than the splitter's
	// division of a text whose sense runs across the join. An excerpt of a closed chunk
	// does not grow past its ends; a Markdown chunk is never closed, and an excerpt of it
	// may leave it in either direction. It is decided here, where the chunk is made,
	// because the splitter is the one place that knows which rule produced a chunk, and
	// it is carried with the chunk's record so that no consumer has to be told — or may
	// ask — which format the chunk came from. The fact is stated in the chunk's terms,
	// growth may not cross this chunk's ends, and not in the format's.
	// reports/progress/2026-09-06-growth-stops-at-a-structured-chunk.md §2.
	Closed bool

	// runs is the map from Text to the source for a chunk of the JSON or YAML rule: one
	// entry per retained run, recorded by the strip walk as it emitted the run
	// (split.go, SourceOffset). nil for a Markdown chunk, whose map is the prefix
	// shift and needs no table. Transient: it lives on the chunk until the windows are
	// laid out and is never stored. source is the chunk's own source bytes,
	// content[StartByte:EndByte], which the map re-walks; nil with runs.
	runs   []textRun
	source string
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
// a short heading/title is signal, not noise). Deterministic: identical content
// yields identical spans and ordinals.
//
// # A section is a chunk, whatever its length (2026-09-06, RuleVersion 4)
//
// Until RuleVersion 4 this took the configured embedder's derived input bound and
// sub-split a section that exceeded it — at blank lines, then at lines, then inside a
// line — so that no chunk exceeded a request. That made an endpoint's limit size a
// section: a fact about the endpoint deciding a statement about meaning. A chunk is not
// sized to a request any more. A section is one chunk however long it is, and a chunk
// wider than a request is EMBEDDED as several indexes of its text (Indexes), each
// within the width; the chunk stays one row. The bound left this function with its job.
// reports/progress/2026-09-05-where-the-width-starts.md §2.
//
// # One chunk means no pointer: a document of one chunk is divided at paragraphs
//
// A document whose sections yield exactly one non-frontmatter chunk is a document
// covered whole — a question that matches it is pointed at byte 0 of everything — so
// that one chunk is divided at its blank lines instead (paragraphs), and every piece
// after the first carries the chunk's heading, if it has one, as a prefix, exactly as a
// sub-split piece did. The test is the splitter's own output and not a predicate over
// the document's syntax (a heading count, a heading below the title): the splitter has
// already applied every rule it has, and the question is only whether what came out is
// a pointer. The frontmatter chunk does not count and is not divided; a document that
// is frontmatter and nothing else is not divided either. A document of two or more
// chunks keeps them, however large one of them is.
// reports/progress/2026-09-06-one-chunk-and-the-other-formats.md §1.
func SplitHeadings(content string) []Chunk {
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
		out = append(out, Chunk{
			Text: text, StartLine: startLine, EndLine: endLine,
			StartByte: starts[startLine], EndByte: starts[endLine] - 1,
			IsFrontmatter: isFM,
		})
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

	// The one-chunk test, read off the output above.
	if last := len(out) - 1; last >= 0 && !out[last].IsFrontmatter && (last == 0 || out[last-1].IsFrontmatter) {
		one := out[last]
		heading := ""
		if isATXHeading(lines[one.StartLine]) {
			heading = lines[one.StartLine]
		}
		out = append(out[:last], paragraphs(lines, starts, one.StartLine, one.EndLine, heading)...)
	}
	for i := range out {
		out[i].Ordinal = i
	}
	return out
}

// paragraphs divides one chunk [startLine,endLine) at its blank lines: a group is
// flushed at a line whose TrimSpace is empty, the blank is dropped, and a whitespace-only
// group is not emitted. Every piece after the first is prefixed with the chunk's heading
// (if any) and a newline, so each keeps its topical anchor. It is the first rung of the
// ladder subSplit used to apply under a budget, applied to the whole chunk with none.
//
// # A fenced code block is not recognised, and is divided (open.md item CA)
//
// This function does not track ``` fences: a blank line INSIDE a fenced block ends a group
// exactly as a blank line between paragraphs does, over budget or not. That is the stated
// rule — divided, not kept whole — because a fence spans an unbounded number of lines and
// this ladder's every other rung already accepts dividing a structure (a heading section,
// a sentence) to stay under a budget; a fence is not special-cased above them.
//
// # It and emit are the only places a Chunk is made
//
// So the byte span is set here rather than derived afterwards. A whole-line piece's span
// is starts[first] to starts[last+1]-1: the joined text stops one byte short of the
// following line's start, and that byte is the separator.
func paragraphs(lines []string, starts []int, startLine, endLine int, heading string) []Chunk {
	var groups [][2]int // [start,end) line ranges
	gStart := startLine
	for ln := startLine; ln < endLine; ln++ {
		if strings.TrimSpace(lines[ln]) == "" {
			if ln > gStart {
				groups = append(groups, [2]int{gStart, ln})
			}
			gStart = ln + 1 // drop the blank separator
		}
	}
	if endLine > gStart {
		groups = append(groups, [2]int{gStart, endLine})
	}
	out := make([]Chunk, 0, len(groups))
	for _, g := range groups {
		text := strings.Join(lines[g[0]:g[1]], "\n")
		if strings.TrimSpace(text) == "" {
			continue
		}
		if len(out) > 0 && heading != "" {
			text = heading + "\n" + text
		}
		out = append(out, Chunk{Text: text, StartLine: g[0], EndLine: g[1], StartByte: starts[g[0]], EndByte: starts[g[1]] - 1})
	}
	if len(out) == 0 {
		// Every group was whitespace-only, so the chunk has nothing to divide but is not
		// empty (SplitHeadings already rejected that). Keep it whole rather than lose it.
		out = append(out, Chunk{
			Text: strings.Join(lines[startLine:endLine], "\n"), StartLine: startLine, EndLine: endLine,
			StartByte: starts[startLine], EndByte: starts[endLine] - 1,
		})
	}
	return out
}
