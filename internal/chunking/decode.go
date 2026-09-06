package chunking

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

// The decoders behind runKind (split.go). Each walks one run's source and emits pieces
// of (source span → text); the same walk makes the text and answers the map, so the two
// cannot disagree. A malformed escape — a lone backslash at the end, a \u with too few
// hex digits — is emitted as the bytes it is: nothing here validates, and nothing is
// dropped.

// decodeJSONString decodes the content of a JSON string (between its quotes).
func decodeJSONString(src string, emit func(srcStart, srcLen int, text string)) {
	i := 0
	for i < len(src) {
		if src[i] != '\\' {
			j := i + 1
			for j < len(src) && src[j] != '\\' {
				j++
			}
			emit(i, j-i, src[i:j])
			i = j
			continue
		}
		if i+1 >= len(src) {
			emit(i, 1, src[i:])
			return
		}
		switch src[i+1] {
		case '"', '\\', '/':
			emit(i, 2, src[i+1:i+2])
			i += 2
		case 'b':
			emit(i, 2, "\b")
			i += 2
		case 'f':
			emit(i, 2, "\f")
			i += 2
		case 'n':
			emit(i, 2, "\n")
			i += 2
		case 'r':
			emit(i, 2, "\r")
			i += 2
		case 't':
			emit(i, 2, "\t")
			i += 2
		case 'u':
			r, n := decodeU16Escape(src, i)
			if n == 0 {
				emit(i, 2, src[i:i+2])
				i += 2
				continue
			}
			emit(i, n, string(r))
			i += n
		default:
			emit(i, 2, src[i:i+2])
			i += 2
		}
	}
}

// decodeU16Escape reads \uXXXX at src[i:], joining a surrogate pair written as two
// escapes into one rune, and returns the rune and how many source bytes it spans, or
// (0, 0) when the digits are not there.
func decodeU16Escape(src string, i int) (rune, int) {
	if i+6 > len(src) {
		return 0, 0
	}
	v, err := strconv.ParseUint(src[i+2:i+6], 16, 32)
	if err != nil {
		return 0, 0
	}
	r := rune(v)
	if isSurrogate(r) && i+12 <= len(src) && src[i+6] == '\\' && src[i+7] == 'u' {
		if w, err := strconv.ParseUint(src[i+8:i+12], 16, 32); err == nil {
			if pair := surrogatePair(r, rune(w)); pair != utf8.RuneError {
				return pair, 12
			}
		}
	}
	if isSurrogate(r) {
		r = utf8.RuneError
	}
	return r, 6
}

func isSurrogate(r rune) bool { return 0xD800 <= r && r < 0xE000 }

func surrogatePair(r1, r2 rune) rune {
	if 0xD800 <= r1 && r1 < 0xDC00 && 0xDC00 <= r2 && r2 < 0xE000 {
		return (r1-0xD800)<<10 | (r2 - 0xDC00) + 0x10000
	}
	return utf8.RuneError
}

// yamlDoubleSimple is the one-character escapes of a YAML double-quoted scalar.
var yamlDoubleSimple = map[byte]string{
	'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n", 'v': "\v",
	'f': "\f", 'r': "\r", 'e': "\x1b", ' ': " ", '"': "\"", '/': "/", '\\': "\\",
	'N': "", '_': " ", 'L': " ", 'P': " ",
}

// decodeYAMLDouble decodes the content of a YAML double-quoted scalar: the C-style
// escapes YAML defines, \xXX, \uXXXX, \UXXXXXXXX, and an escaped line break.
func decodeYAMLDouble(src string, emit func(srcStart, srcLen int, text string)) {
	i := 0
	for i < len(src) {
		if src[i] != '\\' {
			j := i + 1
			for j < len(src) && src[j] != '\\' {
				j++
			}
			emit(i, j-i, src[i:j])
			i = j
			continue
		}
		if i+1 >= len(src) {
			emit(i, 1, src[i:])
			return
		}
		if t, ok := yamlDoubleSimple[src[i+1]]; ok {
			emit(i, 2, t)
			i += 2
			continue
		}
		digits := 0
		switch src[i+1] {
		case 'x':
			digits = 2
		case 'u':
			digits = 4
		case 'U':
			digits = 8
		}
		if digits > 0 && i+2+digits <= len(src) {
			if v, err := strconv.ParseUint(src[i+2:i+2+digits], 16, 32); err == nil {
				emit(i, 2+digits, string(rune(v)))
				i += 2 + digits
				continue
			}
		}
		if src[i+1] == '\n' {
			// An escaped line break: the break and the next line's indentation fold away.
			j := i + 2
			for j < len(src) && (src[j] == ' ' || src[j] == '\t') {
				j++
			}
			emit(i, j-i, "")
			i = j
			continue
		}
		emit(i, 2, src[i:i+2])
		i += 2
	}
}

// decodeYAMLSingle decodes the content of a YAML single-quoted scalar, whose one escape
// is ” for a quote.
func decodeYAMLSingle(src string, emit func(srcStart, srcLen int, text string)) {
	i := 0
	for i < len(src) {
		j := strings.Index(src[i:], "''")
		if j < 0 {
			emit(i, len(src)-i, src[i:])
			return
		}
		if j > 0 {
			emit(i, j, src[i:i+j])
		}
		emit(i+j, 2, "'")
		i += j + 2
	}
}
