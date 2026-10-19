package textfold

// The family pins.
//
// These moved here from `internal/librariansrc/libbench` on 2026-08-28, when the four
// declarations of two families became one. They are the pins on WHICH RUNES are in each
// family; the pins on what a particular normalizer does with the fold stayed where their
// normalizer is.
//
// Two of them assert the opposite of what they used to, and each says so at its head.

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
)

// TestTheDashFamilyIsWhatItIsAndNothingElse pins the seven, and its assertion CHANGED in the move.
//
// It was TestFoldDashesFoldsTheFamilyAndNothingElse in libbench, over six runes, and its
// header said:
//
//	pins what the fold does, including what it deliberately does not: U+2015 HORIZONTAL BAR
//	is in pkg/librarian/citations.go's list and not in this one, and that asymmetry is
//	recorded at isDashFamily rather than closed here, because widening this list changes
//	what GradeAgainst measured on 2026-08-09.
//
// Its body asserted the opposite of the first row below:
//
//	"a―b",  // U+2015 HORIZONTAL BAR — not in this package's family
//
// That was never a decision about U+2015. It was a decision to leave a difference alone
// until it could be measured, stated honestly three times, and the measurement is now in
// the commit that closed it. What was wrong was the premise underneath: that a bench's dash
// list and a citation checker's dash list are two questions. They are one question, and the
// answer is Unicode's — see IsDash.
func TestTheDashFamilyIsWhatItIsAndNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDashFamilyIsWhatItIsAndNothingElse")()
	for _, c := range []struct{ in, why string }{
		{"‐", "U+2010 HYPHEN"},
		{"‑", "U+2011 NON-BREAKING HYPHEN — the one this model actually types"},
		{"‒", "U+2012 FIGURE DASH"},
		{"–", "U+2013 EN DASH"},
		{"—", "U+2014 EM DASH"},
		{"―", "U+2015 HORIZONTAL BAR — joined the bench's list in this move"},
		{"−", "U+2212 MINUS SIGN — Sm, not Pd, and here because a model types it"},
	} {
		if !isDash([]rune(c.in)[0]) {
			t.Errorf("isDash(%q) = false, want true (%s)", c.in, c.why)
		}
		if got := foldDashes("a" + c.in + "b"); got != "a-b" {
			t.Errorf("foldDashes(%q) = %q, want %q (%s)", "a"+c.in+"b", got, "a-b", c.why)
		}
	}

	for _, c := range []struct{ in, why string }{
		{"a-b", "the ASCII hyphen it folds TO"},
		{"a⁃b", "U+2043 HYPHEN BULLET — Po, a list marker, not a dash"},
		{"a－b", "U+FF0D FULLWIDTH HYPHEN-MINUS — a fullwidth form, not what this folds"},
		{"a~b", "the ASCII tilde"},
		{"a_b", "underscore — the drop set is loosen's, not this one's"},
		{"a*b", "asterisk — likewise"},
		{"a`b", "backtick — likewise"},
		{"a\"b", "the ASCII quotation mark — the other family's target"},
		{"a b", "a space — the space fold's business, not the dash family's"},
		{"an ordinary sentence with no dashes at all", "nothing to fold"},
	} {
		if got := foldDashes(c.in); got != c.in {
			t.Errorf("foldDashes(%q) = %q, want it unchanged (%s)", c.in, got, c.why)
		}
	}
}

// TestTheQuoteFamilyIsWhatItIsAndNothingElse pins the five and every exclusion by name, and its
// assertion CHANGED in the move.
//
// It was TestFoldQuotesFoldsTheFamilyAndNothingElse in libbench, over four runes. Its
// header said:
//
//	Every exclusion is named here rather than left implicit, because the argument for
//	excluding U+2032 PRIME — zero occurrences in this model's answers and zero in the
//	downloaded corpora, and prime is a derivative and a foot, not a quote — is a
//	measurement, and a measurement nobody restates gets argued away.
//
// That reasoning stands and the prime exclusions are carried over unchanged. What was wrong
// was the INCLUSION rule it implied: the four were the runes that had been counted in one
// model's answers, and U+02BC MODIFIER LETTER APOSTROPHE was absent because nobody had
// counted it — while `pkg/librarian/provenance.go` had been folding it the whole time. A
// family assembled from counts gets a new member every time a different model is asked.
//
// The exclusions below are NOT counts. Each is a statement about what the character is.
func TestTheQuoteFamilyIsWhatItIsAndNothingElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheQuoteFamilyIsWhatItIsAndNothingElse")()
	for _, c := range []struct{ in, want, why string }{
		{"a‘b", "a'b", "U+2018 LEFT SINGLE QUOTATION MARK"},
		{"a’b", "a'b", "U+2019 RIGHT SINGLE QUOTATION MARK — the one this model types"},
		{"aʼb", "a'b", "U+02BC MODIFIER LETTER APOSTROPHE — joined the bench's list in this move"},
		{"a“b", "a\"b", "U+201C LEFT DOUBLE QUOTATION MARK"},
		{"a”b", "a\"b", "U+201D RIGHT DOUBLE QUOTATION MARK"},
	} {
		if !isQuote([]rune(c.in)[1]) {
			t.Errorf("isQuote(%q) = false, want true (%s)", c.in, c.why)
		}
		if got := foldQuotes(c.in); got != c.want {
			t.Errorf("foldQuotes(%q) = %q, want %q (%s)", c.in, got, c.want, c.why)
		}
	}

	// It folds TO a character and never to nothing: "i'm" must still match, and "im" must
	// not start matching. the loose normalizer drops quotes afterwards; the fold itself must not.
	if got := foldQuotes("I’m ready"); !strings.Contains(strings.ToLower(got), "i'm ready") {
		t.Errorf("Quotes did not preserve the apostrophe: %q", got)
	}
	if got := foldQuotes("I’m ready"); strings.Contains(strings.ToLower(got), "im ready") {
		t.Errorf("Quotes dropped the apostrophe instead of folding it: %q", got)
	}

	// Everything outside the family, by name and with the reason it is outside.
	for _, c := range []struct{ in, why string }{
		{"a'b", "the ASCII apostrophe it folds TO"},
		{"a\"b", "the ASCII quotation mark it folds TO"},
		{"a′b", "U+2032 PRIME — a derivative and a foot, not a quote; it would fire inside maths"},
		{"a″b", "U+2033 DOUBLE PRIME — an inch and a second"},
		{"a‵b", "U+2035 REVERSED PRIME"},
		{"a‚b", "U+201A SINGLE LOW-9 — opens where ASCII ' does not"},
		{"a‛b", "U+201B SINGLE HIGH-REVERSED-9 — likewise"},
		{"a„b", "U+201E DOUBLE LOW-9 — likewise"},
		{"a‟b", "U+201F DOUBLE HIGH-REVERSED-9 — likewise"},
		{"a«b", "U+00AB LEFT GUILLEMET — folding it would make »a« and «a» one string"},
		{"a»b", "U+00BB RIGHT GUILLEMET — likewise"},
		{"a‹b", "U+2039 SINGLE LEFT GUILLEMET — likewise"},
		{"a›b", "U+203A SINGLE RIGHT GUILLEMET — likewise"},
		{"a＇b", "U+FF07 FULLWIDTH APOSTROPHE — a fullwidth form is not an ASCII spelling"},
		{"a＂b", "U+FF02 FULLWIDTH QUOTATION MARK — likewise"},
		{"a´b", "U+00B4 ACUTE ACCENT — a diacritic, not a quote"},
		{"a`b", "U+0060 GRAVE ACCENT — a code delimiter this repository's own markdown uses"},
		{"an ordinary sentence", "no quotes at all"},
	} {
		if got := foldQuotes(c.in); got != c.in {
			t.Errorf("foldQuotes(%q) = %q, want it unchanged (%s)", c.in, got, c.why)
		}
		if isQuote([]rune(c.in)[1]) {
			t.Errorf("IsQuote says %q is in the family (%s)", c.in, c.why)
		}
	}
}

// TestTheTwoFoldsAreOnePass pins that Both is exactly foldQuotes(foldDashes(s)).
//
// It is what replaced FoldfoldQuotes(FoldfoldDashes(...)) at lowerNorm and normTemporal, and the
// equality holds only because no rune is in both families — which is asserted here rather
// than assumed, so that adding a rune to one family and forgetting the other cannot pass.
func TestTheTwoFoldsAreOnePass(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTwoFoldsAreOnePass")()
	for _, s := range []string{
		"", "nothing to fold",
		"out‑of‑memory", "‘quoted’ and —dashed—", "it isn’t a “bare” repo",
		"2026‑07‑06", "a―b ʼc’ “d”", "don't and don’t",
	} {
		if got, want := foldBoth(s), foldQuotes(foldDashes(s)); got != want {
			t.Errorf("foldBoth(%q) = %q, want %q", s, got, want)
		}
	}
	for r := rune(0); r < 0xFFFF; r++ {
		if isDash(r) && isQuote(r) {
			t.Errorf("U+%04X is in BOTH families; Both's single pass is then not the two folds", r)
		}
	}
}

// TestTheRuneFoldAndTheStringFoldAgree pins that the rune-at-a-time fold and the string folds
// are one rule. provenance.go walks a document rune by rune with FoldRune and folds the
// window with a string fold; if the two disagreed, a quotation would stop reproducing.
func TestTheRuneFoldAndTheStringFoldAgree(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRuneFoldAndTheStringFoldAgree")()
	for r := rune(0); r < 0xFFFF; r++ {
		var want rune
		switch {
		case isDash(r):
			want = '-'
		case isQuote(r):
			f, _ := quoteFold(r)
			want = f
		default:
			want = r
		}
		if got := foldRune(r); got != want {
			t.Fatalf("foldRune(U+%04X) = %q, want %q", r, got, want)
		}
		if got := foldBoth(string(r)); got != string(want) {
			t.Fatalf("foldBoth(U+%04X) = %q, want %q", r, got, string(want))
		}
	}
}

// --- the types ----------------------------------------------------------------------

// TestTheNeedleIsFoldedByTheHaystack is the mechanism, asserted.
//
// The defect this package exists for was never "somebody wrote the wrong runes". It was
// "somebody compared a folded string against an unfolded one", four times, three of them by
// forgetting a step. Contains takes the RAW alternative and normalizes it with the
// normalizer that produced the receiver, so there is no unfolded needle to pass and no
// second normalizer to pick.
//
// Both directions: what must match, and what must not. A comparison that matched everything
// would satisfy the first half alone — the same shape as the break that got past two
// positive assertions in the previous sweep.
func TestTheNeedleIsFoldedByTheHaystack(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheNeedleIsFoldedByTheHaystack")()
	// The answer is typed the way this model types; the alternative is the ASCII spelling
	// a case file carries.
	answer := "The revert was applied because out‑of‑memory crashes appeared on 2026‑07‑06."
	if !Lower(answer).Contains("out-of-memory") {
		t.Error("Lower: an ASCII alternative does not match a U+2011 answer; the needle was not folded")
	}
	if !Lower(answer).Contains("2026-07-06") {
		t.Error("Lower: an ASCII date does not match a U+2011 date")
	}
	if Lower(answer).Contains("in-memory cache") {
		t.Error("Lower: an alternative the answer does not carry matched anyway")
	}
	if Lower(answer).Contains("") {
		t.Error("Lower: the empty alternative is contained; every answer would state every value")
	}
	if (Norm{}).Contains("anything") {
		t.Error("the zero Norm answers true; it has no normalizer and must answer nothing")
	}

	// The loose normalizer, on the comparison that grades every generated row.
	loose := Loose("It is ‘siala‑8978’, per the record.")
	if !loose.Contains("siala-8978") {
		t.Error("Loose: a value in curly single quotes with a non-breaking hyphen is the value")
	}
	if loose.Contains("siala-8979") {
		t.Error("Loose: a value the answer does not state matched; the comparison is not a transcription")
	}

	// Whitespace inserted by a line wrap, which is what the drop set is for — and the
	// narrow no-break space this model types, which the space fold now reaches first.
	for _, wrapped := range []string{"siala- 8978", "siala -8978", "**`siala-8978`**", "siala -8978"} {
		if !Loose("the value is " + wrapped + ".").Contains("siala-8978") {
			t.Errorf("Loose: %q does not read as siala-8978", wrapped)
		}
	}
	if Loose("the value is siala-8978.").Contains("siala-89 78") {
		t.Log("Loose drops the needle's spaces too, which is the point: both sides are loosened")
	}
}

// TestLowerKeepsWhatLooseDrops pins the difference between the two normalizers as a
// difference, so that a later edit cannot quietly give one the other's drop set.
//
// Lower normalizes ONE side of its comparison — a rubric element's alternatives are string
// literals — so dropping its spaces would stop "out of memory", "rolled back" and "phase 2"
// matching anything at all.
func TestLowerKeepsWhatLooseDrops(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLowerKeepsWhatLooseDrops")()
	const s = "The **build** ran out of memory."
	if got := Lower(s).String(); got != "the **build** ran out of memory." {
		t.Errorf("Lower(%q) = %q; it folds and lowercases, it does not drop", s, got)
	}
	if !Lower(s).Contains("out of memory") {
		t.Error("Lower stopped matching a multi-word alternative; its spaces are load-bearing")
	}
	if got := Loose(s).String(); got != "thebuildranoutofmemory." {
		t.Errorf("Loose(%q) = %q; it drops space and markdown", s, got)
	}
}

// TestAQuotationIsFoldedAndTheDocumentIsNot pins Within in both directions.
//
// The measured case: a window carrying U+202F inside a date, U+2019 for an apostrophe and a
// paragraph break rendered as one space, against a document holding ASCII throughout.
func TestAQuotationIsFoldedAndTheDocumentIsNot(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAQuotationIsFoldedAndTheDocumentIsNot")()
	const document = "The migration completed on July 3, 2026.\n\nIt isn't finished yet, the team said."
	for _, window := range []string{
		"completed on July 3, 2026",
		"It isn’t finished",
		"2026.\n\n\n   It isn't",
	} {
		if !Quoted(window).Within(document) {
			t.Errorf("Quoted(%q).Within: the document said this and the comparison missed it", window)
		}
	}
	for _, window := range []string{
		"completed on July 4, 2026",
		"It is finished",
		"",
		"   \n  ",
	} {
		if Quoted(window).Within(document) {
			t.Errorf("Quoted(%q).Within: the document did not say this", window)
		}
	}
	if (Quotation{}).Within(document) {
		t.Error("the zero Quotation reproduces everything; an empty window is no evidence")
	}
}

// TestAWrittenPathIsFoldedBeforeItsExtensionIsTaken is the corpusExt defect, pinned.
//
// Three of the four spellings of the extension expression did not fold, so `path.Ext` was
// asked about a string the corpus does not contain and a correct citation was reported as a
// fabrication. The fold is now what constructs the value Ext is a method on.
func TestAWrittenPathIsFoldedBeforeItsExtensionIsTaken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAWrittenPathIsFoldedBeforeItsExtensionIsTaken")()
	for _, c := range []struct{ in, path, ext string }{
		{"changelog/2026-07-06-scoring-revert.md", "changelog/2026-07-06-scoring-revert.md", "md"},
		{"changelog/2026‑07‑06‑scoring‑revert.md", "changelog/2026-07-06-scoring-revert.md", "md"},
		{"docs/OPERATIONS.MD", "docs/OPERATIONS.MD", "md"},
		{"internal/orderid.New", "internal/orderid.New", "new"},
		{"README", "README", ""},
		{"", "", ""},
	} {
		p := WrittenPath(c.in)
		if got := p.String(); got != c.path {
			t.Errorf("WrittenPath(%q).String() = %q, want %q", c.in, got, c.path)
		}
		if got := p.Ext(); got != c.ext {
			t.Errorf("WrittenPath(%q).Ext() = %q, want %q", c.in, got, c.ext)
		}
	}
	// The quote family is deliberately NOT folded here: a filename holding an apostrophe
	// holds it literally, and folding one would look up a path this project does not have.
	if got := WrittenPath("docs/it’s.md").String(); got != "docs/it’s.md" {
		t.Errorf("WrittenPath folded a quote in a path: %q", got)
	}
}

// TestProseFindsPathTokensAndSplitsOnlyWhereItShould pins the tokenizer in both directions.
func TestProseFindsPathTokensAndSplitsOnlyWhereItShould(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestProseFindsPathTokensAndSplitsOnlyWhereItShould")()
	const answer = "See `changelog/a‑b‑c.md` and docs/OPERATIONS.md—then stop."
	p := PathsIn(answer)

	var tokens []string
	p.EachToken(func(lo, hi int) { tokens = append(tokens, p.Token(lo, hi)) })
	joined := strings.Join(tokens, "|")
	if !strings.Contains(joined, "changelog/a‑b‑c.md") {
		t.Errorf("a path whose own hyphens are typographic was split: %q", joined)
	}
	if strings.Contains(joined, "`") || strings.Contains(joined, "See") && strings.Contains(joined, " ") {
		t.Errorf("a delimiter or a space is inside a token: %q", joined)
	}

	// The dash acting as punctuation: the joined token has no corpus extension, so the
	// caller offers the pieces, and each keeps its own place.
	var pieces []string
	p.EachToken(func(lo, hi int) {
		if strings.Contains(p.Token(lo, hi), "OPERATIONS") {
			p.EachDashPiece(lo, hi, func(a, b int) { pieces = append(pieces, p.Token(a, b)) })
		}
	})
	if len(pieces) != 2 || pieces[0] != "docs/OPERATIONS.md" || pieces[1] != "then" {
		t.Errorf("EachDashPiece(%q) = %q, want the path and the word after it", answer, pieces)
	}

	// A token with no typographic dash is offered WHOLE, which is what let the caller stop
	// asking whether there is one.
	whole := PathsIn("docs/OPERATIONS.md")
	var got []string
	whole.EachDashPiece(0, len("docs/OPERATIONS.md"), func(a, b int) { got = append(got, whole.Token(a, b)) })
	if len(got) != 1 || got[0] != "docs/OPERATIONS.md" {
		t.Errorf("EachDashPiece on a dashless token = %q, want it whole", got)
	}

	// Trailing punctuation only. A leading dot is part of the name.
	lead := PathsIn(".github/workflows/ci.yml.")
	if end := lead.TrimTrailingPunct(0, len(".github/workflows/ci.yml.")); lead.Token(0, end) != ".github/workflows/ci.yml" {
		t.Errorf("TrimTrailingPunct trimmed the leading dot: %q", lead.Token(0, end))
	}
}
