package libbench

import (
	"regexp"
	"strings"
	"unicode"
)

// The control-token question is librarian.LeaksControlToken, called at each site.
//
// There is no second `regexp.MustCompile("<\\|[^|]*\\|>")` here, character for character the
// same as loop.go's: a copy whose comment says it is a copy is
// still a copy. There is no local alias either: an alias is a second name, and one
// re-pointed elsewhere would be noticed by nothing.

// harmonyMarkerRe is the bench's harmony detector, and it STAYS separate from the
// librarian's stripper. The two are different facts, and this is what each is.
//
//   - loop.go's harmonyArtifactRes answers "what may be DELETED from an answer". It is
//     deliberately narrow: its bracket arm fires only on prose-impossible routing syntax
//     (`to=functions`, a `<|…|>` token, a bare `functions.<tool>` reference), because the
//     strip runs unconditionally on every model's output and "[analysis of the tradeoffs]"
//     is ordinary English that must survive.
//   - This one answers "should a human be told a leak may have happened". Its bracket arm
//     fires on a bracketed harmony KEYWORD with no routing syntax at all — the form the
//     stripper leaves alone on purpose. Flagging costs a false alarm; deleting costs
//     content.
//
// That is not a difference a parameter expresses; it is two thresholds for two consequences,
// and merging them would force one of the two costs onto the other caller. What CAN drift is
// the relation between them — the detector must flag everything the stripper strips, or a
// gate would pass an answer the product had silently cut material out of — so that relation
// is asserted by TestTheBenchFlagsEverythingTheLibrarianStrips rather than assumed.
//
// It must NOT match legit 【path†Lx-Ly】 citations, so the bracket arm requires a harmony
// keyword, not any bracket.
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

// The dash and quote families this package folds are textfold's.
//
// `isDashFamily`, `FoldDashes`, `quoteFold`, `isQuoteFamily` and `FoldQuotes` are not
// declared here. Three normalizers reach the fold — `loosen` (genclassify.go),
// `lowerNorm` (rubric.go) and `normTemporal` (cases.go) — and all three call
// `pkg/librarian/textfold` directly. NormalizeSpaces above stays here: it is not a Unicode
// family, it is "every space becomes an ASCII one", and no second copy of it exists.
//
// # Two runes joined the families in the move, and both change what this package grades
//
// The lists here were SHORTER than `pkg/librarian`'s, in both families, and neither
// difference was a decision:
//
//   - U+2015 HORIZONTAL BAR was in `citations.go`'s seven dashes and not in the six here.
//   - U+02BC MODIFIER LETTER APOSTROPHE was in `provenance.go`'s quote fold and not in the
//     four here.
//
// Both are merged in, and the argument
// for taking the longer list in each case is at textfold.IsDash and textfold.QuoteFold: a
// Unicode family's membership is a Unicode question, not a record of one model's typography.
//
// # What the fold still does NOT do, because that part was a decision
//
// It drops nothing. `loosen` folds AND drops every space, tab, newline, asterisk,
// underscore, backtick and quote; the rubric normalizers keep their whitespace exactly as it
// was. Two reasons, the first structural:
//
//   - `loosen` is applied to BOTH sides of its comparison — strings.Contains(loosen(answer),
//     loosen(value)) — so dropping spaces from the answer is matched by dropping them from
//     the wanted string. A Rubric normalizes ONE side: an element's alternatives are string
//     literals in cases.go and are never normalized. Drop spaces here and "out of memory",
//     "rolled back", "new implementation", "priority queue", "phase 2" and "code review"
//     stop matching anything at all.
//   - Dropping markdown and quotes WIDENS what an element accepts, across markup it cannot
//     see today. A wider element can be satisfied by a document it is not the subject of,
//     which is what 310ff99's ambiguity check exists to catch. Folding does not widen in
//     that direction: the only thing it newly matches is the ASCII spelling the element
//     already carries.
//
// # Why the fold exists at all, kept because it is the measurement
//
// One defect takes several forms on this model when each caller folds for itself: answers
// that name the planted value correctly are marked wrong (`loosen`), paths to documents
// the run had itself read are marked "no such document in this project"
// (`citations.go`), and mmlu-multifact's `oom` is scored false against an answer that says
// "out‑of‑memory crashes". An element that would need another spelling to survive a
// typographic convention is a normalizer problem, so this is the normalizer and not one
// more alternative.
//
// The quote half has the same shape one polarity worse: `synthesis-6doc`'s `not_filler` is a
// FormLacks over "i'm ready to help", so a model writing "I’m ready to help" MISSES it and a
// miss in a negated element reads as a PASS. `declinedPhrase`'s "couldn't find" is the other
// polarity — a miss there marks a correct refusal WRONG.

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
