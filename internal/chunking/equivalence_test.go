package chunking

import (
	"strings"
	"testing"
)

// TestByteContainmentPicksTheSamePartLineContainmentDid is the "what a search returns is
// unchanged" claim, made where it can be made exhaustively.
//
// The search used to find a candidate's part by converting its byte offset to a LINE (by
// opening the document and counting newlines) and taking the chunk whose LINE span
// contained it. It now takes the chunk whose BYTE span contains the offset directly. The
// two are the same selection or they are not, and this asks the question for EVERY byte
// of a document that exercises every branch of the splitter — rather than for the handful
// a fixture happens to produce.
//
// # The one difference, and why it cannot matter
//
// A chunk's byte span stops one byte short of the next line's start: the separator
// belongs to no chunk, while the LINE it terminates belongs to the chunk that ends there.
// So the two disagree on exactly the newline bytes and nowhere else — which is asserted
// below, not assumed. A position a scan produces is the offset a TERM begins at, and
// lexicalScan only ever reports a term at a letter, digit or ideograph, so no position
// the search can hold is one of those bytes.
func TestByteContainmentPicksTheSamePartLineContainmentDid(t *testing.T) {
	for name, content := range map[string]string{
		"golden fixture":   goldenFixture,
		"no heading":       "just prose across\nseveral lines\n\nand a second paragraph\n",
		"multibyte":        "# 灯台\n記録は港の実装に従う\n\n# b\nlighthouse keeper\n",
		"blank runs":       "# a\n\n\n\nbody\n\n\n# b\n\nmore\n",
		"no final newline": "# a\nbody\n\n# b\nlast line without a newline",
	} {
		t.Run(name, func(t *testing.T) {
			for _, maxBytes := range []int{0, 400, 64} {
				chunks := SplitHeadings(content, maxBytes)
				if len(chunks) == 0 {
					continue
				}
				lineOfByte := lineIndexPerByte(content)
				separators := 0
				for b := 0; b < len(content); b++ {
					byBytes := partContainingByte(chunks, b)
					byLines := partContainingLine(chunks, lineOfByte[b])
					if byBytes == byLines {
						continue
					}
					if content[b] == '\n' {
						separators++
						continue
					}
					t.Fatalf("maxBytes=%d: byte %d (%q, line %d) resolves to part %d by bytes and part %d by lines",
						maxBytes, b, content[b], lineOfByte[b], byBytes, byLines)
				}
				if separators == 0 && len(chunks) > 1 {
					t.Fatalf("maxBytes=%d: no separator byte differed, so the assertion above "+
						"never had anything to exclude and is weaker than it looks", maxBytes)
				}
			}
		})
	}
}

// partContainingByte is the resolution storage.chunkVecsForPath performs: the ordinal of
// the first chunk whose byte span contains the offset, or -1.
func partContainingByte(chunks []Chunk, at int) int {
	for _, c := range chunks {
		if at >= c.StartByte && at < c.EndByte {
			return c.Ordinal
		}
	}
	return -1
}

// partContainingLine is the resolution it performed before: the ordinal of the first
// chunk whose line span contains the line, or -1.
func partContainingLine(chunks []Chunk, line int) int {
	for _, c := range chunks {
		if line >= c.StartLine && line < c.EndLine {
			return c.Ordinal
		}
	}
	return -1
}

// lineIndexPerByte is the conversion that used to be paid per candidate, per search, by
// reading the document — computed here for every byte at once because the test needs the
// answer the removed code would have given.
func lineIndexPerByte(content string) []int {
	out := make([]int, len(content))
	line := 0
	for i := 0; i < len(content); i++ {
		out[i] = line
		if content[i] == '\n' {
			line++
		}
	}
	return out
}

// TestTheSeparatorIsTheOnlyByteInNoPart states the gap positively, so that a future
// change widening it — a span that stopped short of trailing whitespace, say — fails
// here rather than by quietly dropping candidates.
func TestTheSeparatorIsTheOnlyByteInNoPart(t *testing.T) {
	content := goldenFixture
	chunks := SplitHeadings(content, 400)
	lines := strings.Split(content, "\n")

	for _, c := range chunks {
		if c.EndByte >= len(content) {
			continue // the final chunk ends at the document's end; there is no separator
		}
		if content[c.EndByte] != '\n' {
			t.Fatalf("part %d ends at byte %d, which is %q and not a separator",
				c.Ordinal, c.EndByte, content[c.EndByte])
		}
		if got, want := content[c.StartByte:c.EndByte], strings.Join(lines[c.StartLine:c.EndLine], "\n"); got != want {
			t.Fatalf("part %d: %q != %q", c.Ordinal, got, want)
		}
	}
}
