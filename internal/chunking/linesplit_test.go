package chunking

import (
	"encoding/base64"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// The width is a width.
//
// The guarantee that what is sent to the embedder never exceeds its width was false for
// one input until RuleVersion 3: a source line longer than the bound. Until RuleVersion 4
// the guarantee was the SPLITTER's (no chunk exceeds maxBytes) and these asserted it over
// chunks; a chunk is not sized to a request any more, and the guarantee is the INDEX rule's
// (indexes.go): no index of a chunk exceeds the width. These assert that over the shapes a
// line can actually have, and over the operator's own material as ONE point among them
// rather than as the reference. RESTATED 2026-09-06; every pin below names what it asserted.

// oneLine wraps a single long line as a document with a heading, which is the shape the
// splitter meets: a section whose body is one paragraph.
func oneLine(heading, line string) string {
	return "# " + heading + "\n\n" + line + "\n"
}

// The lines a document actually holds that no whitespace rule can divide. Each is a
// PROPERTY of some kind of text rather than an example taken from one corpus: prose in a
// language that writes no spaces, a machine-generated identifier run, an encoded blob, a
// table row, and a line with no boundary of any kind in it at all.
var indivisibleLines = map[string]string{
	"japanese paragraph": strings.Repeat(
		"灯台の記録は港の実装に従うものであり、実装が変われば記録もまた変わる。"+
			"この段落には空白文字がひとつも入っていないため、語の区切りを空白から知ることはできない。", 8),
	"url run": strings.Repeat(
		"https://example.invalid/a/very/long/path/segment?query=value&other=thing#fragment ", 12),
	"base64 blob": base64.StdEncoding.EncodeToString([]byte(strings.Repeat("shoka", 900))),
	"markdown table row": "| " + strings.Repeat("a cell of ordinary width | ", 90) +
		" |",
	"no boundary at all": strings.Repeat("x", 4000),
	"one long sentence":  strings.Repeat("word", 1200),
	"mixed scripts":      strings.Repeat("実装ImplementationじっそうImplementierung実装", 60),
}

// covered reports whether the indexes cover [0,n) with no gap, in order.
func covered(ws []IndexSpan, n int) bool {
	if len(ws) == 0 || ws[0].Off != 0 || ws[len(ws)-1].End() != n {
		return false
	}
	for i := 1; i < len(ws); i++ {
		if ws[i].Off > ws[i-1].End() {
			return false
		}
	}
	return true
}

// TestALineLongerThanTheWidthIsDividedIntoIndexes (was TestALineLongerThanTheBoundIsDivided)
// is the item: a single line the splitter could not place used to be emitted whole, at
// every bound, and the endpoint was handed a text larger than the size it had just been
// asked to accept. The line is one CHUNK now, whole, and it is its INDEXES that are
// within the width; what is asserted is the same guarantee one level down.
func TestALineLongerThanTheWidthIsDividedIntoIndexes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestALineLongerThanTheWidthIsDividedIntoIndexes")()
	for name, line := range indivisibleLines {
		t.Run(name, func(t *testing.T) {
			doc := oneLine(name, line)
			chunks := SplitHeadings(doc)
			if len(chunks) == 0 {
				t.Fatal("the document produced no chunks at all")
			}
			// The line's chunk: the one whose span is line 2. It is whole, with its
			// heading prefix in front; a line is never divided into chunks.
			var lineChunk *Chunk
			for i := range chunks {
				if chunks[i].StartLine == 2 && chunks[i].EndLine == 3 {
					if lineChunk != nil {
						t.Fatal("the line is divided into chunks; it must be one chunk")
					}
					lineChunk = &chunks[i]
				}
			}
			if lineChunk == nil || doc[lineChunk.StartByte:lineChunk.EndByte] != line {
				t.Fatal("no chunk is the line, whole")
			}
			for _, width := range []int{64, 400, 1382, 5529} {
				ws := Indexes(lineChunk.Text, width)
				for i, w := range ws {
					piece := lineChunk.Text[w.Off:w.End()]
					if w.Len > width && utf8.RuneCountInString(piece) > 1 {
						t.Fatalf("width %d: index %d is %d bytes — the width is not a width", width, i, w.Len)
					}
					if !utf8.ValidString(piece) {
						t.Fatalf("width %d: index %d is not valid UTF-8: a rune was cut in half", width, i)
					}
				}
				if len(lineChunk.Text) > width && len(ws) < 2 {
					t.Fatalf("width %d: a %d-byte text produced %d indexes — it was not divided", width, len(lineChunk.Text), len(ws))
				}
				// Nothing of the line is lost: the indexes, in order, cover the text
				// with no gap (they may overlap by a sentence, which is the rule).
				if !covered(ws, len(lineChunk.Text)) {
					t.Fatalf("width %d: the %d indexes do not cover the text", width, len(ws))
				}
			}
		})
	}
}

// TestADocumentOfOneLineAndNoWhitespaceStillIndexes (was …StillChunks) is the shape with
// nothing at all to break on: no heading, no blank line, no space, one line. It is one
// chunk, and the index rule must still produce indexes under the width rather than
// refusing the document or sending it whole.
func TestADocumentOfOneLineAndNoWhitespaceStillIndexes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestADocumentOfOneLineAndNoWhitespaceStillIndexes")()
	for name, doc := range map[string]string{
		"ascii":    strings.Repeat("x", 3000),
		"japanese": strings.Repeat("灯", 1000),
		"base64":   base64.StdEncoding.EncodeToString([]byte(strings.Repeat("q", 2000))),
	} {
		t.Run(name, func(t *testing.T) {
			chunks := SplitHeadings(doc)
			if len(chunks) != 1 {
				t.Fatalf("%d chunks — a document of one line is one chunk", len(chunks))
			}
			for _, width := range []int{64, 400, 1382} {
				ws := Indexes(chunks[0].Text, width)
				if len(ws) < 2 {
					t.Fatalf("width %d: %d indexes — a %d-byte line was not divided", width, len(ws), len(doc))
				}
				for i, w := range ws {
					if w.Len > width {
						t.Fatalf("width %d: index %d is %d bytes", width, i, w.Len)
					}
					if !utf8.ValidString(doc[w.Off:w.End()]) {
						t.Fatalf("width %d: index %d is not valid UTF-8", width, i)
					}
				}
				if !covered(ws, len(doc)) {
					t.Fatalf("width %d: the indexes do not cover the document", width)
				}
			}
		})
	}
}

// TestTheDivisionLandsOnABoundaryRatherThanAnOffset is what makes the piece an index rather
// than a fragment. If this fails the rule still honours the width, so the endpoint is
// still happy — and every vector is of half a word. The rank ladder is the whole argument
// in linesplit.go, and without this pin it is a comment. It asserted lineCuts' cuts until
// RuleVersion 4; it asserts the index rule's ends now — a sentence end where the line has
// them (the packing), the ladder's best rank where it has none.
func TestTheDivisionLandsOnABoundaryRatherThanAnOffset(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDivisionLandsOnABoundaryRatherThanAnOffset")()
	cases := map[string]struct {
		line string
		want func(prev, next rune) bool
	}{
		"english prose divides at a word gap": {
			line: strings.Repeat("the keeper writes the record and the harbour follows it ", 40),
			want: func(prev, next rune) bool { return prev == ' ' },
		},
		"japanese prose divides at its own punctuation": {
			line: strings.Repeat("記録は港の実装に従う。実装が変われば記録も変わる。", 40),
			want: func(prev, next rune) bool { return prev == '。' },
		},
		"japanese without punctuation divides where the script changes": {
			line: strings.Repeat("実装ぎじゅつ記録かんり港湾せつび", 60),
			want: func(prev, next rune) bool { return scriptChanges(prev, next) },
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ws := Indexes(tc.line, 400)
			if len(ws) < 3 {
				t.Fatalf("only %d pieces: the fixture is not exercising repeated division", len(ws))
			}
			for _, w := range ws[:len(ws)-1] {
				at := w.End()
				prev, _ := utf8.DecodeLastRuneInString(tc.line[:at])
				next, _ := utf8.DecodeRuneInString(tc.line[at:])
				if !tc.want(prev, next) {
					t.Fatalf("the division at byte %d is between %q and %q, which is not the "+
						"boundary this kind of line offers", at, prev, next)
				}
			}
		})
	}
}

// TestBoundaryRankOrdersEveryRung is direct coverage of `boundaryRank`'s five rungs plus
// its zero (open.md item BZ). Real material this product indexes reaches almost none of
// them — measured on `test_data`'s 1,004 Markdown documents, every cut lands at rank 1 or
// off the ladder entirely, and ranks 2 through 5 (the clause end, the word gap, the
// structural rung, the script-transition rung) are never exercised. That is recorded as a
// coverage fact in `manifest/closed.md`'s BZ entry, not as a defect: `boundaryRank`'s own
// doc comment states what each rung is for, independent of whether this operator's
// material ever reaches it. What was NOT true until this test is that the rungs are
// "tested as such" (BZ's own second closing option) rather than merely documented — this
// asks each one directly, by the pair of runes its own doc comment names, so a change to
// the ranking is caught here rather than only by a document nobody has that reaches rung 4.
func TestBoundaryRankOrdersEveryRung(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBoundaryRankOrdersEveryRung")()
	cases := []struct {
		name       string
		prev, next rune
		want       int
	}{
		{"sentence end", '。', 'X', 1},
		{"clause end", '、', 'X', 2},
		{"word gap", ' ', 'X', 3},
		{"structural", ')', 'X', 4},
		{"script change (han to hiragana is excluded, so kanji to katakana)", '記', 'カ', 5},
		{"nothing to recommend the boundary", 'a', 'b', 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := boundaryRank(tc.prev, tc.next); got != tc.want {
				t.Errorf("boundaryRank(%q, %q) = %d, want %d", tc.prev, tc.next, got, tc.want)
			}
		})
	}
}

// TestAnIndivisibleRuneIsNeverCut states the one thing the width does NOT survive, so it is
// a recorded property rather than a surprise: when the width leaves less room than a single
// rune needs, that rune is emitted whole and the index is wider than the width by less than
// one rune. Nothing below a rune boundary exists to cut at, and cutting one produces bytes
// that are not text.
func TestAnIndivisibleRuneIsNeverCut(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAnIndivisibleRuneIsNeverCut")()
	line := strings.Repeat("灯", 40) // 3 bytes per rune
	for _, budget := range []int{1, 2, 3, 4} {
		cuts := sentenceCuts(line, budget)
		prev := 0
		for _, at := range cuts {
			piece := line[prev:at]
			if !utf8.ValidString(piece) {
				t.Fatalf("budget %d: piece %q is not valid UTF-8", budget, piece)
			}
			if n := utf8.RuneCountInString(piece); n != 1 {
				t.Fatalf("budget %d: piece has %d runes; below one rune per piece there is "+
					"nothing left to divide", budget, n)
			}
			prev = at
		}
		if prev != len(line) {
			t.Fatalf("budget %d: the pieces do not cover the line", budget)
		}
	}
}

// TestNoIndexExceedsTheWidthOverGeneratedShapes (was TestNoChunkExceedsTheBoundOver…) is
// the guarantee over documents built from the shapes a line can have, at the widths an
// endpoint can state — the property asserted where it is a property of TEXT rather than of
// one operator's Markdown. Over every chunk of every document, no index exceeds the width
// (a single rune wider than it excepted).
func TestNoIndexExceedsTheWidthOverGeneratedShapes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoIndexExceedsTheWidthOverGeneratedShapes")()
	var docs []string
	for name, line := range indivisibleLines {
		docs = append(docs, oneLine(name, line))
		// The same line inside a document that also has ordinary sections, so the
		// line is a section's body rather than a one-chunk document's paragraph.
		docs = append(docs, goldenFixture+"\n\n## "+name+"\n\n"+line+"\n")
	}
	docs = append(docs, goldenFixture, goldenOneChunkFixture)
	for _, width := range []int{64, 400, 1382, 5529, 8191} {
		for i, doc := range docs {
			for _, c := range SplitHeadings(doc) {
				for j, w := range Indexes(c.Text, width) {
					if w.Len > width && utf8.RuneCountInString(c.Text[w.Off:w.End()]) > 1 {
						t.Fatalf("doc %d at width %d: chunk %d index %d is %d bytes", i, width, c.Ordinal, j, w.Len)
					}
				}
			}
		}
	}
}

// TestNoIndexExceedsTheWidthOverTheOperatorsProjects (was TestNoChunkExceedsTheBoundOver…)
// is the §2 measurement turned into an assertion: over `test_data`'s projects, at two
// widths an endpoint can state, no index of any chunk exceeds it — and some chunk carries
// several, so the run asserted something about the branch it exists for.
//
// The files are COPIED and read from the copy. `test_data` is the deployment's own working
// data, it is not in git, and a test that reads it in place is one edit away from writing
// to it.
//
// It is one point among the generated shapes above, not the reference. When the tree is not
// on the machine this reports what it did not check rather than passing quietly.
func TestNoIndexExceedsTheWidthOverTheOperatorsProjects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNoIndexExceedsTheWidthOverTheOperatorsProjects")()
	src := filepath.Join("..", "..", "test_data", "data")
	if _, err := os.Stat(src); err != nil {
		t.Skipf("NOT CHECKED: %s is absent, so the guarantee is asserted over the generated "+
			"shapes only and over none of the operator's own documents (%v)", src, err)
	}
	dst := t.TempDir()
	copied := copyMarkdown(t, src, dst)
	if copied == 0 {
		t.Skipf("NOT CHECKED: %s holds no markdown, so nothing of the operator's was read", src)
	}
	for _, width := range []int{1382, 5529} {
		checked, several := 0, 0
		_ = filepath.Walk(dst, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			body, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil
			}
			for _, c := range SplitHeadings(string(body)) {
				checked++
				ws := Indexes(c.Text, width)
				if len(ws) > 1 {
					several++
				}
				for j, w := range ws {
					if w.Len > width && utf8.RuneCountInString(c.Text[w.Off:w.End()]) > 1 {
						t.Fatalf("width %d: %s chunk %d index %d is %d bytes",
							width, strings.TrimPrefix(path, dst), c.Ordinal, j, w.Len)
					}
				}
			}
			return nil
		})
		if checked == 0 {
			t.Fatalf("width %d: no chunk was checked", width)
		}
		if several == 0 {
			t.Fatalf("width %d: not one chunk carried several indexes over %d files, so this run "+
				"asserted nothing about the branch it exists for", width, copied)
		}
		t.Logf("width %d: %d chunks over %d files, %d carrying several indexes, none over the width",
			width, checked, copied, several)
	}
}

// copyMarkdown copies every .md under src into dst, flattened by a counter so the walk
// costs no directory tree, and returns how many it copied.
func copyMarkdown(t *testing.T, src, dst string) int {
	t.Helper()
	n := 0
	err := filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			if strings.HasPrefix(info.Name(), ".") && path != src {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".md") {
			return nil
		}
		body, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		n++
		return os.WriteFile(filepath.Join(dst, fmt.Sprintf("%06d.md", n)), body, 0o600)
	})
	if err != nil {
		t.Fatalf("copying %s: %v", src, err)
	}
	return n
}
