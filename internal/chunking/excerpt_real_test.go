package chunking

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sopranoworks/shoka/pkg/document"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/vector"
)

// The excerpt grows toward the higher-scoring neighbour (2026-09-06,
// directives/2026-09-06-the-excerpt-lands.md §3): the one pin the directive asks for over
// REAL chunks rather than constructed ones.
//
// A one-index chunk at or over the cap is served as the head excerpt every reader was
// handed before the growth: the part's bytes trimmed, its first 300 runes, the mark at
// the cut. reports/progress/2026-09-06-growing-toward-the-neighbour.md §2.8 counts
// 8,643 of test_data's 12,008 chunks in that population; this holds it over every one of
// them, and beside it that every one-index chunk UNDER the cap holds its own bytes whole
// and — where a scored neighbour exists — grows past them.
//
// The files are COPIED and read from the copy, as TestNoIndexExceedsTheWidthOverTheOperatorsProjects
// does; nothing under test_data is opened for writing and no content is reproduced —
// the log carries counts.
func TestTheExcerptOfAOneIndexChunkAtTheCapIsTheHeadOverTheOperatorsProjects(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheExcerptOfAOneIndexChunkAtTheCapIsTheHeadOverTheOperatorsProjects")()
	src := filepath.Join("..", "..", "test_data", "data")
	if _, err := os.Stat(src); err != nil {
		t.Skipf("test_data is not beside the repository: %v", err)
	}
	dst := t.TempDir()
	n := copyMarkdown(t, src, dst)
	if n == 0 {
		t.Skip("no Markdown under test_data/data")
	}
	const capRunes = 300
	const width = 8191
	one, err := vector.New([]float64{1})
	if err != nil {
		t.Fatal(err)
	}

	// The head excerpt as chunkText served it until 2026-09-06: the span's bytes,
	// trimmed, capped from the head at a rune boundary, marked when cut.
	headExcerpt := func(doc string, ch Chunk) string {
		text := strings.TrimSpace(doc[ch.StartByte:ch.EndByte])
		if r := []rune(text); len(r) > capRunes {
			return string(r[:capRunes]) + "…"
		}
		return text
	}

	atCap, under, grew, several := 0, 0, 0, 0
	entries, err := os.ReadDir(dst)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		body, err := os.ReadFile(filepath.Join(dst, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		doc := string(body)
		chunks := SplitHeadings(doc)
		// The parts as the store holds them: each index one window over its source
		// bytes, every one scored by the same question so the walk can cross anywhere
		// no wall stands. One axis for every vector makes every score equal, and the
		// pin's subject is not the direction.
		file := document.NewFileRef(e.Name())
		parts := make([]document.Chunk, len(chunks))
		oneIndex := make([]bool, len(chunks))
		for i, ch := range chunks {
			spans := Indexes(ch.Text, width)
			ws := make([]document.Window, len(spans))
			for j, sp := range spans {
				start, end := ch.SourceOffset(sp.Off), ch.SourceOffset(sp.End())
				ws[j] = document.Window{Offset: start, Length: end - start, Vec: one}
			}
			c, err := document.NewStoredChunk(file, ch.Ordinal, document.Span{
				StartLine: ch.StartLine, EndLine: ch.EndLine, StartByte: ch.StartByte, EndByte: ch.EndByte,
			}, ws, "", ch.Closed)
			if err != nil {
				t.Fatalf("%s chunk %d: %v", e.Name(), i, err)
			}
			if parts[i], _, err = c.Meets(one); err != nil {
				t.Fatal(err)
			}
			oneIndex[i] = len(spans) == 1
		}
		for i, ch := range chunks {
			if !oneIndex[i] {
				several++
				continue
			}
			want := headExcerpt(doc, ch)
			got := parts[i].Excerpt(body, parts, capRunes)
			if utf8.RuneCountInString(strings.TrimSpace(doc[ch.StartByte:ch.EndByte])) >= capRunes {
				atCap++
				if got != want {
					t.Fatalf("%s chunk %d (%d bytes): a one-index chunk at the cap is not the head excerpt: %d runes against %d",
						e.Name(), i, ch.EndByte-ch.StartByte, utf8.RuneCountInString(got), utf8.RuneCountInString(want))
				}
				continue
			}
			under++
			// Its own bytes are whole inside the excerpt: the growth is on either side
			// of them, and a cut falls on the side just extended, never on the winner.
			if !strings.Contains(got, want) {
				t.Fatalf("%s chunk %d: a one-index chunk under the cap does not hold its own bytes whole (%d runes; excerpt %d runes)",
					e.Name(), i, utf8.RuneCountInString(want), utf8.RuneCountInString(got))
			}
			if len(chunks) > 1 && got == want {
				t.Fatalf("%s chunk %d: a one-index chunk under the cap with a scored neighbour did not grow (%d runes)",
					e.Name(), i, utf8.RuneCountInString(want))
			}
			if got != want {
				grew++
			}
		}
	}
	t.Logf("%d documents at width %d: one-index chunks at or over the cap %d (every one the head excerpt); under the cap %d, of which %d grew; several-index chunks %d (not this pin's)",
		n, width, atCap, under, grew, several)
	if atCap == 0 {
		t.Fatal("no one-index chunk at the cap; the pin asserted nothing")
	}
}
