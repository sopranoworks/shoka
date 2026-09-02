package chunking

import (
	"strings"
	"testing"
	"unicode"
)

// The byte span is what a search resolves a position against, so what it is a span OF
// has to be exactly one thing. These assert the invariant stated on Chunk over every
// branch of the splitter — not over one hand-picked document.
//
// # RESTATED 2026-09-02 (RuleVersion 3), and why the old statement stopped being right
//
// It used to be an equality:
//
//	content[StartByte:EndByte] == strings.Join(lines[StartLine:EndLine], "\n")
//
// which held while a chunk was always a whole number of lines. A line longer than the
// bound is now divided inside itself, so two chunks can share one line span and the
// equality is false for both of them — while the thing it was asserting, that the span
// is the chunk's own source bytes, is as true as it ever was. The equality was a
// PROXY for that, available only while the two units coincided.
//
// So it is asserted directly, in three parts, each strictly stronger than what the
// equality gave for the case it covered:
//
//   - the span is inside the document;
//   - the span is the chunk's source text — Text ENDS WITH it, and what precedes it is
//     either nothing or the section heading and a newline (the one decoration the
//     splitter applies);
//   - the line span CONTAINS the byte span, and equals it exactly whenever the chunk
//     begins at a line start and ends at a line end — which is every chunk that is a
//     whole number of lines, i.e. the entire set the old equality covered.

// checkSpans asserts the invariant for every chunk of one split, and returns how many it
// checked so a caller can refuse a fixture that exercised nothing.
func checkSpans(t *testing.T, what, content string, chunks []Chunk) int {
	t.Helper()
	lines := strings.Split(content, "\n")
	starts := lineStarts(lines)
	for _, c := range chunks {
		if c.StartByte < 0 || c.EndByte > len(content) || c.StartByte > c.EndByte {
			t.Fatalf("%s: chunk %d span [%d,%d) is not inside a %d-byte document",
				what, c.Ordinal, c.StartByte, c.EndByte, len(content))
		}
		src := content[c.StartByte:c.EndByte]
		if !strings.HasSuffix(c.Text, src) {
			t.Fatalf("%s: chunk %d text is not the bytes its span names\n text: %q\n span: %q",
				what, c.Ordinal, c.Text, src)
		}
		if pre := strings.TrimSuffix(c.Text, src); pre != "" && !strings.HasSuffix(pre, "\n") {
			t.Fatalf("%s: chunk %d carries %q before its span, which is not a heading prefix",
				what, c.Ordinal, pre)
		}
		lineStart, lineEnd := starts[c.StartLine], starts[c.EndLine]-1
		if c.StartByte < lineStart || c.EndByte > lineEnd {
			t.Fatalf("%s: chunk %d span [%d,%d) is not inside its line span [%d,%d) = bytes [%d,%d)",
				what, c.Ordinal, c.StartByte, c.EndByte, c.StartLine, c.EndLine, lineStart, lineEnd)
		}
		// The old equality, still asserted for every chunk it ever covered.
		if c.StartByte == lineStart && c.EndByte == lineEnd {
			if want := strings.Join(lines[c.StartLine:c.EndLine], "\n"); src != want {
				t.Fatalf("%s: chunk %d whole-line span [%d,%d) is not its lines [%d,%d)\n got: %q\nwant: %q",
					what, c.Ordinal, c.StartByte, c.EndByte, c.StartLine, c.EndLine, src, want)
			}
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
			// A shape that splits to no chunks asserted nothing about spans, so the
			// run confirmed nothing about it — and it is a finding in its own right:
			// a document that chunks to nothing is indexed as nothing and can never
			// be retrieved. checkSpans returns its count precisely so the caller can
			// refuse such a fixture; from 2026-08-14 until 2026-08-21 the caller
			// skipped instead, which also meant the bounded split below never ran.
			if n := checkSpans(t, name, content, SplitHeadings(content, 0)); n == 0 {
				t.Fatalf("SplitHeadings(%q, 0) produced no chunks: no span was checked for this shape, "+
					"and a document that splits to nothing is indexed as nothing", content)
			}
			if n := checkSpans(t, name+"/bounded", content, SplitHeadings(content, 16)); n == 0 {
				t.Fatalf("SplitHeadings(%q, 16) produced no chunks: the bounded split checked no span "+
					"for this shape", content)
			}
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
	for i, n := range covered {
		if n > 1 {
			t.Fatalf("byte %d is in %d chunks; a position would resolve to whichever was seen first", i, n)
		}
		// RESTATED 2026-09-02 (RuleVersion 3). This used to count the uncovered bytes
		// and require exactly one separator per adjacency. That count was a PROXY for
		// "nothing is lost", and it stopped being a correct one the moment two chunks
		// could be adjacent with no separator between them — an intra-line division
		// leaves no byte in between. The property it was standing for is asserted
		// directly instead, and it is the stronger statement: every byte a search can
		// hold a position on is in exactly one chunk, and what falls outside every
		// chunk is only ever whitespace — the separators, and the whitespace-only
		// sections SplitHeadings deliberately drops.
		if n == 0 && !unicode.IsSpace(rune(goldenFixture[i])) {
			t.Fatalf("byte %d (%q) falls in no chunk and is not whitespace: it is content the index lost",
				i, goldenFixture[i])
		}
	}
}
