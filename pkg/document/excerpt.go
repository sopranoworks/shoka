package document

import (
	"strings"
	"unicode/utf8"
)

// The excerpt grows toward the higher-scoring neighbour (2026-09-06,
// reports/progress/2026-09-06-growing-toward-the-neighbour.md — "the note" below).
//
// A reader is handed an EXCERPT of a document: a passage, bounded by a cap in runes,
// that begins where the question was answered most closely. The note decides how that
// passage is grown and this file is the whole of it. The rule is one loop (the note §1):
//
//  1. The excerpt begins as the winning index — the representative window, from its
//     first byte to its last. If that alone reaches the cap, the excerpt is its head and
//     nothing else is considered.
//  2. Otherwise the two CANDIDATES are the index immediately before the excerpt's first
//     taken index and the one immediately after its last, in document order across the
//     whole file's parts. A candidate exists only where there is a SCORED index on that
//     side and no WALL between.
//  3. Of the candidates that exist, the higher score is taken; forward when the scores are
//     equal; stop when none exists. Taking a candidate extends the excerpt to that index's
//     far end, with everything between inside it, so the passage stays one contiguous
//     byte range of the document.
//  4. If the excerpt now exceeds the cap, the side just extended is cut back to the cap
//     at a rune boundary — the head of a forward index, the tail of a backward one — and
//     the loop stops. Otherwise it repeats from step 2.
//
// An end of the document, a wall and an index with no score are all one thing — "no
// candidate exists" — and not three clauses (the note §2.4, §2.5, §2.6). A wall stands at
// the boundary between two parts when either of them is closed (Chunk.Closed): so a
// closed part's excerpt grows among its own indexes and stops at its ends, an open part's
// excerpt never enters a closed neighbour, and a Markdown part — never closed — crosses
// every part boundary. An index without a score is not crossed blindly and not scored on
// the spot; the excerpt is of what was measured, and where the measurement stops the
// excerpt stops.
//
// The scores are the ones Meets computed to find the maximum, kept on the chunk (the
// scores field); nothing is measured again and no number is introduced. The comparison
// is inside the chunk, on what the chunk already holds, and what leaves this package is
// text: no score, no index and no side.

// Excerpt is the passage a reader is handed for this chunk: grown from its winning index
// toward whichever neighbour scored higher against the question that met it, across the
// file's parts where no wall stands, to capRunes.
//
// doc is the document's bytes — the chunk holds no document, and the one reader that
// serves a part's text has the file open already. parts is the file's stored parts in
// document order, each as Meets returned it, so that the neighbours' scores are in hand;
// they are opaque here, and the chunk finds itself among them by its part. A slice that
// is not this file's, not in order, or does not hold this chunk is REFUSED — the walk is
// then over this chunk's own indexes alone, which is the one thing it can vouch for.
// capRunes is the cap, whatever the caller's is; it is not this package's number.
//
// It does not take the question: the question met the chunk in Meets and the scores were
// kept there, and a method given the question again could measure again, which would be
// the walk existing twice. It does not take an index, an offset or a direction — the
// winner is the representative, its offset is WindowOffset, and the direction is what
// this decides. It returns the text and nothing else.
//
// A chunk that carries no vector has no index to grow from and answers "". A window
// whose range lies outside doc — a document edited after it was indexed — is clamped to
// the document, and an empty range answers "".
func (c Chunk) Excerpt(doc []byte, parts []Chunk, capRunes int) string {
	if len(c.windows) == 0 {
		return ""
	}
	// The file's indexes in document order, each with its score if it has one and
	// which part it is of. The part is what a wall is decided from and nothing else.
	// This chunk stands in its own place among the parts, so its scores are the ones
	// its windows are compared by; a slice that is refused leaves it alone.
	var laid []index
	win := -1
	lay := func(p Chunk, u int, own bool) {
		scored := len(p.scores) == len(p.windows)
		for i, w := range p.windows {
			start := p.span.StartByte + w.Offset
			ix := index{start: start, end: start + w.Length, unit: u, sealed: p.closed}
			if scored {
				ix.score, ix.scored = p.scores[i], true
			}
			if own && i == c.rep {
				win = len(laid)
			}
			laid = append(laid, ix)
		}
	}
	if self := c.among(parts); self < 0 {
		lay(c, 0, true)
	} else {
		for u := range parts {
			if u == self {
				lay(c, u, true)
			} else {
				lay(parts[u], u, false)
			}
		}
	}

	// Step 1: the winner alone.
	first, last := win, win
	lo, hi := laid[win].start, laid[win].end
	text, n := passage(doc, lo, hi)
	if n >= capRunes {
		if n > capRunes {
			return head(text, capRunes) + cutMark
		}
		return text
	}

	// Steps 2–4, until no candidate exists or the cap is reached.
	for {
		back := candidate(laid, first, first-1)
		fwd := candidate(laid, last, last+1)
		var forward bool
		switch {
		case !back && !fwd:
			return text
		case back && fwd:
			forward = laid[last+1].score >= laid[first-1].score
		default:
			forward = fwd
		}
		if forward {
			last++
			hi = max(hi, laid[last].end)
		} else {
			first--
			lo = min(lo, laid[first].start)
		}
		text, n = passage(doc, lo, hi)
		if n >= capRunes {
			if n == capRunes {
				return text
			}
			if forward {
				return head(text, capRunes) + cutMark
			}
			return cutMark + tail(text, capRunes)
		}
	}
}

// cutMark is what marks the side the cap cut: the mark the head excerpt has always
// carried at its tail, and its mirror at the head of an excerpt cut backward. Nothing
// marks a pointer — an excerpt that begins at an index begins at a sentence.
const cutMark = "…"

// index is one stretch of the document the store measured, as the walk sees it: where it
// is, what it scored, which part it is of, and whether that part is closed. It is the
// walk's own and leaves neither this file nor this package.
type index struct {
	start, end int
	score      float64
	scored     bool
	unit       int
	sealed     bool
}

// candidate reports whether the index at `to`, adjacent to the taken index at `from`,
// exists as a candidate: it is an index of this file, it has a score, and no wall stands
// between it and the excerpt. The three ways it can fail to exist are one answer.
func candidate(laid []index, from, to int) bool {
	if to < 0 || to >= len(laid) || !laid[to].scored {
		return false
	}
	a, b := laid[from], laid[to]
	wall := a.unit != b.unit && (a.sealed || b.sealed)
	return !wall
}

// among is where this chunk stands in parts, or -1 when the slice is refused: one that
// is not this file's, holds a provisional chunk, is not in document order or does not
// hold this chunk. The walk is then over this chunk alone.
func (c Chunk) among(parts []Chunk) int {
	self := -1
	for i := range parts {
		p := &parts[i]
		if p.file == nil || p.file.Path() != c.file.Path() || !p.part.known {
			return -1
		}
		if i > 0 && p.part.ordinal <= parts[i-1].part.ordinal {
			return -1
		}
		if p.part.ordinal == c.part.ordinal {
			self = i
		}
	}
	return self
}

// passage is the excerpt's text for the byte range [lo, hi) of doc, clamped to the
// document and trimmed of the whitespace at its ends, with its length in runes.
func passage(doc []byte, lo, hi int) (string, int) {
	lo = max(lo, 0)
	hi = min(hi, len(doc))
	if lo >= hi {
		return "", 0
	}
	text := strings.TrimSpace(string(doc[lo:hi]))
	return text, utf8.RuneCountInString(text)
}

// head is the first n runes of s; tail is the last n. Both cut at a rune boundary.
func head(s string, n int) string {
	i := 0
	for r := 0; r < n && i < len(s); r++ {
		_, w := utf8.DecodeRuneInString(s[i:])
		i += w
	}
	return s[:i]
}

func tail(s string, n int) string {
	i := len(s)
	for r := 0; r < n && i > 0; r++ {
		_, w := utf8.DecodeLastRuneInString(s[:i])
		i -= w
	}
	return s[i:]
}
