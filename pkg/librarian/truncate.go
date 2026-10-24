package librarian

import (
	"fmt"
	"unicode/utf8"
)

// TruncationMarker is appended to material cut by TruncateToChars. It is inline
// and visible to the model on purpose: an answer built from truncated input must
// not be indistinguishable from one built from the whole.
const TruncationMarker = "\n[… truncated %d chars …]"

// TruncateToChars bounds s to at most maxChars characters and returns the result
// with the number of characters dropped. It is the character-level primitive the
// admission path needs and that the chunking layer deliberately does not provide:
// internal/chunking's subSplit stops at newline boundaries and keeps an
// over-budget single line whole ("Keep it whole rather than lose it"), which is
// correct for INDEXING — where a chunk is a unit of retrieval, not of context —
// and unusable for admission, where the piece must fit or the query fails.
//
// It is the answer to the irreducible case of a chunk larger than the entire
// budget, where no sub-split boundary exists: no headings, no paragraphs,
// possibly no newlines. Refusing would lose the document entirely; summarising it
// first requires feeding the model the very thing that does not fit. Truncating
// preserves the beginning and is honest about the loss.
//
// The cut is made on a RUNE boundary, never mid-character, so the result is always
// valid UTF-8. Byte-level truncation of multi-byte text produces replacement
// characters and, in a JSON tool result, can produce an invalid encoding.
//
// maxChars <= 0 drops everything and reports the full length.
func TruncateToChars(s string, maxChars int) (string, int) {
	n := utf8.RuneCountInString(s)
	if maxChars >= n {
		return s, 0
	}
	if maxChars <= 0 {
		return "", n
	}
	// Walk to the maxChars'th rune boundary.
	cut := len(s)
	count := 0
	for i := range s {
		if count == maxChars {
			cut = i
			break
		}
		count++
	}
	dropped := n - maxChars
	return s[:cut] + fmt.Sprintf(TruncationMarker, dropped), dropped
}
