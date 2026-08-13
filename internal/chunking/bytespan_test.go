package chunking

import (
	"strings"
	"testing"
)

// The byte span is what a search resolves a position against, so what it is a span OF
// has to be exactly one thing. These assert the invariant stated on Chunk:
//
//	content[StartByte:EndByte] == strings.Join(lines[StartLine:EndLine], "\n")
//
// over every branch of both splitters — not over one hand-picked document.

// checkSpans asserts the invariant for every chunk of one split, and returns how many it
// checked so a caller can refuse a fixture that exercised nothing.
func checkSpans(t *testing.T, what, content string, chunks []Chunk) int {
	t.Helper()
	lines := strings.Split(content, "\n")
	for _, c := range chunks {
		if c.StartByte < 0 || c.EndByte > len(content) || c.StartByte > c.EndByte {
			t.Fatalf("%s: chunk %d span [%d,%d) is not inside a %d-byte document",
				what, c.Ordinal, c.StartByte, c.EndByte, len(content))
		}
		want := strings.Join(lines[c.StartLine:c.EndLine], "\n")
		if got := content[c.StartByte:c.EndByte]; got != want {
			t.Fatalf("%s: chunk %d byte span [%d,%d) is not its line span [%d,%d)\n got: %q\nwant: %q",
				what, c.Ordinal, c.StartByte, c.EndByte, c.StartLine, c.EndLine, got, want)
		}
	}
	return len(chunks)
}

// TestByteSpansAreTheSourceBytes runs the invariant over the golden fixture, which is
// built to exercise every branch: frontmatter, a preamble, several heading levels, a
// lone heading, a section too short to merge and one large enough to force the
// sub-split.
//
// The sub-split is the branch that matters most here. Its continuation pieces get the
// section's heading prefixed to Text, so for those chunks len(Text) is NOT the span's
// width — and a byte span derived from the text rather than from the source lines would
// pass on every other chunk in the document and be wrong on exactly these.
func TestByteSpansAreTheSourceBytes(t *testing.T) {
	n := checkSpans(t, "SplitHeadings", goldenFixture, SplitHeadings(goldenFixture, 400))
	if n < 10 {
		t.Fatalf("only %d chunks checked; the fixture is not exercising the sub-split", n)
	}
	// Unbounded, so nothing sub-splits: the other side of the same branch.
	checkSpans(t, "SplitHeadings/unbounded", goldenFixture, SplitHeadings(goldenFixture, 0))

	// The paragraph splitter shares the type, so it shares the invariant. A chunk
	// whose span meant one thing from one splitter and another from the other would be
	// the two-meanings-one-value fault the span exists to remove.
	checkSpans(t, "SplitParagraphs", goldenFixture, SplitParagraphs(goldenFixture, 20, 400))
}

// TestByteSpansOverAwkwardDocuments covers the shapes the running sum could get wrong at
// the edges: no trailing newline, a trailing newline, CRLF (whose \r belongs to the
// line's bytes), multi-byte runes (where a byte offset and a rune offset differ), blank
// lines, and a document that is one line.
func TestByteSpansOverAwkwardDocuments(t *testing.T) {
	for name, content := range map[string]string{
		"no trailing newline": "# a\nbody\n\n# b\nmore",
		"trailing newline":    "# a\nbody\n\n# b\nmore\n",
		"blank lines only":    "\n\n\n# a\n\n\nbody\n",
		"crlf":                "# a\r\nbody\r\n\r\n# b\r\nmore\r\n",
		"multibyte":           "# 灯台\n記録は港の実装に従う\n\n# b\nlighthouse\n",
		"single line":         "just one line, no heading at all",
		"heading only":        "# a\n",
		"frontmatter only":    "---\ntitle: x\n---\n",
	} {
		t.Run(name, func(t *testing.T) {
			if n := checkSpans(t, name, content, SplitHeadings(content, 0)); n == 0 {
				t.Skip("no chunks; nothing to assert about spans")
			}
			checkSpans(t, name+"/bounded", content, SplitHeadings(content, 16))
			checkSpans(t, name+"/paragraphs", content, SplitParagraphs(content, 4, 32))
		})
	}
}

// TestEveryByteOfADocumentIsResolvable is the property the search actually depends on:
// an offset produced by scanning a document falls inside exactly one chunk's span, which
// is what makes resolution a comparison rather than a read.
//
// "Exactly one" is the whole claim — overlapping spans would make the resolution depend
// on iteration order. The gaps are asserted to be only what they are: the single
// separator byte between adjacent chunks, and the whitespace-only sections SplitHeadings
// deliberately drops.
func TestEveryByteOfADocumentIsResolvable(t *testing.T) {
	chunks := SplitHeadings(goldenFixture, 400)
	if len(chunks) < 2 {
		t.Fatal("the fixture must produce several chunks for overlap to mean anything")
	}
	covered := make([]int, len(goldenFixture))
	for _, c := range chunks {
		for i := c.StartByte; i < c.EndByte; i++ {
			covered[i]++
		}
	}
	uncovered := 0
	for i, n := range covered {
		if n > 1 {
			t.Fatalf("byte %d is in %d chunks; a position would resolve to whichever was seen first", i, n)
		}
		if n == 0 {
			uncovered++
		}
	}
	// One separator per adjacency, plus the bytes of any section that was skipped for
	// being whitespace-only. The golden fixture skips none, so the count is exact.
	if want := len(chunks) - 1; uncovered != want {
		t.Fatalf("%d bytes fall in no chunk; expected exactly %d (one separator per adjacency)", uncovered, want)
	}
}
