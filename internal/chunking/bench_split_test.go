package chunking

import (
	"fmt"
	"strings"
	"testing"
)

// The write path's share of the byte span, isolated.
//
// Storing a byte span costs whatever SplitHeadings costs to produce one, and the claim
// being tested is that it is free: the offsets are a running sum over lines the splitter
// already walks. "Expected to be free" is a claim; this is the measurement.
//
// Written to compile and run UNCHANGED at every column — SplitHeadings' signature is the
// same at all of them, and the fixture uses nothing else.

// benchSplitDoc is a document of the shape the corpus actually holds: frontmatter,
// several heading sections, and enough lines that a running sum over them is visible if
// it costs anything.
func benchSplitDoc() string {
	var b strings.Builder
	b.WriteString("---\ntitle: A Document\ntags: [alpha, beta]\n---\n\n")
	b.WriteString("A preamble paragraph before any heading, of a realistic length.\n\n")
	for sec := 0; sec < 12; sec++ {
		fmt.Fprintf(&b, "## Section %d\n\n", sec)
		for line := 0; line < 14; line++ {
			fmt.Fprintf(&b, "Line %d of section %d, carrying a realistic quantity of prose text.\n", line, sec)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// BenchmarkSplitHeadings is the whole splitter, which is what the write path runs.
func BenchmarkSplitHeadings(b *testing.B) {
	doc := benchSplitDoc()
	b.ReportAllocs()
	b.SetBytes(int64(len(doc)))
	for b.Loop() {
		if len(SplitHeadings(doc)) == 0 {
			b.Fatal("no chunks")
		}
	}
}

// BenchmarkSplitHeadingsParagraphs drives the paragraph branch (was
// BenchmarkSplitHeadingsSubSplit, which drove the sub-split until RuleVersion 4): a
// document of one section, broken at its blank lines — the branch with the most chunks
// per document and therefore the most spans to fill.
func BenchmarkSplitHeadingsParagraphs(b *testing.B) {
	var sb strings.Builder
	sb.WriteString("# One heading\n\n")
	for line := 0; line < 170; line++ {
		fmt.Fprintf(&sb, "Paragraph %d, carrying a realistic quantity of prose text.\n\n", line)
	}
	doc := sb.String()
	b.ReportAllocs()
	b.SetBytes(int64(len(doc)))
	for b.Loop() {
		if len(SplitHeadings(doc)) < 100 {
			b.Fatal("not divided at paragraphs")
		}
	}
}

// BenchmarkIndexes is the index rule over a section wider than a request: the sentence
// walk, the packing and the overlap.
func BenchmarkIndexes(b *testing.B) {
	text := strings.Repeat("The keeper writes the record. The harbour follows it. ", 200)
	b.ReportAllocs()
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		if len(Indexes(text, 2048)) < 2 {
			b.Fatal("one index")
		}
	}
}
