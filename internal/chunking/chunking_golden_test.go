package chunking

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
)

// goldenFixture exercises every branch of SplitHeadings over a document of several
// sections: frontmatter, a preamble before the first heading, multiple ATX heading
// levels, a lone heading with no body, a tiny (short) section that must NOT be merged
// away, a large section that is ONE chunk whatever its length (RuleVersion 4), and a
// section whose body is one long line with no space in it — one chunk too, and the
// shape the index rule divides inside (indexes.go).
var goldenFixture = `---
title: Fixture
tags: [a, b]
---
Preamble paragraph before any heading.
Second preamble line.

# Top heading
Body of the top section.

## 7. Commit
short

### Deep
A deeper section's body line one.
Line two.

## Big
` + bigSectionBody + `

## Unbroken
` + longLineBody

// bigSectionBody is many short lines totalling far more than any small width. Until
// RuleVersion 4 it drove the sub-split; it is one chunk now, and its indexes at a small
// width are the index rule's business, pinned in indexes_test.go.
var bigSectionBody = strings.TrimRight(strings.Repeat("This is a filler line in the big section.\n", 60), "\n")

// longLineBody is ONE line longer than any small width, and it is Japanese prose
// because that is the shape the splitter could not divide at all until RuleVersion 3:
// one paragraph per line, no spaces anywhere in it. Added 2026-09-02 so the golden
// snapshot covered the intra-line division; since RuleVersion 4 a line is never divided
// into CHUNKS, and it stays so the snapshot shows that: one chunk, whole.
var longLineBody = "灯台の記録は港の実装に従うものであり、実装が変われば記録もまた変わる。" +
	"この段落は一行で書かれていて、空白文字はどこにも入っていないので、" +
	"語の区切りを空白から知ることはできない。文の終わりと読点、" +
	"そして文字種の変わり目だけが手がかりになる。" +
	"分割できないという理由で文書を拒むことも、黙って切り捨てることも、" +
	"この製品には許されていない。"

// snapshot renders the split deterministically: one line per chunk with its
// ordinal, both spans, frontmatter flag, closed flag, and a short text hash.
//
// The CLOSED column is the pin that a Markdown chunk is never closed: every line of
// both Markdown snapshots reads closed=false, and a chunk that became closed would move
// the snapshot (reports/progress/2026-09-06-growth-stops-at-a-structured-chunk.md §3.1).
//
// The BYTE span is in the snapshot, not only the line span, because it is stored and
// searched against: a change that moved a byte span while leaving the line span alone
// would otherwise pass silently and put every resolution one part out.
func snapshot(chunks []Chunk) string {
	var b strings.Builder
	for _, c := range chunks {
		h := sha256.Sum256([]byte(c.Text))
		fmt.Fprintf(&b, "#%d [%d,%d) b[%d,%d) fm=%v closed=%v %s\n",
			c.Ordinal, c.StartLine, c.EndLine, c.StartByte, c.EndByte, c.IsFrontmatter, c.Closed, hex.EncodeToString(h[:])[:12])
	}
	return b.String()
}

// goldenOneChunkFixture is the other branch: a document whose sections yield ONE chunk —
// a title and a body with no heading below it — which is divided at its paragraphs, every
// piece after the first carrying the title as its prefix. It holds the shapes the
// paragraph rule meets: a heading with a blank line under it (a paragraph that is only
// the heading), prose, a list with no blank lines between its items (one paragraph), a
// run of several blank lines, and the long Japanese line (one paragraph, whole).
var goldenOneChunkFixture = `---
title: One chunk
---
# The only heading

First paragraph of the body.
It has two lines.

- an item
- another item
  with a continuation



Third paragraph after a run of blank lines.

` + longLineBody + `
`

// wantRuleVersion is the RuleVersion the golden snapshots below correspond to.
// If a change to SplitHeadings alters a snapshot, this test fails; the developer
// MUST regenerate the snapshot AND bump BOTH chunking.RuleVersion and this
// constant. That coupling is what makes RuleVersion impossible to forget (the
// vector store keys its rebuild on RuleVersion — see design-vector-invalidation).
//
// 4 (2026-09-06) is the one bump for the whole range of commits that landed the chunking
// decisions as one rebuild: the snapshots below were regenerated in the commit that
// changed the splitter's output, under the version the range's first commit took.
const wantRuleVersion = 4

// goldenSnapshot is the expected output for goldenFixture.
//
// Chunks #0..#4 are byte for byte what RuleVersion 2 and 3 produced. #5 is the big
// section, ONE chunk of 61 lines (its trailing blank line included, as an unbounded
// section always was) where RuleVersion 3 at a width of 400 made seven; #6 is the
// long-line section, one chunk where 3 made three. There is no width in this snapshot
// any more: the splitter takes none.
const goldenSnapshot = `#0 [0,4) b[0,35) fm=true closed=false aa3663b4529c
#1 [4,7) b[36,97) fm=false closed=false 4f26ab9d7bae
#2 [7,10) b[98,137) fm=false closed=false 11953e9c95e3
#3 [10,13) b[138,157) fm=false closed=false ba2112b52a87
#4 [13,17) b[158,211) fm=false closed=false ffbcba690c21
#5 [17,79) b[212,2739) fm=false closed=false 2e8c85573816
#6 [79,81) b[2740,3250) fm=false closed=false 1a7eca837da7
`

// goldenOneChunkSnapshot is the expected output for goldenOneChunkFixture: the
// frontmatter, then the one section divided at its blank lines — the heading alone,
// the prose paragraph, the list, the third paragraph, the long line — each piece after
// the first prefixed with the heading (which the text hash reflects and the byte span
// does not claim).
const goldenOneChunkSnapshot = `#0 [0,3) b[0,24) fm=true closed=false 3533581b1186
#1 [3,4) b[25,43) fm=false closed=false 0b0ac27b850e
#2 [5,7) b[45,91) fm=false closed=false 0a2411b4345b
#3 [8,11) b[93,139) fm=false closed=false 152961a46831
#4 [14,15) b[143,186) fm=false closed=false 35b0f93b812b
#5 [16,17) b[188,686) fm=false closed=false 4c4599106c1a
`

func TestSplitHeadingsGolden(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplitHeadingsGolden")()
	if RuleVersion != wantRuleVersion {
		t.Fatalf("RuleVersion=%d but the golden snapshot corresponds to %d — update the "+
			"snapshot and wantRuleVersion together, or revert the version", RuleVersion, wantRuleVersion)
	}
	for name, tc := range map[string]struct{ fixture, want string }{
		"several sections": {goldenFixture, goldenSnapshot},
		"one chunk":        {goldenOneChunkFixture, goldenOneChunkSnapshot},
	} {
		got := snapshot(SplitHeadings(tc.fixture))
		if got != tc.want {
			t.Errorf("%s: SplitHeadings output changed — if this change is intended, regenerate "+
				"the snapshot AND bump chunking.RuleVersion + wantRuleVersion.\n--- got ---\n%s\n--- want ---\n%s", name, got, tc.want)
		}
	}
}

func TestSplitHeadingsBehavior(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplitHeadingsBehavior")()
	chunks := SplitHeadings(goldenFixture)

	// Frontmatter is chunk 0.
	if len(chunks) == 0 || !chunks[0].IsFrontmatter {
		t.Fatalf("chunk 0 must be frontmatter")
	}
	// A chunk is not sized to a request; what is sent is. Every INDEX of every chunk at a
	// width is within the width (the no-truncation guarantee, one level down since
	// RuleVersion 4: this used to assert len(c.Text) <= 400 over the chunks).
	for _, c := range chunks {
		for i, w := range Indexes(c.Text, 400) {
			if w.Len > 400 {
				t.Errorf("chunk #%d index %d exceeds the width (%d > 400)", c.Ordinal, i, w.Len)
			}
		}
	}
	// The tiny "short" section is kept, not merged away.
	foundShort := false
	for _, c := range chunks {
		if strings.Contains(c.Text, "## 7. Commit") && strings.Contains(c.Text, "short") {
			foundShort = true
		}
	}
	if !foundShort {
		t.Errorf("the small heading section must be kept as its own chunk (no min-merge)")
	}
	// Ordinals are sequential.
	for i, c := range chunks {
		if c.Ordinal != i {
			t.Errorf("ordinal %d != index %d", c.Ordinal, i)
		}
	}
	// Deterministic: same input → identical output.
	if snapshot(chunks) != snapshot(SplitHeadings(goldenFixture)) {
		t.Errorf("SplitHeadings is not deterministic")
	}
	// A section is one chunk whatever its length: the big section is exactly one chunk,
	// and so is the section whose body is one long line. (Until RuleVersion 4 the big
	// section sub-split into six at a width of 400 and this asserted that it did.)
	for _, prefix := range []string{"## Big", "## Unbroken"} {
		n := 0
		for _, c := range chunks {
			if strings.HasPrefix(c.Text, prefix) {
				n++
			}
		}
		if n != 1 {
			t.Errorf("the %q section must be one chunk, got %d", prefix, n)
		}
	}
	// A document of several chunks is NOT divided at its blank lines: the preamble is one
	// chunk of three lines, its trailing blank line included.
	if chunks[1].StartLine != 4 || chunks[1].EndLine != 7 {
		t.Errorf("the preamble spans [%d,%d), not [4,7): it was divided at a blank line although the document has sections", chunks[1].StartLine, chunks[1].EndLine)
	}
}

// TestOneChunkIsDividedAtParagraphs is the one-chunk test: a document whose sections
// yield one non-frontmatter chunk is divided at its blank lines, and every piece after
// the first carries the heading as a prefix; the frontmatter does not count and is not
// divided; a document that is frontmatter only is not divided; a document of two chunks
// keeps them however large.
func TestOneChunkIsDividedAtParagraphs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOneChunkIsDividedAtParagraphs")()
	chunks := SplitHeadings(goldenOneChunkFixture)
	if len(chunks) < 4 || !chunks[0].IsFrontmatter {
		t.Fatalf("the one-chunk fixture yielded %d chunks", len(chunks))
	}
	if chunks[1].Text != "# The only heading" {
		t.Errorf("the first paragraph is the heading alone, got %q", chunks[1].Text)
	}
	for _, c := range chunks[2:] {
		if !strings.HasPrefix(c.Text, "# The only heading\n") {
			t.Errorf("paragraph #%d does not carry the heading prefix: %q", c.Ordinal, c.Text[:min(len(c.Text), 40)])
		}
		if strings.Contains(c.Text, "\n\n") {
			t.Errorf("paragraph #%d holds a blank line", c.Ordinal)
		}
	}
	for name, tc := range map[string]struct {
		doc  string
		want int
	}{
		"no heading, three paragraphs":          {"a\n\nb\n\nc\n", 3},
		"title only, two paragraphs":            {"# T\n\nbody one\n\nbody two\n", 3},
		"frontmatter and one paragraph":         {"---\nt: x\n---\nbody\n", 2},
		"frontmatter only":                      {"---\nt: x\n---\n", 1},
		"two sections, blank lines inside both": {"# a\n\nx\n\ny\n\n# b\n\nz\n\nw\n", 2},
		"setext headings are one chunk":         {"Title\n=====\n\nbody\n\nmore\n", 3},
	} {
		if got := len(SplitHeadings(tc.doc)); got != tc.want {
			t.Errorf("%s: %d chunks, want %d", name, got, tc.want)
		}
	}
}

func TestSplitHeadingsEmpty(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSplitHeadingsEmpty")()
	if SplitHeadings("") != nil {
		t.Errorf("empty content must yield nil")
	}
	if got := SplitHeadings("   \n  \n"); len(got) != 0 {
		t.Errorf("whitespace-only content must yield no chunks, got %d", len(got))
	}
}
