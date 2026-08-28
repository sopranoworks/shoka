// Package textfold holds the ONE declaration of the Unicode characters a model
// substitutes for ASCII, and what each of them folds to.
//
// # Why it is a package and not a function in the package that needed it
//
// It existed four times before it existed once, in two modules, and every copy was
// found by accident while fixing the previous one:
//
//   - `pkg/librarian/citations.go`'s `unicodeDash` — seven dashes, written when a
//     correct citation typed with U+2011 was reported as a fabrication: of 25 paths
//     marked "no such document in this project", 25 were documents that run had itself
//     read.
//   - `pkg/librarian/provenance.go`'s `foldRune` — the same dashes plus the quotes,
//     written so "the folding done to a window and the folding done while walking a
//     document cannot drift". One definition, for two call sites, in one file.
//   - `internal/librariansrc/libbench`'s `isDashFamily` — SIX dashes, extracted on
//     2026-08-28 from `loosen`, where the list had been inline since 2026-08-09.
//   - the same package's `quoteFold` — FOUR quotes, added later the same day.
//
// The two `libbench` lists were written without seeing the two `librarian` ones,
// because a module boundary sat between them. That boundary is not a reason for two
// declarations — `pkg/reqtrace` and `pkg/doctime` settled that — and the copies
// disagreed, which is the whole argument: see the two paragraphs below, each of which
// is a rune one half of this repository folded and the other half did not.
//
// # Membership is a Unicode question
//
// It is NOT a record of one deployment's model's typography. A family assembled from
// counts is a family that gets a new member every time a different model is asked, and
// the four lists above diverged exactly because each was drawn from what its author had
// seen fail. What belongs here is what Unicode says is a dash and what Unicode says is
// an apostrophe or a quotation mark — so that a rune nobody has observed yet is already
// handled when it arrives, and so that the list is checkable against something other
// than a memory.
package textfold

import "strings"

// IsDash reports whether r is one of the Unicode dash characters a model may type where
// ASCII has a hyphen: in an identifier, a compound word, a date or a filename.
//
// # Seven, and the seventh is the merge
//
// `libbench`'s `isDashFamily` held six of these and not U+2015 HORIZONTAL BAR;
// `citations.go`'s `unicodeDash` held all seven. Three reports named the difference and
// left it, each time for the same reason — widening the bench's list rewrites what
// `GradeAgainst` measured. The seven is right and the six was wrong: U+2015 is
// General_Category Pd, it is what an em-dash renders as in several fonts, and
// `citations_test.go` already carries a case for it ("see docs/OPERATIONS.md―then
// stop"). A corpus path typed with one is a path, and a bench that did not fold it was
// the odd one out rather than the careful one.
//
// U+2212 MINUS SIGN is Sm and not Pd, and it is here anyway: it is not a dash to
// Unicode but it is what a model types for one, it is in every one of the four lists
// that preceded this package, and dropping it would be the first behaviour change this
// package made in the narrowing direction.
func IsDash(r rune) bool {
	switch r {
	case '‐', // U+2010 HYPHEN
		'‑', // U+2011 NON-BREAKING HYPHEN
		'‒', // U+2012 FIGURE DASH
		'–', // U+2013 EN DASH
		'—', // U+2014 EM DASH
		'―', // U+2015 HORIZONTAL BAR
		'−': // U+2212 MINUS SIGN
		return true
	}
	return false
}

// QuoteFold reports whether r is one of the quote characters a model types where ASCII
// has an apostrophe or a quotation mark, and returns what it folds TO.
//
// It is a lookup and not a predicate because the family has two targets: the single
// quotes fold to ASCII `'` and the doubles to ASCII `"`. A family that folded both to
// one character would make `i'm` and `i"m` the same string.
//
// # It folds to a character, never to nothing
//
// A caller that wants the character GONE drops it afterwards — `libbench`'s `loosen`
// does exactly that, because it compares transcriptions of opaque identifiers and a
// quote inside one is noise. Prose is the other case: `i'm ready to help` carries an
// apostrophe deliberately, and a fold that dropped it would start matching `im ready to
// help`, which is not a spelling of anything. Folding to the ASCII character serves
// both; dropping serves only one.
//
// # Five, and the fifth is the merge
//
// `provenance.go`'s `foldRune` held U+02BC MODIFIER LETTER APOSTROPHE and `libbench`'s
// `quoteFold` did not. U+02BC is the letter apostrophe — it is what Unicode says to use
// for the glottal stop in Hawaiian and for the enclitic in many orthographies, it is
// what several keyboards and autocorrect implementations emit, and it is
// indistinguishable from U+2019 on screen. The five is right and the four was wrong,
// for the reason the package doc gives: `libbench`'s list was assembled from characters
// that had been counted in one model's answers, and U+02BC had not been counted because
// nobody had looked.
//
// # What is deliberately NOT in it
//
// U+2032 PRIME, U+2033 DOUBLE PRIME and U+2035 REVERSED PRIME. Prime is not a quote —
// it is a derivative, a foot and a minute — and folding it on the strength of its shape
// would fire inside mathematical text, which is a large part of the corpora this
// repository benches against. Its Unicode category (Po) is the same as an apostrophe's,
// so category alone does not decide it; its NAME and its use do.
//
// U+201A/U+201B/U+201E/U+201F (the low-9 and reversed forms), U+00AB/U+00BB and
// U+2039/U+203A (guillemets) and U+FF07/U+FF02 (fullwidth) are quotation marks and are
// deliberately absent: they open and close in ways ASCII `'` and `"` do not, so folding
// them to a symmetric pair would make `»a«` and `«a»` the same string. U+00B4 ACUTE and
// U+0060 GRAVE are not quotation marks at all — one is a diacritic and one is a code
// delimiter this repository's own markdown uses.
//
// TestQuoteFoldIsTheFamilyAndNothingElse pins every one of those exclusions by name.
func QuoteFold(r rune) (rune, bool) {
	switch r {
	case '‘', // U+2018 LEFT SINGLE QUOTATION MARK
		'’', // U+2019 RIGHT SINGLE QUOTATION MARK
		'ʼ': // U+02BC MODIFIER LETTER APOSTROPHE
		return '\'', true
	case '“', // U+201C LEFT DOUBLE QUOTATION MARK
		'”': // U+201D RIGHT DOUBLE QUOTATION MARK
		return '"', true
	}
	return 0, false
}

// IsQuote reports whether r is in QuoteFold's domain. It is spelled as a predicate so it
// reads beside IsDash at a call site that only needs the question.
func IsQuote(r rune) bool { _, ok := QuoteFold(r); return ok }

// FoldRune maps one character a model may have typeset differently to the ASCII form a
// document holds, and leaves everything else alone.
func FoldRune(r rune) rune {
	if IsDash(r) {
		return '-'
	}
	if f, ok := QuoteFold(r); ok {
		return f
	}
	return r
}

// Dashes folds every member of the dash family to an ASCII hyphen and changes nothing
// else. The scan-first guard is `asciiDashes`', kept because the overwhelming majority
// of strings passed through it hold no dash at all and strings.Map allocates.
func Dashes(s string) string {
	if !strings.ContainsFunc(s, IsDash) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if IsDash(r) {
			return '-'
		}
		return r
	}, s)
}

// Quotes folds every member of the quote family to its ASCII spelling and changes
// nothing else.
func Quotes(s string) string {
	if !strings.ContainsFunc(s, IsQuote) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if f, ok := QuoteFold(r); ok {
			return f
		}
		return r
	}, s)
}

// Both folds both families. It is FoldRune over a string, and it exists because the
// callers that want one family alone are the exception: a normalizer comparing prose
// wants everything a model may have typeset differently.
func Both(s string) string {
	return strings.Map(FoldRune, s)
}
