package chunking

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// goldenFixture exercises every branch of SplitHeadings: frontmatter, a preamble
// before the first heading, multiple ATX heading levels, a lone heading with no
// body, a tiny (short) section that must NOT be merged away, and an oversize
// section that must sub-split without truncation.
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

// bigSectionBody is many short lines totalling > any small maxBytes, so the golden
// test drives the sub-split (which breaks between lines).
var bigSectionBody = strings.TrimRight(strings.Repeat("This is a filler line in the big section.\n", 60), "\n")

// longLineBody is ONE line longer than the golden maxBytes, and it is Japanese prose
// because that is the shape the splitter could not divide at all until RuleVersion 3:
// one paragraph per line, no spaces anywhere in it. Added 2026-09-02 so the golden
// snapshot covers the intra-line division; without it the snapshot is a snapshot of
// every branch but the newest one.
var longLineBody = "灯台の記録は港の実装に従うものであり、実装が変われば記録もまた変わる。" +
	"この段落は一行で書かれていて、空白文字はどこにも入っていないので、" +
	"語の区切りを空白から知ることはできない。文の終わりと読点、" +
	"そして文字種の変わり目だけが手がかりになる。" +
	"分割できないという理由で文書を拒むことも、黙って切り捨てることも、" +
	"この製品には許されていない。"

// snapshot renders the split deterministically: one line per chunk with its
// ordinal, both spans, frontmatter flag, and a short text hash.
//
// The BYTE span is in the snapshot, not only the line span, because it is stored and
// searched against: a change that moved a byte span while leaving the line span alone
// would otherwise pass silently and put every resolution one part out.
func snapshot(chunks []Chunk) string {
	var b strings.Builder
	for _, c := range chunks {
		h := sha256.Sum256([]byte(c.Text))
		fmt.Fprintf(&b, "#%d [%d,%d) b[%d,%d) fm=%v %s\n",
			c.Ordinal, c.StartLine, c.EndLine, c.StartByte, c.EndByte, c.IsFrontmatter, hex.EncodeToString(h[:])[:12])
	}
	return b.String()
}

// wantRuleVersion is the RuleVersion the golden snapshot below corresponds to.
// If a change to SplitHeadings alters the snapshot, this test fails; the developer
// MUST regenerate goldenSnapshot AND bump BOTH chunking.RuleVersion and this
// constant. That coupling is what makes RuleVersion impossible to forget (the
// vector store keys its rebuild on RuleVersion — see design-vector-invalidation).
const wantRuleVersion = 4

// goldenSnapshot is the expected output for goldenFixture at maxBytes=400.
//
// Chunks #0..#11 are byte for byte what RuleVersion 2 produced, which is the claim the
// bump's cost rests on: the intra-line division changes output ONLY for a section holding
// a line longer than the budget. #12..#14 are that section — the heading line, and the
// Japanese paragraph divided into two pieces that share the line span [80,81) and are
// adjacent in bytes (b[..,3109) then b[3109,..)), with nothing between them.
const goldenSnapshot = `#0 [0,4) b[0,35) fm=true aa3663b4529c
#1 [4,7) b[36,97) fm=false 4f26ab9d7bae
#2 [7,10) b[98,137) fm=false 11953e9c95e3
#3 [10,13) b[138,157) fm=false ba2112b52a87
#4 [13,17) b[158,211) fm=false ffbcba690c21
#5 [17,27) b[212,596) fm=false 49e6d36746ce
#6 [27,36) b[597,974) fm=false 49e6d36746ce
#7 [36,45) b[975,1352) fm=false 49e6d36746ce
#8 [45,54) b[1353,1730) fm=false 49e6d36746ce
#9 [54,63) b[1731,2108) fm=false 49e6d36746ce
#10 [63,72) b[2109,2486) fm=false 49e6d36746ce
#11 [72,78) b[2487,2738) fm=false 811454b5efc9
#12 [79,80) b[2740,2751) fm=false d0b6d1e4e6f3
#13 [80,81) b[2752,3109) fm=false fca6c23189d3
#14 [80,81) b[3109,3250) fm=false 1ea240150749
`

func TestSplitHeadingsGolden(t *testing.T) {
	if RuleVersion != wantRuleVersion {
		t.Fatalf("RuleVersion=%d but the golden snapshot corresponds to %d — update the "+
			"snapshot and wantRuleVersion together, or revert the version", RuleVersion, wantRuleVersion)
	}
	got := snapshot(SplitHeadings(goldenFixture, 400))
	if got != goldenSnapshot {
		t.Errorf("SplitHeadings output changed — if this change is intended, regenerate "+
			"goldenSnapshot AND bump chunking.RuleVersion + wantRuleVersion.\n--- got ---\n%s\n--- want ---\n%s", got, goldenSnapshot)
	}
}

func TestSplitHeadingsBehavior(t *testing.T) {
	chunks := SplitHeadings(goldenFixture, 400)

	// Frontmatter is chunk 0.
	if len(chunks) == 0 || !chunks[0].IsFrontmatter {
		t.Fatalf("chunk 0 must be frontmatter")
	}
	// No chunk exceeds maxBytes (the no-truncation guarantee).
	for _, c := range chunks {
		if len(c.Text) > 400 {
			t.Errorf("chunk #%d exceeds maxBytes (%d > 400)", c.Ordinal, len(c.Text))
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
	if snapshot(chunks) != snapshot(SplitHeadings(goldenFixture, 400)) {
		t.Errorf("SplitHeadings is not deterministic")
	}
	// maxBytes<=0 means no sub-split: the big section is exactly one chunk.
	unbounded := SplitHeadings(goldenFixture, 0)
	bigCount := 0
	for _, c := range unbounded {
		if strings.HasPrefix(c.Text, "## Big") {
			bigCount++
		}
	}
	if bigCount != 1 {
		t.Errorf("with maxBytes=0 the big section must be one chunk, got %d", bigCount)
	}
	// With the bound, the big section sub-splits into more than one chunk.
	bigBounded := 0
	for _, c := range chunks {
		if strings.HasPrefix(c.Text, "## Big") {
			bigBounded++
		}
	}
	if bigBounded < 2 {
		t.Errorf("with maxBytes=400 the big section must sub-split, got %d chunks", bigBounded)
	}
}

func TestSplitHeadingsEmpty(t *testing.T) {
	if SplitHeadings("", 100) != nil {
		t.Errorf("empty content must yield nil")
	}
	if got := SplitHeadings("   \n  \n", 100); len(got) != 0 {
		t.Errorf("whitespace-only content must yield no chunks, got %d", len(got))
	}
}
