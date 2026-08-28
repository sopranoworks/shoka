package libbench

import (
	"strings"
)

// The chat-template leak question — at every width — is pkg/librarian/chatleak's.
//
// Neither a control-token pattern nor a harmony detector is declared here. A stripper and a
// detector have different consumers: one deletes and one flags, so their widths differ.
//
// That difference is between two CONSEQUENCES, not between two facts, and a width is a
// parameter. There is one catalogue of leak forms; each form records whether it may be
// deleted; `Leaks()` reads all of them and `Strips()` reads the removable ones. So a
// bracketed harmony keyword with no routing syntax is flagged and never deleted, and that
// is a property of how one form is tagged rather than a relation between two patterns
// that a test has to keep true.
//
// `harmonyPresent` is gone with it. It was one line, and one line is what a leftover helper
// looks like: a second name for a question the type answers, available to drift the moment
// somebody gives it a slightly different body.

// The dash and quote families this package folds are textfold's.
//
// `isDashFamily`, `FoldDashes`, `quoteFold`, `isQuoteFamily` and `FoldQuotes` are not
// declared here. Three normalizers reach the fold — `loosen` (genclassify.go),
// `lowerNorm` (rubric.go) and `normTemporal` (cases.go) — and all three call
// `pkg/librarian/textfold` directly. They do not compose the fold
// at all: they ask textfold.Lower or textfold.Loose for a normalized value.
//
// `NormalizeSpaces` went with them. Its own comment said it stayed here because "it is not a
// Unicode family, it is every space becomes an ASCII one" — true of what it is, and wrong
// about where it goes. It was the third thing every comparison normalizer had to remember to
// apply, and remembering was the defect.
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
// for taking the longer list in each case is at textfold's isDash and quoteFold — unexported,
// because a caller that can ask "is this a dash" is a caller that decides
// for itself what to do about it, which is how separate spellings of one question drift
// apart. A Unicode family's membership is a Unicode question, not a record of one model's
// typography, and it is a question nothing outside textfold can ask.
//
// # What the fold still does NOT do, because that part was a decision
//
// It drops nothing. textfold.Loose folds AND drops every space, tab, newline, asterisk,
// underscore, backtick and quote; the rubric normalizers (textfold.Lower) keep their
// whitespace exactly as it was. Two reasons, the first structural:
//
//   - textfold.Loose is applied to BOTH sides of its comparison — Loose(answer).Contains(value),
//     which folds the needle with the normalizer that produced the haystack — so dropping
//     spaces from the answer is matched by dropping them from the wanted string. A Rubric
//     normalizes ONE side: an element's alternatives are string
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
// that name the planted value correctly are marked wrong (textfold.Loose), paths to
// documents the run had itself read are marked "no such document in this project"
// (`citations.go`), and mmlu-multifact's `oom` is scored false against an answer that says
// "out‑of‑memory crashes". An
// element that would need another spelling to survive a typographic convention is a
// normalizer problem, so this is the normalizer and not one more alternative.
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
