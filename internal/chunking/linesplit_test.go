package chunking

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

// The bound is a bound.
//
// SplitHeadings' documented guarantee — no chunk ever exceeds maxBytes — was false for one
// input until RuleVersion 3: a source line longer than the bound. These assert it over the
// shapes a line can actually have, and over the operator's own material as ONE point among
// them rather than as the reference.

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

// TestALineLongerThanTheBoundIsDivided is the item: a single line the splitter could not
// place used to be emitted whole, at every bound, and the endpoint was handed a chunk
// larger than the size it had just been asked to accept.
func TestALineLongerThanTheBoundIsDivided(t *testing.T) {
	for name, line := range indivisibleLines {
		t.Run(name, func(t *testing.T) {
			doc := oneLine(name, line)
			for _, bound := range []int{64, 400, 1382, 5529} {
				chunks := SplitHeadings(doc, bound)
				if len(chunks) == 0 {
					t.Fatalf("bound %d: the document produced no chunks at all", bound)
				}
				// The line's own pieces: chunks whose span lies on line 2, which is
				// the line. A bound wide enough to hold the whole section produces no
				// such chunk (the section is one chunk spanning every line), and that
				// is the case this assertion has nothing to say about.
				var pieces []Chunk
				for _, c := range chunks {
					if len(c.Text) > bound {
						t.Fatalf("bound %d: chunk %d is %d bytes — the bound is not a bound",
							bound, c.Ordinal, len(c.Text))
					}
					if !utf8.ValidString(c.Text) {
						t.Fatalf("bound %d: chunk %d is not valid UTF-8: a rune was cut in half",
							bound, c.Ordinal)
					}
					if c.StartLine == 2 && c.EndLine == 3 {
						pieces = append(pieces, c)
					}
				}
				if len(line) > bound && len(pieces) < 2 {
					t.Fatalf("bound %d: a %d-byte line produced %d pieces — it was not divided",
						bound, len(line), len(pieces))
				}
				// Nothing of the line is lost and nothing is repeated: the pieces of
				// the line, in order, are the line.
				var rebuilt strings.Builder
				for _, c := range pieces {
					rebuilt.WriteString(doc[c.StartByte:c.EndByte])
				}
				if len(pieces) > 0 && rebuilt.String() != line {
					t.Fatalf("bound %d: the %d pieces do not reassemble the line (%d bytes vs %d)",
						bound, len(pieces), rebuilt.Len(), len(line))
				}
			}
		})
	}
}

// TestADocumentOfOneLineAndNoWhitespaceStillChunks is the shape with nothing at all to
// break on: no heading, no blank line, no space, one line. The splitter must still produce
// chunks under the bound rather than refusing the document or emitting it whole.
func TestADocumentOfOneLineAndNoWhitespaceStillChunks(t *testing.T) {
	for name, doc := range map[string]string{
		"ascii":    strings.Repeat("x", 3000),
		"japanese": strings.Repeat("灯", 1000),
		"base64":   base64.StdEncoding.EncodeToString([]byte(strings.Repeat("q", 2000))),
	} {
		t.Run(name, func(t *testing.T) {
			for _, bound := range []int{64, 400, 1382} {
				chunks := SplitHeadings(doc, bound)
				if len(chunks) < 2 {
					t.Fatalf("bound %d: %d chunks — a %d-byte line was not divided",
						bound, len(chunks), len(doc))
				}
				joined := ""
				for _, c := range chunks {
					if len(c.Text) > bound {
						t.Fatalf("bound %d: chunk %d is %d bytes", bound, c.Ordinal, len(c.Text))
					}
					if !utf8.ValidString(c.Text) {
						t.Fatalf("bound %d: chunk %d is not valid UTF-8", bound, c.Ordinal)
					}
					joined += doc[c.StartByte:c.EndByte]
				}
				if joined != doc {
					t.Fatalf("bound %d: the chunks do not reassemble the document", bound)
				}
			}
		})
	}
}

// TestTheDivisionLandsOnABoundaryRatherThanAnOffset is what makes the piece a chunk rather
// than a fragment. If this fails the splitter still honours the bound, so the endpoint is
// still happy — and every vector is of half a word. The rank ladder is the whole argument
// in linesplit.go, and without this pin it is a comment.
func TestTheDivisionLandsOnABoundaryRatherThanAnOffset(t *testing.T) {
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
			cuts := lineCuts(tc.line, 400)
			if len(cuts) < 3 {
				t.Fatalf("only %d pieces: the fixture is not exercising repeated division", len(cuts))
			}
			for _, at := range cuts[:len(cuts)-1] {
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

// TestAnIndivisibleRuneIsNeverCut states the one thing the bound does NOT survive, so it is
// a recorded property rather than a surprise: when the budget leaves less room than a single
// rune needs, that rune is emitted whole and the chunk is wider than the bound by less than
// one rune. Nothing below a rune boundary exists to cut at, and cutting one produces bytes
// that are not text.
func TestAnIndivisibleRuneIsNeverCut(t *testing.T) {
	line := strings.Repeat("灯", 40) // 3 bytes per rune
	for _, budget := range []int{1, 2, 3, 4} {
		cuts := lineCuts(line, budget)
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

// TestNoChunkExceedsTheBoundOverGeneratedShapes is the guarantee over documents built from
// the shapes a line can have, at the bounds an endpoint can state — the property asserted
// where it is a property of TEXT rather than of one operator's Markdown.
func TestNoChunkExceedsTheBoundOverGeneratedShapes(t *testing.T) {
	var docs []string
	for name, line := range indivisibleLines {
		docs = append(docs, oneLine(name, line))
		// The same line inside a document that also has ordinary sections, so the
		// division is reached through the group loop rather than as the only branch.
		docs = append(docs, goldenFixture+"\n\n## "+name+"\n\n"+line+"\n")
	}
	docs = append(docs, goldenFixture)
	for _, bound := range []int{64, 400, 1382, 5529, 8191} {
		for i, doc := range docs {
			for _, c := range SplitHeadings(doc, bound) {
				if len(c.Text) > bound {
					t.Fatalf("doc %d at bound %d: chunk %d is %d bytes", i, bound, c.Ordinal, len(c.Text))
				}
			}
		}
	}
}

// TestNoChunkExceedsTheBoundOverTheOperatorsProjects is the §2 measurement turned into an
// assertion: over `test_data`'s projects, at both the bound the constants used to derive
// and the bound the configured backend actually accepts, no chunk exceeds it.
//
// The files are COPIED and read from the copy. `test_data` is the deployment's own working
// data, it is not in git, and a test that reads it in place is one edit away from writing
// to it.
//
// It is one point among the generated shapes above, not the reference. When the tree is not
// on the machine this reports what it did not check rather than passing quietly.
func TestNoChunkExceedsTheBoundOverTheOperatorsProjects(t *testing.T) {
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
	for _, bound := range []int{1382, 5529} {
		checked, divided := 0, 0
		_ = filepath.Walk(dst, func(path string, info os.FileInfo, err error) error {
			if err != nil || info.IsDir() {
				return nil
			}
			body, rerr := os.ReadFile(path)
			if rerr != nil {
				return nil
			}
			for _, c := range SplitHeadings(string(body), bound) {
				checked++
				if len(c.Text) > bound {
					t.Fatalf("bound %d: %s chunk %d is %d bytes",
						bound, strings.TrimPrefix(path, dst), c.Ordinal, len(c.Text))
				}
			}
			for line := range linesHoldingSeveralParts(SplitHeadings(string(body), bound)) {
				_ = line
				divided++
			}
			return nil
		})
		if checked == 0 {
			t.Fatalf("bound %d: no chunk was checked", bound)
		}
		if divided == 0 {
			t.Fatalf("bound %d: not one line was divided over %d files, so this run asserted "+
				"nothing about the branch it exists for", bound, copied)
		}
		t.Logf("bound %d: %d chunks over %d files, %d lines divided, none over the bound",
			bound, checked, copied, divided)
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
