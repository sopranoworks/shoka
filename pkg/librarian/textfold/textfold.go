// Package textfold holds the ONE declaration of the Unicode characters a model
// substitutes for ASCII, what each of them folds to, and every question this repository
// asks that depends on knowing it.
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
// (`citations.go` and `provenance.go` are gone: the citation check and the provenance marking
// went when ask_the_librarian stopped composing answers, 2026-10. What calls this package
// now is the archlint rule below and one diagnostic.)
//
// The two `libbench` lists were written without seeing the two `librarian` ones,
// because a module boundary sat between them. That boundary is not a reason for two
// declarations — `pkg/reqtrace` and `pkg/doctime` settled that — and the copies
// disagreed, which is the whole argument: see the two paragraphs at isDash and
// quoteFold, each of which is a rune one half of this repository folded and the other
// half did not.
//
// # Why NOTHING here is a predicate any more
//
// Giving the four lists one declaration was not enough, and the reason is on record.
// Between 2026-08-28's first sweep and this one the package exported seven pieces —
// IsDash, IsQuote, QuoteFold, FoldRune, Dashes, Quotes, Both — and a caller chose which
// combination to apply. That is exactly how the defect the sweep was fixing had
// happened: `corpusExt` was written out four times, and ONE of the four folded the
// dashes while three did not. Nobody disagreed. Folding was a step a caller could
// forget, and three forgot.
//
// So the data is private. There is no exported rune, no exported table, no exported
// predicate and no exported per-rune fold; a caller cannot ask "is this a dash" and then
// decide what to do about it, because deciding what to do about it is the decision that
// was made differently in four places. What is exported is the questions:
//
//   - Norm — text normalized for a comparison, at one of two strengths. Its Contains
//     folds the NEEDLE with the same normalizer that produced the haystack, so a raw
//     string cannot be compared against a folded one at all.
//   - Quotation — a piece of an answer, folded for comparison against a document it
//     claims to reproduce.
//
// Path and Prose (a written path with its extension; text read as a place where paths may
// have been written) were here until 2026-10-21. Their only caller was the citation check,
// which cut path-shaped tokens out of an answer; the answer now cites by marker and no
// name is cut out of it (pkg/librarian/references.go).
//
// They are two types and not one because a type gathers what belongs together: Within is
// nonsense on a loosened answer, and a single type carrying both would be a bag whose
// methods are valid for one constructor each.
//
// # Membership is a Unicode question
//
// It is NOT a record of one deployment's model's typography. A family assembled from
// counts is a family that gets a new member every time a different model is asked, and
// the lists that preceded this package diverged exactly because each was drawn from what its author had
// seen fail. What belongs here is what Unicode says is a dash and what Unicode says is
// an apostrophe or a quotation mark — so that a rune nobody has observed yet is already
// handled when it arrives, and so that the list is checkable against something other
// than a memory.
package textfold

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// isDash reports whether r is one of the Unicode dash characters a model may type where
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
func isDash(r rune) bool {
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

// quoteFold reports whether r is one of the quote characters a model types where ASCII
// has an apostrophe or a quotation mark, and returns what it folds TO.
//
// It is a lookup and not a predicate because the family has two targets: the single
// quotes fold to ASCII `'` and the doubles to ASCII `"`. A family that folded both to
// one character would make `i'm` and `i"m` the same string.
//
// # It folds to a character, never to nothing
//
// A caller that wants the character GONE drops it afterwards — the loose normalizer does
// exactly that, because it compares transcriptions of opaque identifiers and a quote
// inside one is noise. Prose is the other case: `i'm ready to help` carries an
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
// TestTheQuoteFamilyIsWhatItIsAndNothingElse pins every one of those exclusions by name.
func quoteFold(r rune) (rune, bool) {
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

// foldRune maps one character a model may have typeset differently to the ASCII form a
// document holds, and leaves everything else alone.
func foldRune(r rune) rune {
	if isDash(r) {
		return '-'
	}
	if f, ok := quoteFold(r); ok {
		return f
	}
	return r
}

// foldBoth folds both families over a string. It is one pass and not two because no rune
// is in both families — TestBothIsTheTwoFoldsInOnePass asserts that rather than assuming
// it.
func foldBoth(s string) string { return strings.Map(foldRune, s) }

// isQuote reports whether r is in quoteFold's domain. It is spelled as a predicate so it
// reads beside isDash at a call site that only needs the question.
func isQuote(r rune) bool { _, ok := quoteFold(r); return ok }

// foldQuotes folds the quote family alone.
func foldQuotes(s string) string {
	if !strings.ContainsFunc(s, isQuote) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if f, ok := quoteFold(r); ok {
			return f
		}
		return r
	}, s)
}

// foldDashes folds the dash family alone. The scan-first guard was `asciiDashes`', kept
// because the overwhelming majority of strings passed through it hold no dash at all and
// strings.Map allocates.
func foldDashes(s string) string {
	if !strings.ContainsFunc(s, isDash) {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isDash(r) {
			return '-'
		}
		return r
	}, s)
}

// foldSpaces replaces every Unicode whitespace rune (U+202F, U+00A0, …) with an ASCII
// space, so keyword matching works regardless of the model's output encoding — gpt-oss
// emits U+202F NARROW NO-BREAK SPACE inside dates.
//
// It came from `libbench.NormalizeSpaces`, whose own comment said it stayed there
// because "it is not a Unicode family, it is every space becomes an ASCII one". True of
// what it is, wrong about where it goes: it is the third thing the comparison
// normalizers had to remember to apply, and remembering was the defect.
func foldSpaces(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, s)
}

// --- Norm: text normalized for a comparison -----------------------------------------

// Norm is text reduced to the form a comparison should happen in.
//
// # Why the needle is folded by the haystack
//
// Contains takes the RAW alternatives and normalizes each of them with the normalizer
// that produced this value. That is the mechanism that makes forgetting impossible
// rather than merely unlikely: there is no way to compare an unfolded needle against a
// folded haystack, and no way to compare two values folded by different normalizers,
// because a caller never holds a normalizer — it holds a normalized value, and the value
// carries how it was made.
//
// The zero Norm is empty text with no normalizer, and Contains on it is false for
// everything. It is not reachable from outside the package: the only ways in are Lower
// and Loose.
type Norm struct {
	s    string
	norm func(string) string
}

// Lower is the normalizer the bench's rubric elements graded under (the rubrics went with
// prose grading, 2026-10; what follows records why the fold exists): one ASCII space for
// every Unicode space, one ASCII hyphen for every Unicode dash, one ASCII apostrophe or
// quotation mark for every curly one, and lower case.
//
// The fold joined it on 2026-08-28. Without it, no hyphenated alternative in any rubric
// could match this model's output — `oom`'s "out-of-memory", `revert`'s "score-ranked",
// `reimpl`'s "re-implement" and "memory-optimised", every ISO date — because gpt-oss
// types compound words, identifiers and dates with U+2011 NON-BREAKING HYPHEN. Measured
// in reports/2026-08-27-the-twelve-with-the-reranker.md §5.1, where mmlu-multifact's
// `oom` scored false against an answer that says "out‑of‑memory crashes (memory usage >
// 4 GB)".
//
// The quote half joined it the same day, for the same reason one character over: this
// model writes "Fuigo’s" and "I’m" with U+2019 RIGHT SINGLE QUOTATION MARK. Two
// predicates in the bench carry an ASCII apostrophe and both are reached from here —
// `not_filler`'s "i'm ready to help", where a miss reads as a PASS on filler, and
// `declinedPhrase`'s "couldn't find" / "can't find", where a miss marks a correct
// refusal WRONG (both predicates have since been removed).
//
// It KEEPS its whitespace and its markup, and that is a decision rather than an
// omission: see Loose.
func Lower(s string) Norm { return Norm{s: lowerNorm(s), norm: lowerNorm} }

func lowerNorm(s string) string { return strings.ToLower(foldBoth(foldSpaces(s))) }

// Loose is the LENIENT normalizer, for comparing transcriptions of opaque identifiers:
// Lower, and then every space, tab, newline, asterisk, underscore, backtick and quote
// dropped outright.
//
// Removing every space is what makes "siala- 8978" and "siala -8978" compare equal to
// "siala-8978"; it cannot create a false match against a corpus of invented tokens,
// because such a value carries a numeric tail that no vocabulary word has.
//
// # Why Lower does not drop, and this does
//
// Two reasons, the first structural. This normalizer is applied to BOTH sides of its
// comparison, so dropping spaces from the answer is matched by dropping them from the
// wanted string. Lower normalizes ONE side: a rubric element's alternatives are string
// literals in the bench's case files. Drop spaces there and "out of memory", "rolled
// back", "new implementation", "priority queue", "phase 2" and "code review" stop
// matching anything at all.
//
// Second, dropping markdown and quotes WIDENS what an element accepts, across markup it
// cannot see today, and a wider element can be satisfied by a document it is not the
// subject of. Folding does not widen in that direction: the only thing it newly matches
// is the ASCII spelling the element already carries.
//
// # Folded and THEN dropped, not dropped directly
//
// The result is identical either way — ‘ and ’ fold to ASCII ', “ and ” to ASCII ", and
// all four of those are in the drop set. What the ordering buys is that there is still
// exactly ONE declaration of which runes are in the quote family. Adding '‘' and '’' to
// the drop list would have been a second copy of half that table, sitting where nothing
// says why each rune is in it, and the way three commits found each other is that the
// copies disagreed.
func Loose(s string) Norm { return Norm{s: looseNorm(s), norm: looseNorm} }

func looseNorm(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range lowerNorm(s) {
		switch r {
		case ' ', '\t', '\n', '\r', '*', '_', '`', '"', '\'':
			// dropped
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// String is the normalized text.
//
// It exists because two callers need the string itself and not a comparison: the bench's
// temporal normalizer runs a replacer over it, and its rubric hands it to element
// predicates that were written against a string. Both are named in
// reports/2026-08-28-encapsulate-them.md as the seam this type does not close.
func (n Norm) String() string { return n.s }

// Contains reports whether the normalized text carries any of the alternatives, each
// normalized the same way this value was.
//
// An empty alternative is never contained. strings.Contains says every string contains
// "", which as a grading answer means "the answer stated a value that does not exist" —
// the guard used to sit in the bench's valueStated, one caller up, where the next caller
// would not have had it.
func (n Norm) Contains(alternatives ...string) bool {
	if n.norm == nil {
		return false
	}
	for _, alt := range alternatives {
		if alt == "" {
			continue
		}
		if want := n.norm(alt); want != "" && strings.Contains(n.s, want) {
			return true
		}
	}
	return false
}

// --- Quotation: an answer's words, compared against a document ----------------------

// Quotation is a piece of an answer, folded for comparison against a document it claims
// to reproduce: whitespace runs to one space, the typographic dashes and quotes to their
// ASCII forms, and nothing else touched — no case folding, no stemming, no word removal,
// because a quotation that differs in a WORD is not a quotation.
//
// Nothing outside this package's tests calls Quoted now: its caller was the provenance
// marking of an answer, removed with the composing loop (2026-10).
//
// The measured case had U+202F NARROW NO-BREAK SPACE inside a date, U+2019 for an
// apostrophe, and a paragraph break rendered as one space, against a document holding
// ASCII throughout. None of those is a difference in what was said.
type Quotation struct{ s string }

// Quoted folds a window of an answer for that comparison. It answers the empty string
// for text that is only whitespace, which Within then never matches.
func Quoted(s string) Quotation {
	if strings.TrimSpace(s) == "" {
		return Quotation{}
	}
	return Quotation{s: strings.Join(strings.Fields(foldBoth(s)), " ")}
}

// String is the folded window.
func (q Quotation) String() string { return q.s }

// Within reports whether the document said what the answer says it said.
//
// # Why the DOCUMENT is never folded
//
// Only the window is. Folding both sides and calling strings.Contains was the obvious
// shape and it was measured: it re-derived the folded form of every served body once per
// occurrence, which on a ten-document transcript with a handful of citations more than
// doubled the allocations of the whole check. That is the defect the provenance object
// exists to remove, one scope down — a fact computed again because nothing carried it —
// and the answer is not to carry it either. This reads the document AS IT IS and folds
// as it walks, so nothing is derived and nothing is retained.
//
// Every folded-rune boundary in the document is a candidate start, which is what lets a
// match begin in the middle without the document's own leading whitespace having to line
// up.
func (q Quotation) Within(document string) bool {
	if q.s == "" {
		return false
	}
	w0, _ := foldedRuneAt(q.s, 0)
	for i := 0; i < len(document); {
		r, next := foldedRuneAt(document, i)
		if r == w0 && matchFoldedFrom(document, i, q.s) {
			return true
		}
		i = next
	}
	return false
}

// foldedRuneAt returns the folded rune beginning at i and the byte index just past what
// it consumed. A whitespace RUN of any length is one ' ', which is what makes a
// paragraph break in a document and a single space in an answer the same thing.
func foldedRuneAt(s string, i int) (rune, int) {
	r, w := utf8.DecodeRuneInString(s[i:])
	if !unicode.IsSpace(r) {
		return foldRune(r), i + w
	}
	j := i + w
	for j < len(s) {
		r2, w2 := utf8.DecodeRuneInString(s[j:])
		if !unicode.IsSpace(r2) {
			break
		}
		j += w2
	}
	return ' ', j
}

// matchFoldedFrom walks s from i and want from 0 together, folding both as it goes.
func matchFoldedFrom(s string, i int, want string) bool {
	for j := 0; j < len(want); {
		if i >= len(s) {
			return false
		}
		wr, wnext := foldedRuneAt(want, j)
		r, next := foldedRuneAt(s, i)
		if r != wr {
			return false
		}
		i, j = next, wnext
	}
	return true
}
