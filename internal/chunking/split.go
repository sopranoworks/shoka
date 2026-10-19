package chunking

import (
	"path"
	"strings"
)

// Split is the splitter's entry: it divides content by the rule its path's extension
// names, and it is the ONE place a format is recognised (2026-09-06;
// reports/progress/2026-09-06-dividing-json-and-yaml.md §2.1).
//
// A `.json` file takes the JSON rule (structured.go): its top-level members are the
// chunks, descending to their children only while a chunk's retained text exceeds the
// width. A `.yaml` or `.yml` file takes the YAML rule: its top-level elements, the same
// way. Every other name takes the Markdown rule, SplitHeadings, exactly as before. The
// extension is lower-cased and compared, and nothing else about the content is examined
// to choose: the extension is what the writer chose and what the allowlist already
// trusts; sniffing content would make the rule depend on well-formedness, which no rule
// here checks, and would let a file change rule between two saves, moving every ordinal
// after it.
//
// The width is the request width, and it is used by the JSON and YAML rules ALONE, as
// the condition for descending into a unit's children; the Markdown rule takes no
// number. A width of zero or less is no bound, so a structured file's units are its
// top-level elements whatever their size.
//
// The extension is consumed here and does not leave: a chunk carries no format, and a
// consumer of a chunk asks it what it may ask — Closed, SourceOffset — never which rule
// made it.
func Split(filePath, content string, width int) []Chunk {
	switch strings.ToLower(path.Ext(filePath)) {
	case ".json":
		return splitJSON(content, width)
	case ".yaml", ".yml":
		return splitYAML(content, width)
	}
	return SplitHeadings(content)
}

// SourceOffset maps an offset into Text to the offset, in the chunk's SOURCE and
// relative to StartByte, of the source byte that text byte was taken from
// (reports/progress/2026-09-06-the-pointer-is-the-index.md §2.1, §2.6).
//
// For a Markdown chunk the map is the prefix shift: Text is the span's bytes with, at
// most, a heading and a newline in front, so an offset past the prefix is shifted by
// it and one inside the prefix is held at 0 — byte for byte what storage.sourceWindow
// computed by subtraction until 2026-09-06.
//
// For a chunk of the JSON or YAML rule Text is the key-path prefix and the RETAINED runs
// — comments and string values, one per line, escapes decoded — and is shorter than the
// span. The map is the run table the strip walk recorded as it emitted each byte: an
// offset inside a run is answered by re-walking that run's source with the same decoder
// until the decoded count is reached, so a decoded rune maps to the first source byte of
// the sequence that produced it; an offset at a run's end maps to the end of that run's
// source; an offset on a byte the strip inserted (the newline between two runs, the
// space a trailing comment is joined with) maps to the next run's first source byte;
// and an offset inside the prefix — which is in the source nowhere — maps to 0, the
// element's start, exactly as a Markdown window inside a heading prefix does. An
// offset past the last run maps to the last run's source end. The map is monotone.
//
// Text offset 0 maps to 0 for every chunk: the first index begins where the part
// begins, which is the store's own invariant (document.NewStoredChunk requires the first
// window at 0) and what a reader is pointed at for the whole part. For a chunk with a
// prefix that is the prefix rule above; for a chunk with none — a comment run before
// anything, a prose line — the first retained byte may sit a marker past the part's
// start, and the part's start is the pointer anyway.
func (c Chunk) SourceOffset(off int) int {
	if c.runs == nil {
		prefix := len(c.Text) - (c.EndByte - c.StartByte)
		if prefix < 0 {
			prefix = 0
		}
		if off <= prefix {
			return 0
		}
		return off - prefix
	}
	if off <= 0 {
		return 0
	}
	// The last run whose text offset is at or before off.
	lo, hi := 0, len(c.runs)
	for lo < hi {
		mid := (lo + hi) / 2
		if c.runs[mid].textOff <= off {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	if lo == 0 {
		return 0 // inside the prefix, or before the first run
	}
	r := c.runs[lo-1]
	if off >= r.textOff+r.textLen {
		if off == r.textOff+r.textLen || lo == len(c.runs) {
			return r.srcOff + r.srcLen
		}
		return c.runs[lo].srcOff // an inserted byte between two runs: the next run's start
	}
	return r.srcOff + r.kind.sourceAt(c.source[r.srcOff:r.srcOff+r.srcLen], off-r.textOff)
}

// textRun is one retained run of a stripped chunk: where it is in Text, where it came
// from in the source (relative to the chunk's StartByte), and how the source was
// decoded to make it. The table is transient — it lives on the chunk until the windows
// are laid out and is not stored — and it is produced by the same walk that produced
// Text, so there is no second implementation of the stripping to disagree with the first.
type textRun struct {
	textOff, textLen int
	srcOff, srcLen   int
	kind             runKind
}

// runKind is how a run's source bytes were decoded into its text bytes. Every kind is
// one function (decode) that emits pieces of (source span → text), used once to make
// the text and again to map an offset back — so the map cannot disagree with the text.
type runKind uint8

const (
	runIdentity   runKind = iota // the bytes as they are: a comment, a plain scalar, a block line
	runJSONString                // a JSON string's content: \n, \", \uXXXX and the rest decoded
	runYAMLDouble                // a YAML double-quoted scalar's content
	runYAMLSingle                // a YAML single-quoted scalar's content: '' is one quote
)

// decode walks src and emits its text in pieces, each with the source span it came from.
// A piece is a stretch of plain bytes, or one escape sequence with the bytes it decodes
// to; the identity kind is one piece.
func (k runKind) decode(src string, emit func(srcStart, srcLen int, text string)) {
	switch k {
	case runJSONString:
		decodeJSONString(src, emit)
	case runYAMLDouble:
		decodeYAMLDouble(src, emit)
	case runYAMLSingle:
		decodeYAMLSingle(src, emit)
	default:
		emit(0, len(src), src)
	}
}

// text is the decoded text of src under this kind.
func (k runKind) text(src string) string {
	if k == runIdentity {
		return src
	}
	var b strings.Builder
	k.decode(src, func(_, _ int, t string) { b.WriteString(t) })
	return b.String()
}

// sourceAt is the source offset, within src, of the text byte at index want: the first
// source byte of the piece that produced it, and len(src) for want at or past the end.
func (k runKind) sourceAt(src string, want int) int {
	if k == runIdentity {
		if want > len(src) {
			return len(src)
		}
		return want
	}
	at, seen := len(src), 0
	k.decode(src, func(srcStart, _ int, t string) {
		if at == len(src) && seen <= want && want < seen+len(t) {
			at = srcStart
		}
		seen += len(t)
	})
	return at
}

// stripped is a chunk of the JSON or YAML rule being assembled: the prefix, then runs one
// per line, with the source offset of every retained byte recorded as it is emitted.
type stripped struct {
	src    string // the unit's source from its first byte on; every run offset is into it
	text   strings.Builder
	runs   []textRun
	onLine bool // whether the current text line already holds a run
}

// newStripped starts a chunk's text with its key-path prefix and a newline, or with
// nothing when the unit has no key path (a comment run before anything). src is the
// content from the unit's first byte on.
func newStripped(prefix, src string) *stripped {
	s := &stripped{src: src}
	if prefix != "" {
		s.text.WriteString(prefix)
		s.onLine = true // the first run begins a new line after the prefix
	}
	return s
}

// run emits one retained run: srcOff and srcLen name its source bytes (relative to the
// chunk's start), kind says how they decode. joined puts it on the current text line
// after a space (a trailing comment joining the line it sits on; a folded block line);
// otherwise it begins a new line.
func (s *stripped) run(srcOff, srcLen int, kind runKind, joined bool) {
	if srcLen <= 0 || srcOff < 0 || srcOff+srcLen > len(s.src) {
		return
	}
	src := s.src
	if s.onLine {
		if joined {
			s.text.WriteByte(' ')
		} else {
			s.text.WriteByte('\n')
		}
	}
	t := kind.text(src[srcOff : srcOff+srcLen])
	s.runs = append(s.runs, textRun{textOff: s.text.Len(), textLen: len(t), srcOff: srcOff, srcLen: srcLen, kind: kind})
	s.text.WriteString(t)
	s.onLine = true
}

// retained is how many text bytes the runs hold, prefix excluded.
func (s *stripped) retained() int {
	n := 0
	for _, r := range s.runs {
		n += r.textLen
	}
	return n
}

// finish makes the chunk: the assembled text, its span and its map; closed, since the
// unit's ends are the author's own marks.
func (s *stripped) finish(source string, startLine, endLine, startByte, endByte int) Chunk {
	runs := s.runs
	if runs == nil {
		runs = []textRun{} // non-nil: this chunk's map is the run table, empty or not
	}
	return Chunk{
		Text: s.text.String(), StartLine: startLine, EndLine: endLine,
		StartByte: startByte, EndByte: endByte, Closed: true,
		runs: runs, source: source[startByte:endByte],
	}
}

// lineOf is the index of the line byte offset off falls on, from the line starts.
func lineOf(starts []int, off int) int {
	lo, hi := 0, len(starts)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if starts[mid] <= off {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}
