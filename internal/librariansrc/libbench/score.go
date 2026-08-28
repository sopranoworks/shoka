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
// `normTemporal` (cases.go) go through FoldDashes below — see FoldDashes.
//
// The six are the ones `loosen` folds, and GradeAgainst's rows are graded by them.
// It is one
// short of the seven that `pkg/librarian/citations.go`'s unicodeDash folds: U+2015
// HORIZONTAL BAR is in that list and not in this one. The difference is not a decision —
// it is two lists written separately in two modules — and it is left alone here
// because widening this one silently changes what GradeAgainst measures.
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
// One defect takes several forms on this model when each caller folds for itself: answers
// that name the planted value correctly are marked wrong (`loosen`), paths to documents
// the run had itself read are marked "no such document in this project"
// (`pkg/librarian/citations.go`'s unicodeDash), and mmlu-multifact's `oom` is
// scored false against an answer that says "out‑of‑memory crashes". An element that
// would need another spelling to survive a typographic convention is a normalizer
// problem, so this is the normalizer and not one more alternative.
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
//     which is what 310ff99's ambiguity check exists to catch. The dash fold does not widen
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

// quoteFold is the ONE table of the quote family and what each member folds TO. It is
// two mappings and not one, which is why this is a lookup rather than a predicate like
// isDashFamily's: the single quotes fold to an ASCII apostrophe and the double quotes to
// an ASCII quotation mark, and a family that folded both to the same character would make
// "i'm" and 'i"m' the same string.
//
// # It folds to a character, never to nothing
//
// `loosen` DROPS quotes, because it is comparing transcriptions of an opaque identifier and
// a quote inside one is noise. A rubric alternative is prose: "i'm ready to help" carries an
// apostrophe deliberately, and an element that dropped it would start matching "im ready to
// help", which is not a spelling of anything. So U+2019 becomes ASCII ' and the alternative
// keeps its apostrophe.
//
// # Which runes, and the evidence for each
//
// The first three are measured. **U+2018 is not**, and it is here on a pairing argument
// rather than an observation: it is the opening half of U+2019's pair, the substitution
// that emits ’ for a closing single quote emits ‘ for the opening one, and a fold that took
// one and not the other would turn `'a phrase'` into `'a phrase'` with one ASCII quote and
// one curly. That is stated rather than hidden, because it is the one rune in either family
// here that no measurement supports.
//
// # What is deliberately NOT in it
//
// U+2032 PRIME, U+2033 DOUBLE PRIME and U+2035 REVERSED PRIME: **zero in the model's
// answers and zero in the corpora**, and prime is not a quote — it is a derivative, a foot
// and a minute. Folding it to an apostrophe on the strength of its shape would be a
// guess, and it would fire inside mathematical text,
// which is what a third of the MMLU haystack is.
//
// TestFoldQuotesFoldsTheFamilyAndNothingElse pins every one of those exclusions by name, so
// the boundary is a thing the suite states rather than a thing nobody knows about.
func quoteFold(r rune) (rune, bool) {
	switch r {
	case '‘', '’': // U+2018, U+2019
		return '\'', true
	case '“', '”': // U+201C, U+201D
		return '"', true
	}
	return 0, false
}

// isQuoteFamily reports whether r is one of the quote characters a model types where prose
// has an ASCII apostrophe or quotation mark. It is quoteFold's domain, spelled as a
// predicate so it reads beside isDashFamily.
func isQuoteFamily(r rune) bool { _, ok := quoteFold(r); return ok }

// FoldQuotes maps every member of the quote family to its ASCII spelling and leaves
// everything else alone.
//
// It is the third of the normalizers' folds, after NormalizeSpaces (U+202F, because this
// model emits narrow no-break spaces) and FoldDashes (U+2011, because it emits non-breaking
// hyphens). This one is for U+2019, because it emits a curly apostrophe — and the element
// that found it is a NEGATED one, which is why it matters more than its count suggests.
//
// # The shape, for the third time
//
// `synthesis-6doc`'s `not_filler` is a FormLacks over "i'm ready to help" with an ASCII
// apostrophe. A model that writes "I’m ready to help" does not match it, and because the
// element is negated **a miss reads as a pass**: the filler answer the element exists to
// catch is graded as an answer that is not filler. That is normTemporal's shape exactly,
// closed there for the dash family, and declinedPhrase's — where "couldn't find"
// and "can't find" are how a refusal is written, and a miss there marks a correct refusal
// WRONG. Two polarities of one defect, from one unfolded character.
//
// What it does NOT do is `loosen`'s drop set, for the reason FoldDashes gives: `loosen` is
// applied to both sides of its comparison and a Rubric normalizes only one.
func FoldQuotes(s string) string {
	return strings.Map(func(r rune) rune {
		if f, ok := quoteFold(r); ok {
			return f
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

// There is deliberately no `Element` helper here that records a substring verdict into a
// Details map and returns it. With one, every element a rubric asks is written inline in a
// Grade method and cannot be asked of anything except an answer — so no element can be run
// over the CORPUS it grades, and an element satisfied by a document the case is not about
// goes unnoticed. Elements are declared as values (rubric.go) and applied by Rubric.Apply.
