package librarian

import (
	"fmt"
	"strings"
)

// Spending the whole allowance (2026-08-08).
//
// # The measured failure
//
// An auto-read of a document larger than autoReadMaxChars seeks to the hit's offset and
// returns from there to the end of the file. When the match sits near the end, that window
// is far SMALLER than the allowance, and the rest of the allowance is simply not spent.
//
// Measured on reports/2026-07-22-convert-to-bare-repos-complete.md, the document that
// records GitCote's conversion to bare repositories: 11,166 characters, hit offset line
// 179 of 191, window **504 characters** — its §7 Commit trailer. The documents it corrects
// are shorter, arrive whole, and quote `PlainInit(projPath, false)` at repo.go:96. Across
// that context the model saw `false` five times and `true` zero times and answered
// non-bare (5ce0601 §5). The report's own statement of the change sits at character 840,
// in its frontmatter summary, and again at 5,516 — both thousands of characters before the
// window, and the document was granted 1,500 characters of which it used 504.
//
// # What this does
//
// The matched passage is kept exactly as it was — 2026-08-01 established that reading AT
// the match is what rescues a large document, and nothing here moves it. What changes is
// the LEFTOVER: when the window does not fill the allowance, the remainder is spent on the
// document's opening, where a report states its outcome, and the gap between the two is
// stated rather than hidden.
//
// It cannot raise a document's cost: the composed text is bounded by the same
// autoReadMaxChars the window alone was bounded by. What it changes is how much of that
// bound is actually used.
//
// # Why the opening, and not more of the middle
//
// Because a document's opening is where it says what it is. In this corpus that is the
// frontmatter title and summary; in general it is the abstract, the headline, the first
// paragraph. Extending the window backwards from the match would spend the same characters
// on whatever happens to precede the match, which on the measured document is more of §6.
// The two pieces answer different questions — "what is this document" and "what did it
// match" — and the reader needs both.
//
// A silent elision is what made this invisible for a week: a reader handed the last 504
// characters of an 11,000-character report has no way to know that is what happened. The
// marker states the omission.

// autoReadElisionFmt is the marker between the opening and the matched passage. It names
// the number of lines skipped, so the reader can tell a small gap from a large one.
const autoReadElisionFmt = "… [%d lines omitted] …"

// autoReadMinLead is the smallest opening worth delivering. Below it the fragment is a
// partial title rather than a statement, and the characters are better left to the marker.
const autoReadMinLead = 120

// composeAutoRead assembles what an auto-read delivers for a document too large to show
// whole: the matched passage `span`, preceded by as much of `lead` — the document's text
// before the match — as the remaining allowance affords, with the omitted middle stated.
//
// leadLines is how many lines `lead` spans (the hit's offset). budget is the per-document
// cap. The result never exceeds budget.
//
// fromHead reports whether the result begins at the document's first line, which is what
// lets the caller skip the separate frontmatter re-read: the frontmatter is already there.
func composeAutoRead(lead, span string, leadLines, budget int) (out string, fromHead bool) {
	spare := budget - len(span)
	if spare <= 0 || leadLines <= 0 || lead == "" {
		return span, false
	}
	// Reserve the marker and the two newlines that separate the pieces.
	marker := fmt.Sprintf(autoReadElisionFmt, leadLines)
	keep := spare - len(marker) - 2
	if keep < autoReadMinLead {
		// Not enough room for an opening worth reading. If the marker alone fits, say the
		// text was cut — an unmarked excerpt is the failure this exists to prevent.
		if spare >= len(marker)+1 {
			return marker + "\n" + span, false
		}
		return span, false
	}

	// Cut the opening at a line boundary: a half line is noise, and the omitted count
	// below has to be a whole number of lines to be true.
	head := lead
	if len(head) > keep {
		head = head[:keep]
		if i := strings.LastIndexByte(head, '\n'); i >= 0 {
			head = head[:i]
		} else {
			head = "" // not even one whole line fits
		}
	}
	if len(head) < autoReadMinLead {
		if spare >= len(marker)+1 {
			return marker + "\n" + span, false
		}
		return span, false
	}

	kept := strings.Count(head, "\n") + 1
	if kept >= leadLines {
		// The opening reaches the match: the delivery is contiguous and nothing is
		// omitted, so no marker is warranted.
		return head + "\n" + span, true
	}
	return head + "\n" + fmt.Sprintf(autoReadElisionFmt, leadLines-kept) + "\n" + span, true
}
