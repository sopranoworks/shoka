package chunking

import (
	"strconv"
	"strings"
)

// Dividing JSON and YAML at their own structure (2026-09-06;
// reports/progress/2026-09-06-dividing-json-and-yaml.md, the decision stated as rules,
// and reports/progress/2026-09-06-the-pointer-is-the-index.md for the map).
//
// # Read the structure the format carries on its face, divide at it, and embed only
// # the text a search can mean
//
// A YAML element — a column-0 mapping entry or sequence item, with the comment and blank
// lines immediately above it — is a chunk; a JSON member or element of the root is a
// chunk. Where a chunk's retained text exceeds the width its CHILDREN become the chunks,
// each with its key path extended by one segment, and the descent stops at a unit with
// no children: a scalar, or a comment run. There is no depth number; the width drives
// it and nothing else. What a chunk embeds is its comments and its string values, one
// per line, behind ONE prefix: the unit's key path from the root (`server.tls.cert`,
// `documents[7]`), which is what a key is for — it places. Keys inside the unit,
// numbers, booleans, nulls and punctuation are not embedded; the phrase channel reads
// the file's own bytes and keeps them findable.
//
// # Validity is not checked
//
// The YAML rule reads column-0 starts and the comment marker; the JSON rule reads
// delimiters and string state, byte by byte. No other property of the file is examined.
// A file that is not well-formed is divided as far as those read, which is always to
// the end of the file, and every element is indexed: nothing is rejected, nothing
// errors, nothing falls back to "unparseable". A unit whose walk recognised no
// structure at all retains its bytes as text, so a mislabelled prose file is embedded
// as prose, not as nothing.
//
// # Every chunk here is CLOSED
//
// Its ends are the author's own machine-readable marks — a return to column 0, a
// depth-1 comma — so an excerpt of it does not grow past them (Chunk.Closed).

// ---------------------------------------------------------------- YAML

// yamlLine is one source line as the YAML rule reads it: how far it is indented and
// what kind of line it is at that indent. Nothing beyond the indent, the first
// character and the shape of a `key:` is examined.
type yamlLine struct {
	indent int
	kind   yamlKind
}

type yamlKind uint8

const (
	yBlank   yamlKind = iota
	yComment          // first non-space character is '#'
	yMarker           // `---` or `...` at column 0
	yItem             // `- ` or a bare `-`
	yEntry            // `key: value` or `key:`
	yOther            // anything else: a continuation, a stray token
)

func classifyYAML(lines []string) []yamlLine {
	out := make([]yamlLine, len(lines))
	for i, l := range lines {
		// A tab is not YAML indentation, but a tab-indented line is indented for the
		// division's purposes: it continues whatever is open.
		t := strings.TrimLeft(l, " \t")
		indent := len(l) - len(t)
		c := yamlLine{indent: indent}
		switch {
		case strings.TrimSpace(t) == "":
			c.kind = yBlank
		case t[0] == '#':
			c.kind = yComment
		case indent == 0 && (t == "---" || strings.HasPrefix(t, "--- ") || t == "..." || strings.HasPrefix(t, "... ")):
			c.kind = yMarker
		case t == "-" || strings.HasPrefix(t, "- "):
			c.kind = yItem
		case yamlKeyEnd(t) >= 0:
			c.kind = yEntry
		default:
			c.kind = yOther
		}
		out[i] = c
	}
	return out
}

// yamlKeyEnd is the index of the ':' that ends a mapping key in content, or -1 when the
// content is not a `key: value` line. A key is a quoted string followed by ':', or the
// text up to the first ':' that is followed by a space or the end of the line.
func yamlKeyEnd(content string) int {
	if content == "" {
		return -1
	}
	if q := content[0]; q == '"' || q == '\'' {
		end := yamlQuoteEnd(content, 0)
		if end < 0 {
			return -1
		}
		rest := strings.TrimLeft(content[end+1:], " ")
		if rest != "" && rest[0] == ':' && (len(rest) == 1 || rest[1] == ' ' || rest[1] == '\t') {
			return end + 1 + (len(content[end+1:]) - len(rest))
		}
		return -1
	}
	for i := 0; i < len(content); i++ {
		switch content[i] {
		case ':':
			if i+1 == len(content) || content[i+1] == ' ' || content[i+1] == '\t' {
				return i
			}
		case '#':
			if i > 0 && (content[i-1] == ' ' || content[i-1] == '\t') {
				return -1
			}
		}
	}
	return -1
}

// yamlQuoteEnd is the index of the quote closing the scalar opened at content[at], or -1
// when the line ends first. A single-quoted scalar's ” is one escaped quote.
func yamlQuoteEnd(content string, at int) int {
	q := content[at]
	for i := at + 1; i < len(content); i++ {
		switch {
		case q == '"' && content[i] == '\\':
			i++
		case content[i] == q:
			if q == '\'' && i+1 < len(content) && content[i+1] == '\'' {
				i++
				continue
			}
			return i
		}
	}
	return -1
}

// yamlElem is one element of a block: the line its head comments begin on, the line it
// starts on (-1 for a trailing comment run that precedes nothing), and one past its
// last line.
type yamlElem struct {
	headLo, start, end int
}

// yamlElements divides lines[lo:hi) at the elements of the block whose entries sit at
// column `level`: an entry, item or other line at that indent opens an element that runs
// through every following line that is deeper, blank, or a comment deeper than the
// level, and through an "other" line at the level; the comment and blank lines
// immediately above an element belong to it; a comment run after the last element is
// an element of its own.
func yamlElements(lines []string, kinds []yamlLine, lo, hi, level int) []yamlElem {
	var out []yamlElem
	pending := lo
	i := lo
	for i < hi {
		k := kinds[i]
		if k.kind == yBlank || k.kind == yComment || k.kind == yMarker {
			i++
			continue
		}
		if k.indent < level {
			break
		}
		start := i
		j := i + 1
		for j < hi {
			m := kinds[j]
			if m.kind == yBlank || (m.indent > level && m.kind != yMarker) || (m.kind == yOther && m.indent == level) {
				j++
				continue
			}
			break
		}
		end := j
		for end > start+1 && kinds[end-1].kind == yBlank {
			end--
		}
		// A comment run deeper than the level at the body's end belongs to the body;
		// a comment at the level belongs to the next element and was not consumed.
		out = append(out, yamlElem{headLo: yamlHeadStart(kinds, pending, start), start: start, end: end})
		pending = end
		i = j
	}
	if run := yamlHeadStart(kinds, pending, hi); run < hi && yamlHasComment(kinds, run, hi) {
		end := hi
		for end > run && kinds[end-1].kind != yComment {
			end--
		}
		out = append(out, yamlElem{headLo: run, start: -1, end: end})
	}
	return out
}

// yamlHeadStart is the first non-blank, non-marker line in [lo,hi) — where an element's
// head comments begin — or hi.
func yamlHeadStart(kinds []yamlLine, lo, hi int) int {
	for lo < hi && (kinds[lo].kind == yBlank || kinds[lo].kind == yMarker) {
		lo++
	}
	return lo
}

func yamlHasComment(kinds []yamlLine, lo, hi int) bool {
	for i := lo; i < hi; i++ {
		if kinds[i].kind == yComment {
			return true
		}
	}
	return false
}

// yamlDocuments divides the file at its document markers: each document is a line
// range, and the markers belong to none.
func yamlDocuments(kinds []yamlLine) [][2]int {
	var docs [][2]int
	lo := 0
	open := false
	for i, k := range kinds {
		if k.kind != yMarker {
			open = true
			continue
		}
		if open {
			docs = append(docs, [2]int{lo, i})
		}
		lo, open = i+1, false
	}
	if open {
		docs = append(docs, [2]int{lo, len(kinds)})
	}
	return docs
}

// splitYAML is the YAML rule.
func splitYAML(content string, width int) []Chunk {
	if strings.TrimSpace(content) == "" {
		return nil
	}
	lines := strings.Split(content, "\n")
	starts := lineStarts(lines)
	kinds := classifyYAML(lines)
	w := &yamlWalk{content: content, lines: lines, starts: starts, kinds: kinds, width: width}
	docs := yamlDocuments(kinds)
	for d, rng := range docs {
		prefix := ""
		if len(docs) > 1 {
			prefix = "[" + strconv.Itoa(d) + "]"
		}
		w.block(rng[0], rng[1], 0, prefix)
	}
	for i := range w.out {
		w.out[i].Ordinal = i
	}
	return w.out
}

type yamlWalk struct {
	content string
	lines   []string
	starts  []int
	kinds   []yamlLine
	width   int
	out     []Chunk
}

// block emits the elements of lines[lo:hi) at column level, under the key path prefix.
func (w *yamlWalk) block(lo, hi, level int, prefix string) {
	item := 0
	for _, e := range yamlElements(w.lines, w.kinds, lo, hi, level) {
		if e.start < 0 {
			// A comment run that precedes nothing: an element of its own, under the
			// block's own path.
			w.emit(e.headLo, e.end, w.withPrefix(prefix, e.headLo, e.end, level, false))
			continue
		}
		seg, isItem := w.segment(e.start, level)
		if isItem {
			seg = "[" + strconv.Itoa(item) + "]"
			item++
		}
		keyPath := joinPath(prefix, seg, isItem)
		leaf := w.withPrefix(keyPath, e.headLo, e.end, level, false)
		childLevel, ok := w.childLevel(e, level)
		if w.width > 0 && ok && leaf.text.Len() > w.width {
			// The unit descends: its own comment run — the comments above it that
			// belong to no child — is a unit of its own, and its children are units.
			if own := w.withPrefix(keyPath, e.headLo, e.start+1, level, true); len(own.runs) > 0 {
				w.emit(e.headLo, e.start+1, own)
			}
			w.descend(e, level, childLevel, keyPath)
			continue
		}
		w.emit(e.headLo, e.end, leaf)
	}
}

// withPrefix is runs with the key path in front: the walk emits into a stripped that
// already holds the prefix, so the run offsets in Text account for it.
func (w *yamlWalk) withPrefix(prefix string, lo, hi, level int, ownOnly bool) *stripped {
	return w.runsInto(newStripped(prefix, w.content[w.starts[lo]:]), lo, hi, level, ownOnly)
}

// descend emits an element's children. An item whose own line carries an entry
// (`- key: value`) has that entry as its first child: the line is read again with its
// dash and space as indentation, which keeps every byte offset where it was.
func (w *yamlWalk) descend(e yamlElem, level, childLevel int, keyPath string) {
	if w.kinds[e.start].kind == yItem {
		l := w.lines[e.start]
		saved, savedKind := l, w.kinds[e.start]
		dash := savedKind.indent
		w.lines[e.start] = l[:dash] + " " + l[dash+1:]
		w.kinds[e.start] = classifyYAML([]string{w.lines[e.start]})[0]
		if w.kinds[e.start].kind == yBlank {
			w.block(e.start+1, e.end, childLevel, keyPath)
		} else {
			w.block(e.start, e.end, childLevel, keyPath)
		}
		w.lines[e.start], w.kinds[e.start] = saved, savedKind
		return
	}
	w.block(e.start+1, e.end, childLevel, keyPath)
}

// childLevel is the indent of an element's children, and whether it has any: an entry
// with no inline value, or an item whose body is deeper than its dash, over a body that
// holds an entry, item or other line deeper than the level. A block scalar's lines are
// not children.
func (w *yamlWalk) childLevel(e yamlElem, level int) (int, bool) {
	l := w.lines[e.start]
	content := l[w.kinds[e.start].indent:]
	inline := content
	if w.kinds[e.start].kind == yItem {
		inline = strings.TrimLeft(content[1:], " ")
		if ke := yamlKeyEnd(inline); ke >= 0 {
			// `- key: value`: the item is a mapping whose first entry is inline; its
			// children sit at the inline entry's column.
			v := strings.TrimSpace(inline[ke+1:])
			if v != "" && !yamlBlockHeader(v) {
				// `- key: scalar` alone, unless deeper lines follow.
				if !w.deeper(e, level) {
					return 0, false
				}
			}
			return w.kinds[e.start].indent + (len(content) - len(inline)), true
		}
		if inline == "" || yamlBlockHeader(inline) {
			if yamlBlockHeader(inline) {
				return 0, false
			}
			return w.firstDeeperIndent(e, level)
		}
		if w.deeper(e, level) {
			return w.firstDeeperIndent(e, level)
		}
		return 0, false
	}
	if ke := yamlKeyEnd(inline); ke >= 0 {
		v := strings.TrimSpace(inline[ke+1:])
		if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if v != "" || yamlBlockHeader(v) {
			return 0, false
		}
		return w.firstDeeperIndent(e, level)
	}
	return 0, false
}

func (w *yamlWalk) deeper(e yamlElem, level int) bool {
	for i := e.start + 1; i < e.end; i++ {
		k := w.kinds[i]
		if k.kind != yBlank && k.kind != yComment && k.indent > level {
			return true
		}
	}
	return false
}

func (w *yamlWalk) firstDeeperIndent(e yamlElem, level int) (int, bool) {
	for i := e.start + 1; i < e.end; i++ {
		k := w.kinds[i]
		if k.kind != yBlank && k.kind != yComment && k.indent > level {
			return k.indent, true
		}
	}
	return 0, false
}

// yamlBlockHeader reports whether a value opens a block scalar: `|` or `>`, with optional
// chomping and indentation indicators.
func yamlBlockHeader(v string) bool {
	if v == "" {
		return false
	}
	if v[0] != '|' && v[0] != '>' {
		return false
	}
	rest := strings.TrimRight(v[1:], " ")
	for _, c := range rest {
		if c != '-' && c != '+' && (c < '0' || c > '9') {
			return c == '#' // a trailing comment on the header
		}
	}
	return true
}

// segment is the key-path segment an element's start line contributes: the key of an
// entry (quotes removed), or "" with isItem for a sequence item. An "other" line
// contributes no segment.
func (w *yamlWalk) segment(start, level int) (string, bool) {
	k := w.kinds[start]
	content := strings.TrimLeft(w.lines[start][k.indent:], " ")
	if k.kind == yItem {
		return "", true
	}
	if k.kind != yEntry {
		return "", false
	}
	ke := yamlKeyEnd(content)
	key := strings.TrimSpace(content[:ke])
	if len(key) >= 2 && (key[0] == '"' || key[0] == '\'') && key[len(key)-1] == key[0] {
		kind := runYAMLDouble
		if key[0] == '\'' {
			kind = runYAMLSingle
		}
		key = kind.text(key[1 : len(key)-1])
	}
	return key, false
}

func joinPath(prefix, seg string, isItem bool) string {
	switch {
	case isItem:
		return prefix + seg
	case prefix == "":
		return seg
	case seg == "":
		return prefix
	}
	return prefix + "." + seg
}

// emit makes one chunk of lines [lo,hi) with the runs already walked.
func (w *yamlWalk) emit(lo, hi int, s *stripped) {
	if lo >= hi {
		return
	}
	startByte, endByte := w.starts[lo], w.starts[hi]-1
	if endByte > len(w.content) {
		endByte = len(w.content)
	}
	if endByte <= startByte {
		return
	}
	w.out = append(w.out, s.finish(w.content, lo, hi, startByte, endByte))
}

// runs walks lines [lo,hi) of one unit and returns its retained text with the map:
// comments, and string values, one per line. ownOnly restricts the walk to the head
// comments and the start line's own comment — what a descending unit keeps for itself.
func (w *yamlWalk) runsInto(s *stripped, lo, hi, level int, ownOnly bool) *stripped {
	base := w.starts[lo]
	blockIndent, blockParent, blockFolded, inBlock := 0, 0, false, false
	for i := lo; i < hi; i++ {
		l := w.lines[i]
		k := w.kinds[i]
		off := w.starts[i] - base
		if inBlock {
			if k.kind == yBlank {
				continue
			}
			if blockIndent == 0 && k.indent > blockParent {
				blockIndent = k.indent
			}
			if blockIndent > 0 && k.indent >= blockIndent {
				s.run(off+blockIndent, len(l)-blockIndent, runIdentity, blockFolded && s.onLine)
				continue
			}
			inBlock = false
		}
		switch k.kind {
		case yBlank, yMarker:
			continue
		case yComment:
			text := strings.TrimLeft(l[k.indent+1:], " \t")
			s.run(off+len(l)-len(text), len(text), runIdentity, false)
			continue
		}
		if ownOnly && i > lo && i != hi-1 {
			continue
		}
		content := l[k.indent:]
		col := k.indent
		if k.kind == yItem {
			rest := strings.TrimLeft(content[1:], " ")
			col += len(content) - len(rest)
			content = rest
		}
		if ke := yamlKeyEnd(content); ke >= 0 {
			col += ke + 1
			content = content[ke+1:]
		} else if k.kind == yEntry {
			continue
		}
		// content is now a value: a scalar, a flow collection, a block header, or a
		// continuation; col is its column in the line.
		trimmed := strings.TrimLeft(content, " \t")
		col += len(content) - len(trimmed)
		value, comment := yamlSplitComment(trimmed)
		if ownOnly {
			value = ""
		}
		if yamlBlockHeader(value) {
			inBlock, blockFolded, blockIndent, blockParent = true, value[0] == '>', 0, k.indent
			value = ""
		}
		w.value(s, off, col, value, false)
		if comment >= 0 {
			text := strings.TrimLeft(trimmed[comment+1:], " \t")
			s.run(off+col+len(trimmed)-len(text), len(text), runIdentity, s.onLine && w.lineStarted(s, off))
		}
	}
	return s
}

// lineStarted reports whether the last run came from this source line, so a trailing
// comment joins its value with a space rather than a newline.
func (w *yamlWalk) lineStarted(s *stripped, off int) bool {
	if len(s.runs) == 0 {
		return false
	}
	return s.runs[len(s.runs)-1].srcOff >= off
}

// yamlSplitComment finds a trailing comment in a value: a '#' after whitespace, outside
// a quoted scalar. It returns the value without it and the '#' index, or -1.
func yamlSplitComment(v string) (string, int) {
	if v == "" {
		return v, -1
	}
	i := 0
	if v[0] == '"' || v[0] == '\'' {
		if end := yamlQuoteEnd(v, 0); end >= 0 {
			i = end + 1
		} else {
			return v, -1
		}
	}
	for ; i < len(v); i++ {
		if v[i] == '#' && (i == 0 || v[i-1] == ' ' || v[i-1] == '\t') {
			return strings.TrimRight(v[:i], " \t"), i
		}
	}
	return strings.TrimRight(v, " \t"), -1
}

// value emits the runs of one value at column col of the line at off: a quoted scalar
// decoded, a flow collection's strings and items, a plain scalar unless it is a number,
// boolean or null. joined puts the first run on the current text line.
func (w *yamlWalk) value(s *stripped, off, col int, v string, joined bool) {
	if v == "" {
		return
	}
	base := off + col
	switch v[0] {
	case '"', '\'':
		kind := runYAMLDouble
		if v[0] == '\'' {
			kind = runYAMLSingle
		}
		end := yamlQuoteEnd(v, 0)
		if end < 0 {
			end = len(v) // an unterminated quote: the rest of the line is the scalar
		}
		s.run(base+1, end-1, kind, joined)
		return
	case '[', '{':
		w.flow(s, base, v, joined)
		return
	case '&', '!':
		// An anchor or a tag: the token is not text; what follows it is the value.
		if sp := strings.IndexAny(v, " \t"); sp >= 0 {
			rest := strings.TrimLeft(v[sp:], " \t")
			w.value(s, off, col+len(v)-len(rest), rest, joined)
		}
		return
	case '*':
		return // an alias names another value; it is not text
	}
	if yamlScalarLiteral(v) {
		return
	}
	s.run(base, len(v), runIdentity, joined)
}

// flow emits the runs of a flow collection on one line: each item's string, or its
// value's string for a `key: value` pair, quoted ones decoded.
func (w *yamlWalk) flow(s *stripped, base int, v string, joined bool) {
	depth := 0
	itemStart := 1
	for i := 0; i <= len(v); i++ {
		if i < len(v) {
			switch v[i] {
			case '"', '\'':
				if end := yamlQuoteEnd(v, i); end > i {
					i = end
				}
				continue
			case '[', '{':
				depth++
				if depth == 1 {
					itemStart = i + 1
				}
				continue
			case ']', '}':
				depth--
				if depth > 0 {
					continue
				}
			case ',':
				if depth != 1 {
					continue
				}
			default:
				continue
			}
		} else if depth > 0 {
			// An unterminated collection: the last item runs to the line's end.
		} else {
			break
		}
		item := v[itemStart:i]
		lead := len(item) - len(strings.TrimLeft(item, " \t"))
		item = strings.TrimSpace(item)
		col := itemStart + lead
		if ke := yamlKeyEnd(item); ke >= 0 {
			rest := item[ke+1:]
			col += ke + 1 + (len(rest) - len(strings.TrimLeft(rest, " \t")))
			item = strings.TrimSpace(rest)
		}
		if item != "" && item[0] != '[' && item[0] != '{' {
			w.value(s, base, col, item, joined && !s.onLine)
		}
		itemStart = i + 1
		if i >= len(v) {
			break
		}
	}
}

// yamlScalarLiteral reports whether a plain scalar is a number, boolean or null — the
// values the rule does not embed.
func yamlScalarLiteral(v string) bool {
	switch strings.ToLower(v) {
	case "true", "false", "yes", "no", "on", "off", "null", "~", ".inf", "-.inf", "+.inf", ".nan":
		return true
	}
	if _, err := strconv.ParseFloat(strings.ReplaceAll(v, "_", ""), 64); err == nil {
		return true
	}
	if _, err := strconv.ParseInt(strings.ReplaceAll(v, "_", ""), 0, 64); err == nil {
		return true
	}
	return false
}

// ---------------------------------------------------------------- JSON

// jsonMember is one member of an object or element of an array: its source span, its
// key (for an object member), where its value begins, and whether the value is a
// container.
type jsonMember struct {
	start, end int
	key        string
	hasKey     bool
	valueStart int
	container  bool
}

// jsonMembers walks the container opening at b[lo] ('{' or '[') and returns its members
// in order, each ending at the next depth-1 comma, at the container's close, or at hi
// when the file ends first. It reads delimiters and string state and nothing else.
func jsonMembers(b string, lo, hi int) []jsonMember {
	isObj := b[lo] == '{'
	var out []jsonMember
	depth := 1
	inStr, esc := false, false
	var cur *jsonMember
	flush := func(end int) {
		if cur == nil {
			return
		}
		for end > cur.start && isJSONSpace(b[end-1]) {
			end--
		}
		cur.end = end
		out = append(out, *cur)
		cur = nil
	}
	for i := lo + 1; i < hi; i++ {
		c := b[i]
		if inStr {
			switch {
			case esc:
				esc = false
			case c == '\\':
				esc = true
			case c == '"':
				inStr = false
			}
			continue
		}
		if isJSONSpace(c) {
			continue
		}
		if cur == nil && depth == 1 && c != ',' && c != '}' && c != ']' {
			cur = &jsonMember{start: i, valueStart: i}
			if isObj && c == '"' {
				end := jsonStringEnd(b, i)
				cur.key, cur.hasKey = runJSONString.text(b[i+1:end]), true
				j := end + 1
				for j < hi && isJSONSpace(b[j]) {
					j++
				}
				if j < hi && b[j] == ':' {
					j++
					for j < hi && isJSONSpace(b[j]) {
						j++
					}
				}
				cur.valueStart = j
				if j < hi {
					cur.container = b[j] == '{' || b[j] == '['
				}
				i = end
				if end >= hi {
					break
				}
				continue
			}
			cur.container = c == '{' || c == '['
		}
		switch c {
		case '"':
			inStr = true
		case '{', '[':
			depth++
		case '}', ']':
			depth--
			if depth == 0 {
				flush(i)
				return out
			}
		case ',':
			if depth == 1 {
				flush(i)
			}
		}
	}
	flush(hi)
	return out
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\r' || c == '\t' }

// jsonStringEnd is the index of the quote closing the string opened at b[at], or len(b)
// when the file ends inside it.
func jsonStringEnd(b string, at int) int {
	for i := at + 1; i < len(b); i++ {
		switch b[i] {
		case '\\':
			i++
		case '"':
			return i
		}
	}
	return len(b)
}

// jsonStringRuns emits every string VALUE in b[lo:hi) as a run: a string that is an
// object's key is not text and is skipped. Offsets are relative to base.
func jsonStringRuns(s *stripped, b string, base, lo, hi int) {
	var stack []byte
	expectKey := false
	for i := lo; i < hi; i++ {
		c := b[i]
		switch {
		case isJSONSpace(c):
		case c == '"':
			end := jsonStringEnd(b, i)
			if end > hi {
				end = hi
			}
			if !expectKey {
				s.run(i+1-base, end-i-1, runJSONString, false)
			}
			i = end
		case c == '{':
			stack = append(stack, c)
			expectKey = true
		case c == '[':
			stack = append(stack, c)
			expectKey = false
		case c == '}' || c == ']':
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
			expectKey = false
		case c == ':':
			expectKey = false
		case c == ',':
			expectKey = len(stack) > 0 && stack[len(stack)-1] == '{'
		}
	}
}

// splitJSON is the JSON rule.
func splitJSON(content string, width int) []Chunk {
	root := -1
	for i := 0; i < len(content); i++ {
		if !isJSONSpace(content[i]) {
			root = i
			break
		}
	}
	if root < 0 {
		return nil
	}
	lines := strings.Split(content, "\n")
	starts := lineStarts(lines)
	w := &jsonWalk{content: content, starts: starts, width: width}
	if content[root] == '{' || content[root] == '[' {
		w.members(root, len(content), "")
	} else {
		// No root delimiter: the whole file is one unit. A string is its decoded text;
		// anything else — a number, a word, prose — is retained as it is, since the walk
		// recognised no structure to strip.
		end := len(content)
		for end > root && isJSONSpace(content[end-1]) {
			end--
		}
		s := newStripped("", content[root:])
		if content[root] == '"' {
			e := jsonStringEnd(content, root)
			if e > end {
				e = end
			}
			s.run(1, e-root-1, runJSONString, false)
		} else {
			s.run(0, end-root, runIdentity, false)
		}
		w.emit(root, end, s)
	}
	for i := range w.out {
		w.out[i].Ordinal = i
	}
	return w.out
}

type jsonWalk struct {
	content string
	starts  []int
	width   int
	out     []Chunk
}

// members emits the members of the container at lo as chunks under prefix, descending
// into a member whose retained text exceeds the width.
func (w *jsonWalk) members(lo, hi int, prefix string) {
	for i, m := range jsonMembers(w.content, lo, hi) {
		seg := "[" + strconv.Itoa(i) + "]"
		keyPath := joinPath(prefix, seg, true)
		if m.hasKey {
			keyPath = joinPath(prefix, m.key, false)
		}
		s := newStripped(keyPath, w.content[m.start:])
		jsonStringRuns(s, w.content, m.start, m.valueStart, m.end)
		if w.width > 0 && m.container && s.text.Len() > w.width && m.valueStart < m.end {
			w.members(m.valueStart, m.end, keyPath)
			continue
		}
		w.emit(m.start, m.end, s)
	}
}

func (w *jsonWalk) emit(startByte, endByte int, s *stripped) {
	if endByte <= startByte {
		return
	}
	startLine := lineOf(w.starts, startByte)
	endLine := lineOf(w.starts, endByte-1) + 1
	w.out = append(w.out, s.finish(w.content, startLine, endLine, startByte, endByte))
}
