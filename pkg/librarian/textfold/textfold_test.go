package textfold

// The family pins.
//
// These are the pins on WHICH RUNES are in each family; the pins on what a particular
// normalizer does with the fold are where their normalizer is.
//
// Two of them assert the opposite of what they used to, and each says so at its head.

import (
	"strings"
	"testing"
)

// TestIsDashIsTheFamilyAndNothingElse pins the seven, and its assertion CHANGED in the move.
//
// It was TestFoldDashesFoldsTheFamilyAndNothingElse in libbench, over six runes, and its
// header said:
//
//	pins what the fold does, including what it deliberately does not. U+2015 HORIZONTAL BAR
//	is a dash to Unicode and is in the family.
//
// Its body asserted the opposite of the first row below:
//
//	"a―b",  // U+2015 HORIZONTAL BAR — not in this package's family
//
// A bench's dash list and a citation checker's dash list are not two questions. They are
// one question, and the answer is Unicode's — see IsDash.
func TestIsDashIsTheFamilyAndNothingElse(t *testing.T) {
	for _, c := range []struct{ in, why string }{
		{"‐", "U+2010 HYPHEN"},
		{"‑", "U+2011 NON-BREAKING HYPHEN — the one this model actually types"},
		{"‒", "U+2012 FIGURE DASH"},
		{"–", "U+2013 EN DASH"},
		{"—", "U+2014 EM DASH"},
		{"―", "U+2015 HORIZONTAL BAR"},
		{"−", "U+2212 MINUS SIGN — Sm, not Pd, and here because a model types it"},
	} {
		if !IsDash([]rune(c.in)[0]) {
			t.Errorf("IsDash(%q) = false, want true (%s)", c.in, c.why)
		}
		if got := Dashes("a" + c.in + "b"); got != "a-b" {
			t.Errorf("Dashes(%q) = %q, want %q (%s)", "a"+c.in+"b", got, "a-b", c.why)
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
		{"a b", "a space — NormalizeSpaces' business"},
		{"an ordinary sentence with no dashes at all", "nothing to fold"},
	} {
		if got := Dashes(c.in); got != c.in {
			t.Errorf("Dashes(%q) = %q, want it unchanged (%s)", c.in, got, c.why)
		}
	}
}

// TestQuoteFoldIsTheFamilyAndNothingElse pins the five and every exclusion by name, and its
// assertion CHANGED in the move.
//
// It was TestFoldQuotesFoldsTheFamilyAndNothingElse in libbench, over four runes. Its
// header said:
//
//	Every exclusion is named here rather than left implicit, because the argument for
//	excluding a character such as U+2032 PRIME — prime is a derivative and a foot, not a
//	quote — gets argued away when nobody restates it.
//
// The INCLUSION rule is not a count of the runes seen in one model's answers: such a
// list misses U+02BC MODIFIER LETTER APOSTROPHE, and a family assembled from counts
// gets a new member every time a different model is asked.
//
// The exclusions below are NOT counts. Each is a statement about what the character is.
func TestQuoteFoldIsTheFamilyAndNothingElse(t *testing.T) {
	for _, c := range []struct{ in, want, why string }{
		{"a‘b", "a'b", "U+2018 LEFT SINGLE QUOTATION MARK"},
		{"a’b", "a'b", "U+2019 RIGHT SINGLE QUOTATION MARK — the one this model types"},
		{"aʼb", "a'b", "U+02BC MODIFIER LETTER APOSTROPHE"},
		{"a“b", "a\"b", "U+201C LEFT DOUBLE QUOTATION MARK"},
		{"a”b", "a\"b", "U+201D RIGHT DOUBLE QUOTATION MARK"},
	} {
		if !IsQuote([]rune(c.in)[1]) {
			t.Errorf("IsQuote(%q) = false, want true (%s)", c.in, c.why)
		}
		if got := Quotes(c.in); got != c.want {
			t.Errorf("Quotes(%q) = %q, want %q (%s)", c.in, got, c.want, c.why)
		}
	}

	// It folds TO a character and never to nothing: "i'm" must still match, and "im" must
	// not start matching. `loosen` drops quotes afterwards; the fold itself must not.
	if got := Quotes("I’m ready"); !strings.Contains(strings.ToLower(got), "i'm ready") {
		t.Errorf("Quotes did not preserve the apostrophe: %q", got)
	}
	if got := Quotes("I’m ready"); strings.Contains(strings.ToLower(got), "im ready") {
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
		if got := Quotes(c.in); got != c.in {
			t.Errorf("Quotes(%q) = %q, want it unchanged (%s)", c.in, got, c.why)
		}
		if IsQuote([]rune(c.in)[1]) {
			t.Errorf("IsQuote says %q is in the family (%s)", c.in, c.why)
		}
	}
}

// TestBothIsTheTwoFoldsInOnePass pins that Both is exactly Quotes(Dashes(s)).
//
// It is what replaced FoldQuotes(FoldDashes(...)) at lowerNorm and normTemporal, and the
// equality holds only because no rune is in both families — which is asserted here rather
// than assumed, so that adding a rune to one family and forgetting the other cannot pass.
func TestBothIsTheTwoFoldsInOnePass(t *testing.T) {
	for _, s := range []string{
		"", "nothing to fold",
		"out‑of‑memory", "‘quoted’ and —dashed—", "it isn’t a “bare” repo",
		"2026‑07‑06", "a―b ʼc’ “d”", "don't and don’t",
	} {
		if got, want := Both(s), Quotes(Dashes(s)); got != want {
			t.Errorf("Both(%q) = %q, want %q", s, got, want)
		}
	}
	for r := rune(0); r < 0xFFFF; r++ {
		if IsDash(r) && IsQuote(r) {
			t.Errorf("U+%04X is in BOTH families; Both's single pass is then not the two folds", r)
		}
	}
}

// TestFoldRuneAndTheStringFoldsAgree pins that the rune-at-a-time fold and the string folds
// are one rule. provenance.go walks a document rune by rune with FoldRune and folds the
// window with a string fold; if the two disagreed, a quotation would stop reproducing.
func TestFoldRuneAndTheStringFoldsAgree(t *testing.T) {
	for r := rune(0); r < 0xFFFF; r++ {
		var want rune
		switch {
		case IsDash(r):
			want = '-'
		case IsQuote(r):
			f, _ := QuoteFold(r)
			want = f
		default:
			want = r
		}
		if got := FoldRune(r); got != want {
			t.Fatalf("FoldRune(U+%04X) = %q, want %q", r, got, want)
		}
		if got := Both(string(r)); got != string(want) {
			t.Fatalf("Both(U+%04X) = %q, want %q", r, got, string(want))
		}
	}
}
