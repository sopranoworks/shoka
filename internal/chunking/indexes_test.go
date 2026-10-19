package chunking

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"math/rand"
	"strings"
	"testing"
	"unicode/utf8"
)

// The index rule (indexes.go), pinned as the PROPERTIES P1–P3 over generated shapes and
// never as numbers. The shapes are texts with sentences in two writing systems, texts
// with none (where the ladder is the whole rule), and a pseudo-random mixture — so an
// index that cut a rune, skipped a sentence, or dropped the overlap has somewhere to show.
func indexShapes() map[string]string {
	rng := rand.New(rand.NewSource(20260906))
	alphabet := []rune("ab cd. ef、灯台の記録は港の実装に従う。😀🚀é! ")
	var mixed strings.Builder
	for i := 0; i < 900; i++ {
		mixed.WriteRune(alphabet[rng.Intn(len(alphabet))])
	}
	return map[string]string{
		"english prose":      strings.Repeat("The keeper writes the record. The harbour follows it! Does it? ", 40),
		"japanese prose":     strings.Repeat("記録は港の実装に従う。実装が変われば記録も変わる。", 40),
		"mixed prose":        strings.Repeat("Lighthouse 灯台. 記録 record! ", 60),
		"one long sentence":  strings.Repeat("word ", 400) + "end.",
		"no boundary":        strings.Repeat("x", 3000),
		"han no punctuation": strings.Repeat("灯台の記録は港の実装に従うものであり", 40),
		"emoji":              strings.Repeat("😀🚀", 300),
		"lines no sentences": strings.Repeat("a line of the table | with cells | and no full stop\n", 80),
		"random":             mixed.String(),
		"short":              "under the width.",
		"empty":              "",
	}
}

// contains reports whether some index holds [start,end) whole.
func contains(ws []IndexSpan, start, end int) bool {
	for _, w := range ws {
		if w.Off <= start && end <= w.End() {
			return true
		}
	}
	return false
}

// TestIndexes_EverySentenceAndEveryAdjacentPairIsWholeInSomeIndex is P1, P2 and P3 by brute
// force: over every shape and several widths, every index is within the width, starts and
// ends on a rune boundary, the first starts at 0 and the last ends at the end, consecutive
// indexes overlap or touch; every sentence no longer than the width is whole in some index
// (P1); every pair of adjacent sentences whose total is no longer than the width is whole
// in some index (P2); and every index ends at a sentence boundary unless its last sentence
// is wider than the width (P3). Where the text has no sentence boundary at all, the
// ladder's pieces stand in for sentences and the same three hold over them.
func TestIndexes_EverySentenceAndEveryAdjacentPairIsWholeInSomeIndex(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexes_EverySentenceAndEveryAdjacentPairIsWholeInSomeIndex")()
	for name, text := range indexShapes() {
		for _, width := range []int{7, 16, 64, 100, 257, 1000} {
			ws := Indexes(text, width)
			if len(ws) == 0 {
				t.Fatalf("%s @%d: no index", name, width)
			}
			if ws[0].Off != 0 {
				t.Fatalf("%s @%d: the first index starts at %d", name, width, ws[0].Off)
			}
			if last := ws[len(ws)-1]; last.End() != len(text) {
				t.Fatalf("%s @%d: the last index ends at %d, not %d", name, width, last.End(), len(text))
			}
			for i, w := range ws {
				if w.Len > width && utf8.RuneCountInString(text[w.Off:w.End()]) > 1 {
					t.Fatalf("%s @%d: index %d is %d bytes, wider than the width and more than one rune", name, width, i, w.Len)
				}
				if !(w.Off == 0 || utf8.RuneStart(text[w.Off])) {
					t.Fatalf("%s @%d: index %d starts inside a rune", name, width, i)
				}
				if end := w.End(); !(end == len(text) || utf8.RuneStart(text[end])) {
					t.Fatalf("%s @%d: index %d ends inside a rune", name, width, i)
				}
				if i > 0 {
					if w.Off <= ws[i-1].Off {
						t.Fatalf("%s @%d: index %d does not advance", name, width, i)
					}
					if w.Off > ws[i-1].End() {
						t.Fatalf("%s @%d: a gap between indexes %d and %d", name, width, i-1, i)
					}
				}
			}
			// The sentences, or — where the text has none that fits — the ladder's
			// pieces, which is what P1–P3 are stated over there.
			var units []IndexSpan
			for _, s := range Sentences(text) {
				if s.Len <= width {
					units = append(units, s)
					continue
				}
				prev := s.Off
				for _, cut := range sentenceCuts(text[s.Off:s.End()], width) {
					units = append(units, IndexSpan{Off: prev, Len: s.Off + cut - prev})
					prev = s.Off + cut
				}
			}
			for i, u := range units {
				if u.Len <= width && !contains(ws, u.Off, u.End()) {
					t.Fatalf("%s @%d: P1: sentence %d [%d,%d) is in no index", name, width, i, u.Off, u.End())
				}
				if i > 0 {
					p := units[i-1]
					if p.Len+u.Len <= width && !contains(ws, p.Off, u.End()) {
						t.Fatalf("%s @%d: P2: adjacent sentences %d and %d [%d,%d) are whole in no index",
							name, width, i-1, i, p.Off, u.End())
					}
				}
			}
			ends := map[int]bool{}
			for _, u := range units {
				ends[u.End()] = true
			}
			for i, w := range ws {
				if !ends[w.End()] {
					t.Fatalf("%s @%d: P3: index %d ends at %d, which is not a sentence boundary", name, width, i, w.End())
				}
			}
		}
	}
}

// TestIndexes_EveryJoinRepeatsExactlyOneSentence is the overlap rule: the last sentence of
// index i is the first of index i+1 whenever the two fit together, and no byte is in more
// than two indexes. It replaces the half-width stride, which put every byte past the first
// half-window in exactly two windows — the same "at most two" is kept, and what is
// repeated is now a sentence and not an arithmetic half.
func TestIndexes_EveryJoinRepeatsExactlyOneSentence(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexes_EveryJoinRepeatsExactlyOneSentence")()
	for name, text := range indexShapes() {
		for _, width := range []int{64, 257, 1000} {
			ws := Indexes(text, width)
			joins, repeated := 0, 0
			for i := 1; i < len(ws); i++ {
				joins++
				a, b := ws[i-1], ws[i]
				if b.Off >= a.End() {
					continue // no overlap: the pair did not fit, and the join carries none
				}
				repeated++
				// The overlap is exactly one unit: a sentence, or a ladder piece.
				overlap := text[b.Off:a.End()]
				if n := len(Sentences(overlap)); n != 1 {
					t.Fatalf("%s @%d: the join between %d and %d repeats %q, which is %d sentences",
						name, width, i-1, i, overlap, n)
				}
				if i+1 < len(ws) && ws[i+1].Off < a.End() {
					t.Fatalf("%s @%d: byte %d is in three indexes", name, width, ws[i+1].Off)
				}
			}
			if joins > 0 && repeated == 0 && strings.Contains(text, ". ") {
				t.Fatalf("%s @%d: %d joins and not one repeated a sentence", name, width, joins)
			}
		}
	}
}

// TestIndexes_OneIndexIsWhatTheRuleProducesForATextThatFits: there is no branch on
// fitting. The same function, at the same width, gives one index for a text under the
// width, one for a text exactly at it, and several past it — and the one index IS the
// whole text at offset 0. No bound at all is one index too, whatever the length.
func TestIndexes_OneIndexIsWhatTheRuleProducesForATextThatFits(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexes_OneIndexIsWhatTheRuleProducesForATextThatFits")()
	for _, text := range []string{"", "x", strings.Repeat("y", 63), strings.Repeat("z", 64), "灯台の記録"} {
		ws := Indexes(text, 64)
		if len(ws) != 1 || ws[0] != (IndexSpan{Off: 0, Len: len(text)}) {
			t.Fatalf("%q at 64: %v", text, ws)
		}
	}
	if len(Indexes(strings.Repeat("z", 65), 64)) < 2 {
		t.Fatal("one byte over: several")
	}
	if len(Indexes(strings.Repeat("z", 10000), 0)) != 1 {
		t.Fatal("no bound is one index")
	}
	// Deterministic: the same text divides the same way.
	a, b := Indexes(indexShapes()["random"], 100), Indexes(indexShapes()["random"], 100)
	if len(a) != len(b) {
		t.Fatal("not deterministic")
	}
	for i := range a {
		if a[i] != b[i] {
			t.Fatal("not deterministic")
		}
	}
}

// TestIndexes_TheLadderDescendsAtALineBeforeInsideOne: a sentence wider than the width
// that holds line breaks is divided at a line break first — the outer ladder's second
// rung, now inside the index rule — and only a line with no break is divided inside
// itself by bestCut's ranks.
func TestIndexes_TheLadderDescendsAtALineBeforeInsideOne(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestIndexes_TheLadderDescendsAtALineBeforeInsideOne")()
	text := strings.Repeat("a table row | with cells, and commas | and no stop\n", 40)
	if n := len(Sentences(text)); n != 1 {
		t.Fatalf("the fixture has %d sentences; it must have one, so the ladder is the whole rule", n)
	}
	for i, w := range Indexes(text, 200) {
		if end := w.End(); end < len(text) && text[end-1] != '\n' {
			t.Fatalf("index %d ends at %d after %q, not at a line break, although the window held one", i, end, text[end-1])
		}
	}
	// One line, no break: the inner ladder — here a clause end, which outranks the space.
	line := strings.Repeat("a clause, another clause, ", 40)
	for i, w := range Indexes(line, 100) {
		if end := w.End(); end < len(line) && line[end-1] != ',' {
			t.Fatalf("index %d ends after %q, not at the clause end the window held", i, line[end-1])
		}
	}
}
