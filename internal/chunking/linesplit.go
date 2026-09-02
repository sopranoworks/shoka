package chunking

import (
	"unicode"
	"unicode/utf8"
)

// Dividing INSIDE a line.
//
// # Why this exists
//
// SplitHeadings promises that no chunk exceeds the bound it is given. Until RuleVersion 3
// it broke that promise on one input: a single source line longer than the bound. subSplit
// breaks a section at line boundaries, so a line it cannot place was emitted whole, and the
// endpoint was handed a chunk larger than the size it had just been asked to accept.
//
// A line longer than the bound is ORDINARY INPUT, not an exception. A URL, a base64 blob,
// a minified file, a Markdown table row — and every paragraph of Japanese prose, which is
// written one line per paragraph and carries no spaces at all. So refusing the document and
// truncating it are both unavailable: either would refuse or silently damage material the
// product exists to index. The line is divided.
//
// # Where it divides, and why that is not arbitrary
//
// A chunk is the unit a vector is made of. Cut at a meaning boundary and the things near
// each other in the text stay near each other in the space; cut arbitrarily and the vector
// is of half a sentence. MMR, RRF and the judge all run on whatever this produces, so the
// choice of boundary is the input quality of every ranking stage above it.
//
// The boundaries are ranked. Within the window a piece may end in, the cut is the LAST
// boundary of the BEST rank present — best rank first, so a sentence end anywhere in the
// window beats a word gap at its very end, and "last" so a piece is as long as that rank
// allows. Ranks:
//
//	1  a sentence ends            。．！？!?…  and '.' before a space or the line's end
//	2  a clause ends              、，,；;：: and a closing bracket or quote
//	3  a word gap                 a space run ends and a non-space begins
//	4  a structural separator     | / \ > ) ] } and a dash
//	5  a script changes           kana ↔ han ↔ latin ↔ katakana
//	6  a rune ends                the last resort
//
// **None of these is a measured number.** Every one is a property of how text is written:
// 1 and 2 are the punctuation two writing systems mark their own boundaries with, 3 is what
// a space is FOR, 4 is where machine-generated text repeats, and 5 is the one that carries
// Japanese — a Japanese word is typically a kanji stem with a kana inflection, so a kana→
// kanji transition is very often a word boundary. The han→hiragana transition is excluded
// from rank 5 for exactly that reason: it is usually INSIDE a word, between the stem and
// its inflection, and cutting there is worse than cutting a byte later.
//
// # Why not a morphological analyser
//
// `gse` (and any dictionary-backed segmenter) was proposed before and refused; the refusal
// is why the splitter could not divide Japanese at all, so refusing it again needs an
// argument rather than a preference. The argument, stated so it can be attacked:
//
//   - **The granularity is wrong by three orders of magnitude.** An analyser answers "where
//     do words end". The question here is where to cut a run of some thousands of bytes into
//     pieces of some thousands of bytes — ONE boundary near a target offset. A word-accurate
//     cut and a script-transition cut land within a few bytes of each other at that scale,
//     and neither is a TOPIC boundary. The rank-1 and rank-2 rungs above are the ones that
//     find a meaning boundary, and they need no dictionary.
//   - **A dictionary is a moving input to a function whose output is pinned by an integer.**
//     RuleVersion is bumped deliberately and every stored vector is a function of it. A
//     vendored dictionary that changed in a dependency update would move chunk boundaries
//     with no bump, and every index in the world would be silently inconsistent with the
//     splitter that is running. That is not a cost to weigh against a benefit; it is a
//     property this package cannot have.
//   - **It removes no requirement.** An analyser says nothing about a URL, a base64 blob, a
//     minified file, Thai or Khmer, so the rune-boundary last resort has to exist either
//     way. The analyser could only ever narrow the set of inputs that reach it.
//   - **It is reached only when a line does not fit**, so the comparison is not "analyser vs
//     analyser-quality". It is against what happens today, which is an oversized chunk handed
//     to an endpoint that refuses it and a project that does not index.
//
// Is this a worse version of the same refusal? The earlier one left the splitter with rank 3
// alone — a rule that divides English and cannot divide Japanese. This one's FIRST TWO rungs
// are punctuation Japanese marks natively, and its rank-5 rung is Japanese-specific. The
// splitter's best case is now the same for both writing systems, and its worst case is a
// rune boundary rather than no boundary at all.
//
// # What it does not promise
//
// A single RUNE wider than the budget yields a piece wider than the budget: the last resort
// respects rune boundaries and there is nothing below it. The excess is at most three bytes,
// and a bound that small is not one any endpoint states.

// lineCuts returns the exclusive end offsets at which one source line is divided so that
// every piece is at most budget bytes — the last entry is always len(line). A line that
// already fits yields exactly one entry.
//
// Progress is guaranteed: bestCut never returns an offset at or before where the piece
// started, so the loop terminates on any input.
func lineCuts(line string, budget int) []int {
	if budget < 1 {
		budget = 1
	}
	var cuts []int
	p := 0
	for len(line)-p > budget {
		n := bestCut(line, p, p+budget)
		if n >= len(line) {
			// The last resort had to take a whole rune wider than the window, and it
			// reached the end of the line doing so. There is no cut left to make.
			break
		}
		cuts = append(cuts, n)
		p = n
	}
	return append(cuts, len(line))
}

// bestCut returns the offset in (lo,hi] at which to divide, which is the last boundary of
// the best rank occurring in that window.
//
// hi is a byte offset that may fall inside a rune; the walk only ever considers real rune
// boundaries, so a cut is never inside one.
func bestCut(s string, lo, hi int) int {
	bestRank, bestAt := 0, 0
	// i walks the boundaries strictly inside (lo,hi]: the boundary BEFORE the rune
	// starting at i, judged on the rune ending there and the rune beginning there.
	prev, w := utf8.DecodeRuneInString(s[lo:])
	for i := lo + w; i <= hi && i < len(s); {
		next, nw := utf8.DecodeRuneInString(s[i:])
		if r := boundaryRank(prev, next); r > 0 && (bestRank == 0 || r <= bestRank) {
			bestRank, bestAt = r, i
		}
		prev = next
		i += nw
	}
	if bestAt > lo {
		return bestAt
	}
	// The last resort: the final rune boundary at or before hi. When even the first rune
	// is wider than the window, that rune is emitted whole — never divided.
	at := lo
	for i := lo; i < hi; {
		_, w := utf8.DecodeRuneInString(s[i:])
		if i+w > hi {
			break
		}
		i += w
		at = i
	}
	if at > lo {
		return at
	}
	_, w = utf8.DecodeRuneInString(s[lo:])
	return lo + w
}

// boundaryRank ranks the boundary between two adjacent runes, 1 (best) to 5, or 0 for a
// boundary with nothing to recommend it beyond being a rune boundary.
//
// The ranks are documented at the top of this file. Nothing here is measured and nothing
// here is a property of one corpus.
func boundaryRank(prev, next rune) int {
	switch {
	case isSentenceEnd(prev, next):
		return 1
	case isClauseEnd(prev):
		return 2
	case unicode.IsSpace(prev) && !unicode.IsSpace(next):
		return 3
	case isStructural(prev):
		return 4
	case scriptChanges(prev, next):
		return 5
	}
	return 0
}

func isSentenceEnd(prev, next rune) bool {
	switch prev {
	case '。', '．', '！', '？', '!', '?', '…':
		return true
	case '.':
		// A full stop only ends a sentence where something follows it that is not more
		// of the same token: "1.2" and "file.md" are not sentence ends.
		return unicode.IsSpace(next)
	}
	return false
}

func isClauseEnd(prev rune) bool {
	switch prev {
	case '、', '，', ',', '；', ';', '：', ':', '）', '」', '』', '】', '〕', '》':
		return true
	}
	return false
}

func isStructural(prev rune) bool {
	switch prev {
	case '|', '/', '\\', '>', ')', ']', '}', '-', '–', '—', '_', '&':
		return true
	}
	return false
}

// script classes, coarse enough that a transition between them is a real change of
// writing system rather than a detail of one.
const (
	scrOther = iota
	scrHan
	scrHiragana
	scrKatakana
	scrLatin
)

func scriptOf(r rune) int {
	switch {
	case unicode.Is(unicode.Han, r):
		return scrHan
	case unicode.Is(unicode.Hiragana, r):
		return scrHiragana
	case unicode.Is(unicode.Katakana, r) || r == 'ー':
		return scrKatakana
	case r < utf8.RuneSelf && (unicode.IsLetter(r) || unicode.IsDigit(r)):
		return scrLatin
	}
	return scrOther
}

// scriptChanges reports a writing-system transition worth cutting at.
//
// Han → Hiragana is deliberately NOT one: in Japanese that is overwhelmingly the boundary
// between a kanji stem and its kana inflection, which is INSIDE a word. Every other
// transition between two of the four named scripts is far more often a word boundary than
// not, which is what makes this rung carry a language that writes no spaces.
func scriptChanges(prev, next rune) bool {
	a, b := scriptOf(prev), scriptOf(next)
	if a == b || a == scrOther || b == scrOther {
		return false
	}
	return !(a == scrHan && b == scrHiragana)
}
