package libbench

import (
	"regexp"
	"strings"
	"unicode"
)

// controlTokenRe matches leaked chat-template control tokens (e.g. <|end|>) — the
// same pattern the gate tests and the librarian's own strip use.
var controlTokenRe = regexp.MustCompile(`<\|[^|]*\|>`)

// harmonyMarkerRe flags a leaked gpt-oss harmony commentary/analysis channel or
// tool-routing artifact in ANY delimiter form — a <|channel|> token, a bracketed
// harmony keyword, or the to=functions routing syntax. It must NOT match legit
// 【path†Lx-Ly】 citations, so the bracket arm requires a harmony keyword, not any
// bracket. Mirrors the librarian's own leak signature (loop.go harmonyArtifactRes).
var harmonyMarkerRe = regexp.MustCompile(`<\|channel\|>|to=functions\.|[【\[]\s*(?:commentary|analysis|functions\.(?:search|read|list))`)

// harmonyPresent reports whether s carries a gpt-oss harmony leak artifact.
func harmonyPresent(s string) bool { return harmonyMarkerRe.MatchString(s) }

// NormalizeSpaces replaces every Unicode whitespace rune (U+202F, U+00A0, …) with
// an ASCII space so keyword matching works regardless of the model's output
// encoding (gpt-oss emits U+202F narrow no-break spaces).
func NormalizeSpaces(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
}

// isDashFamily reports whether r is one of the Unicode dash characters a model types
// where a compound word, an identifier or a date has an ASCII hyphen.
//
// It is the ONE declaration of that family in this package, and three normalizers reach
// it: `loosen` (genclassify.go) switches on it directly, and `lowerNorm` (rubric.go) and
// `normTemporal` (cases.go) go through FoldDashes below. Before 2026-08-28 `loosen` held
// the only copy, inline, and the other two folded nothing — see FoldDashes.
//
// The six are the ones `loosen` has folded since 2026-08-09 and the list is unchanged, so
// that GradeAgainst's rows are graded by exactly what they were graded by then. It is one
// short of the seven that `pkg/librarian/citations.go`'s unicodeDash folds: U+2015
// HORIZONTAL BAR is in that list and not in this one. The difference is not a decision —
// it is two lists written a fortnight apart in two modules — and it is left alone here
// because widening this one silently rewrites what GradeAgainst measured.
func isDashFamily(r rune) bool {
	switch r {
	case '‐', // U+2010 HYPHEN
		'‑', // U+2011 NON-BREAKING HYPHEN
		'‒', // U+2012 FIGURE DASH
		'–', // U+2013 EN DASH
		'—', // U+2014 EM DASH
		'−': // U+2212 MINUS SIGN
		return true
	}
	return false
}

// FoldDashes maps every member of the dash family to an ASCII hyphen and leaves
// everything else alone.
//
// It is the sibling of NormalizeSpaces and exists for the same reason: a rubric element is
// a list of ASCII spellings, and a model does not type ASCII. NormalizeSpaces was written
// for U+202F because gpt-oss emits narrow no-break spaces; this is written for U+2011
// because the same model emits non-breaking hyphens inside compound words, identifiers and
// dates — "out‑of‑memory", "score‑ranked", "2026‑07‑06".
//
// # Why this is a fold and not more alternatives
//
// The same defect has now been measured three times on this model, and twice it was fixed
// locally by the code that hit it. `loosen`'s own comment records the first: of 27 failed
// answerable rows, 21 named the planted value correctly and were marked wrong, and "the
// number said nothing about the librarian at all". `pkg/librarian/citations.go`'s
// unicodeDash records the second: of 25 paths marked "no such document in this project",
// 25 were documents that run had itself read. The third is mmlu-multifact's `oom` on
// 2026-08-27, scored false against an answer that says "out‑of‑memory crashes" —
// reports/2026-08-27-the-twelve-with-the-reranker.md §5.1. An element that would need a
// fourth spelling to survive a typographic convention is a normalizer problem, so this is
// the normalizer and no alternative was added anywhere.
//
// # What it does NOT do, and that is the decision
//
// `loosen` folds the dashes AND drops every space, tab, newline, asterisk, underscore,
// backtick and quote. FoldDashes drops nothing, and the normalizers calling it keep their
// whitespace handling exactly as it was. Two reasons, and the first is structural:
//
//   - `loosen` is applied to BOTH sides of its comparison — strings.Contains(loosen(answer),
//     loosen(value)) — so dropping spaces from the answer is matched by dropping them from
//     the wanted string. A Rubric normalizes ONE side: an element's alternatives are string
//     literals in cases.go and are never normalized. Drop spaces here and "out of memory",
//     "rolled back", "new implementation", "priority queue", "phase 2" and "code review"
//     stop matching anything at all, because the text would no longer hold the spaces those
//     literals do.
//   - Dropping markdown and quotes WIDENS what an element accepts, across markup it cannot
//     see today. A wider element can be satisfied by a document it is not the subject of,
//     which is what 2c45ce8's ambiguity check exists to catch. The dash fold does not widen
//     in that direction: the only thing it newly matches is the ASCII spelling the element
//     already carries.
func FoldDashes(s string) string {
	return strings.Map(func(r rune) rune {
		if isDashFamily(r) {
			return '-'
		}
		return r
	}, s)
}

// ContainsAny reports whether s contains any of the alternatives.
func ContainsAny(s string, alternatives ...string) bool {
	for _, alt := range alternatives {
		if strings.Contains(s, alt) {
			return true
		}
	}
	return false
}

// The `Element` helper that used to live here is gone (2026-08-26). It recorded a
// substring verdict into a Details map and returned it, which meant every element a
// rubric asked was written inline in a Grade method and could not be asked of anything
// except an answer — so no element had ever been run over the CORPUS it grades, and two
// of `mmlu-multifact`'s were satisfied by a document the case is not about. Elements are
// declared as values now (rubric.go) and applied by Rubric.Apply; leaving the old helper
// exported would leave the shape that produced the defect available to the next case.
