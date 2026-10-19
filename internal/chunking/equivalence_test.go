package chunking

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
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
//
// # RESTATED 2026-09-02 (RuleVersion 3): there is now a second difference, and it is the
// # point rather than a defect
//
// A line longer than the bound is divided inside itself, so a line can hold several
// parts. Line containment then names the FIRST part on that line for every byte of it,
// while byte containment names the part the byte is actually in — and the second answer
// is the right one. The old claim, that the two selections are the same, was true of the
// code as it stood and is now true only where a line holds one part.
//
// What that costs at the call site is stated rather than hidden: storage.chunkVecsForPath
// resolves a LINE (the lexical scan records the line a term begins on and nothing finer),
// so on a divided line it reaches the line's first part. That is the best answer available
// from a line, and it is deterministic — the parts are in document order.
//
// So the exclusion below is by KIND: a newline separator, or a byte on a line that holds
// more than one part. The test refuses a run in which the second kind never occurred, so
// the exclusion cannot quietly become vacuous.
//
// # RESTATED 2026-09-06 (RuleVersion 4): the second difference is gone again
//
// A line is divided into INDEXES now (indexes.go) and never into chunks, so no line holds
// several parts and byte containment and line containment agree everywhere but on the
// separators. The divided-line exclusion is kept as code and asserted to be EMPTY — a
// positive statement that the splitter emits whole lines — rather than deleted, so that a
// splitter that began dividing lines into chunks again would fail here and say so.
func TestByteContainmentPicksTheSamePartLineContainmentDid(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestByteContainmentPicksTheSamePartLineContainmentDid")()
	for name, content := range map[string]string{
		"golden fixture":   goldenFixture,
		"no heading":       "just prose across\nseveral lines\n\nand a second paragraph\n",
		"multibyte":        "# 灯台\n記録は港の実装に従う\n\n# b\nlighthouse keeper\n",
		"blank runs":       "# a\n\n\n\nbody\n\n\n# b\n\nmore\n",
		"no final newline": "# a\nbody\n\n# b\nlast line without a newline",
	} {
		t.Run(name, func(t *testing.T) {
			chunks := SplitHeadings(content)
			if len(chunks) == 0 {
				return
			}
			lineOfByte := lineIndexPerByte(content)
			divided := linesHoldingSeveralParts(chunks)
			if len(divided) > 0 {
				t.Fatalf("lines %v hold several parts: since RuleVersion 4 a line is divided into "+
					"indexes and never into chunks", divided)
			}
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
				t.Fatalf("byte %d (%q, line %d) resolves to part %d by bytes and part %d by lines",
					b, content[b], lineOfByte[b], byBytes, byLines)
			}
			if separators == 0 && len(chunks) > 1 {
				t.Fatal("no separator byte differed, so the assertion above " +
					"never had anything to exclude and is weaker than it looks")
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

// linesHoldingSeveralParts is the set of lines a divided line produced: a line on which
// more than one chunk begins. It is what tells a resolution difference that is the
// intra-line division from one that is a defect.
func linesHoldingSeveralParts(chunks []Chunk) map[int]bool {
	count := map[int]int{}
	for _, c := range chunks {
		count[c.StartLine]++
	}
	out := map[int]bool{}
	for line, n := range count {
		if n > 1 {
			out[line] = true
		}
	}
	return out
}

// TestTheSeparatorIsTheOnlyByteInNoPart states the gap positively, so that a future
// change widening it — a span that stopped short of trailing whitespace, say — fails
// here rather than by quietly dropping candidates.
//
// RESTATED 2026-09-02 (RuleVersion 3). It used to require that every non-final chunk end
// on a '\n'. A chunk that is a piece of a divided line ends where the next piece begins,
// with no byte in between, so the statement is now the disjunction it always meant: a
// chunk ends at the document's end, at a separator, or exactly where the next chunk
// starts. Nothing is skipped between two parts.
//
// RESTATED 2026-09-06 (RuleVersion 4). A line is not divided into chunks any more, so the
// third arm — two parts adjacent with no byte between — does not occur, and the test
// says so: over both golden fixtures no two parts are adjacent, and every non-final
// chunk ends on a separator. The arm stays in the code as the fault it would report.
func TestTheSeparatorIsTheOnlyByteInNoPart(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheSeparatorIsTheOnlyByteInNoPart")()
	for _, content := range []string{goldenFixture, goldenOneChunkFixture} {
		testSeparatorIsTheOnlyByteInNoPart(t, content)
	}
}

func testSeparatorIsTheOnlyByteInNoPart(t *testing.T, content string) {
	chunks := SplitHeadings(content)
	lines := strings.Split(content, "\n")
	starts := lineStarts(lines)
	adjacent := 0

	for i, c := range chunks {
		if c.EndByte >= len(content) {
			continue // the final chunk ends at the document's end; there is no separator
		}
		if i+1 < len(chunks) && chunks[i+1].StartByte == c.EndByte {
			adjacent++
			continue // a piece of a divided line: the next part begins at this byte
		}
		if content[c.EndByte] != '\n' {
			t.Fatalf("part %d ends at byte %d, which is %q and is neither a separator nor "+
				"the start of the next part", c.Ordinal, c.EndByte, content[c.EndByte])
		}
		if c.StartByte != starts[c.StartLine] || c.EndByte != starts[c.EndLine]-1 {
			continue // not a whole number of lines; checkSpans holds what it is instead
		}
		if got, want := content[c.StartByte:c.EndByte], strings.Join(lines[c.StartLine:c.EndLine], "\n"); got != want {
			t.Fatalf("part %d: %q != %q", c.Ordinal, got, want)
		}
	}
	if adjacent > 0 || len(linesHoldingSeveralParts(chunks)) > 0 {
		t.Fatalf("%d adjacent parts and %d divided lines: a line was divided into chunks, "+
			"which RuleVersion 4 does not do", adjacent, len(linesHoldingSeveralParts(chunks)))
	}
}
