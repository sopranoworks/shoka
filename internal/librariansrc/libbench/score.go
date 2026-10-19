package libbench

import (
	"strings"
)

// The chat-template leak question — at every width — is pkg/librarian/chatleak's, as of
// 2026-08-28.
//
// Two declarations stood here. `controlTokenRe` was a character-for-character copy of
// loop.go's, removed earlier the same day. `harmonyMarkerRe` was the bench's own harmony
// detector, and it was kept on the argument that a stripper and a detector are different
// facts: one deletes and one flags, so their widths differ and "merging them would force one
// of the two costs onto the other caller".
//
// That argument was about the two CONSEQUENCES, not about the two facts, and a width is a
// parameter. There is one catalogue of leak forms now; each form records whether it may be
// deleted; `Leaks()` reads all of them and `Strips()` reads the removable ones. The
// asymmetry the old comment defended is intact — a bracketed harmony keyword with no
// routing syntax is still flagged and still never deleted — and it is now a property of how
// one form is tagged rather than a relation between two patterns that a test has to keep
// true.
//
// `harmonyPresent` is gone with it. It was one line, and one line is what a leftover helper
// looks like: a second name for a question the type answers, available to drift the moment
// somebody gives it a slightly different body.

// The dash and quote families this package folds are textfold's, as of 2026-08-28.
//
// `isDashFamily`, `FoldDashes`, `quoteFold`, `isQuoteFamily` and `FoldQuotes` were declared
// here and are gone. Three normalizers reach the fold — `loosen` (genclassify.go),
// `lowerNorm` (rubric.go) and `normTemporal` (cases.go) — and all three now call
// `pkg/librarian/textfold` directly — and, since this commit, they do not compose the fold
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
//     Named and left three times (5c52393, 45921af, 1136f31), each time because widening it
//     rewrites what GradeAgainst measured — which is a reason to measure the widening, not a
//     reason to keep two lists.
//   - U+02BC MODIFIER LETTER APOSTROPHE was in `provenance.go`'s quote fold and not in the
//     four here. It was never named, because the four were assembled from characters counted
//     in one model's answers and nobody had counted this one.
//
// Both are merged in, the widening is measured per row in the same commit, and the argument
// for taking the longer list in each case is at textfold's isDash and quoteFold — unexported
// since 2026-08-28, because a caller that can ask "is this a dash" is a caller that decides
// for itself what to do about it, which is what three of four spellings of `corpusExt` got
// wrong. A Unicode family's membership is a Unicode question, not a record of one model's
// typography, and it is now a question nothing outside textfold can ask.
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
//     which is what 2c45ce8's ambiguity check exists to catch. Folding does not widen in
//     that direction: the only thing it newly matches is the ASCII spelling the element
//     already carries.
//
// # Why the fold exists at all, kept because it is the measurement
//
// The same defect was measured three times on this model before it was one function.
// textfold.Loose's own comment records the first: of 27 failed answerable rows, 21 named the
// planted value correctly and were marked wrong, and "the number said nothing about the
// librarian at all". `citations.go` records the second: of 25 paths marked "no such document
// in this project", 25 were documents that run had itself read. The third is
// mmlu-multifact's `oom` on 2026-08-27, scored false against an answer that says
// "out‑of‑memory crashes" — reports/2026-08-27-the-twelve-with-the-reranker.md §5.1. An
// element that would need a fourth spelling to survive a typographic convention is a
// normalizer problem, so this is the normalizer and no alternative was added anywhere.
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

// The `Element` helper that used to live here is gone (2026-08-26). It recorded a
// substring verdict into a Details map and returned it, which meant every element a
// rubric asked was written inline in a Grade method and could not be asked of anything
// except an answer — so no element had ever been run over the CORPUS it grades, and two
// of `mmlu-multifact`'s were satisfied by a document the case is not about. Elements are
// declared as values now (rubric.go) and applied by Rubric.Apply; leaving the old helper
// exported would leave the shape that produced the defect available to the next case.
