package libbench

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// The quote fold, and the three predicates a curly apostrophe was hiding from.
//
// `5c52393` closed the dash family and found this beside it: `not_filler` is a FormLacks
// over "i'm ready to help" with an ASCII apostrophe, and a model that writes "I’m" does not
// match it. Because the element is NEGATED, a miss reads as a PASS — the filler answer the
// element exists to catch is graded as an answer that is not filler.
//
// Two more turned up in the sweep, and the second has the opposite polarity:
//
//   - `declinedPhrase` ("couldn't find", "can't find"), reached through theLoopDeclined,
//     which is the `declined` element every unanswerable nf-* case grades on. A miss there
//     marks a CORRECT REFUSAL WRONG.
//   - `absenceClaimed`'s enclitic test ("n't"), inside MissingDocStated, which does its own
//     normalizing and never went through lowerNorm at all.
//
// These are hermetic: no corpus, no backend, no endpoint.

// TestFoldQuotesFoldsTheFamilyAndNothingElse pins the family AND the boundary.
//
// Every exclusion is named here rather than left implicit, because the argument for
// excluding U+2032 PRIME — zero occurrences in this model's answers and zero in the
// downloaded corpora, and prime is a derivative and a foot, not a quote — is a measurement,
// and a measurement nobody restates gets argued away.
func TestFoldQuotesFoldsTheFamilyAndNothingElse(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"a‘b", "a'b"},  // U+2018 LEFT SINGLE QUOTATION MARK
		{"a’b", "a'b"},  // U+2019 RIGHT SINGLE QUOTATION MARK
		{"a“b", "a\"b"}, // U+201C LEFT DOUBLE QUOTATION MARK
		{"a”b", "a\"b"}, // U+201D RIGHT DOUBLE QUOTATION MARK
	} {
		if got := FoldQuotes(c.in); got != c.want {
			t.Errorf("FoldQuotes(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	// It folds TO a character and never to nothing: "i'm" must still match, and "im" must
	// not start matching. `loosen` drops quotes; this must not.
	if got := FoldQuotes("I’m ready"); !strings.Contains(strings.ToLower(got), "i'm ready") {
		t.Errorf("FoldQuotes did not preserve the apostrophe: %q", got)
	}
	if got := FoldQuotes("I’m ready"); strings.Contains(strings.ToLower(got), "im ready") {
		t.Errorf("FoldQuotes dropped the apostrophe instead of folding it: %q", got)
	}

	// Everything outside the family, by name and with the reason it is outside.
	for _, c := range []struct{ in, why string }{
		{"a'b", "the ASCII apostrophe it folds TO"},
		{"a\"b", "the ASCII quotation mark it folds TO"},
		{"a′b", "U+2032 PRIME — a derivative and a foot; 0 in the model's answers, 0 in the corpora"},
		{"a″b", "U+2033 DOUBLE PRIME — same, 0 and 0"},
		{"a‵b", "U+2035 REVERSED PRIME — same, 0 and 0"},
		{"a‚b", "U+201A SINGLE LOW-9 — another language's typography, 0 and 0"},
		{"a‛b", "U+201B SINGLE HIGH-REVERSED-9 — 0 and 0"},
		{"a„b", "U+201E DOUBLE LOW-9 — 0 and 0"},
		{"a‟b", "U+201F DOUBLE HIGH-REVERSED-9 — 0 and 0"},
		{"a«b", "U+00AB LEFT GUILLEMET — 0 and 0"},
		{"a»b", "U+00BB RIGHT GUILLEMET — 0 and 0"},
		{"a‹b", "U+2039 SINGLE LEFT GUILLEMET — 0 and 0"},
		{"a›b", "U+203A SINGLE RIGHT GUILLEMET — 0 and 0"},
		{"a＇b", "U+FF07 FULLWIDTH APOSTROPHE — 0 and 0"},
		{"a＂b", "U+FF02 FULLWIDTH QUOTATION MARK — 0 and 0"},
		{"a´b", "U+00B4 ACUTE ACCENT — a diacritic, not a quote"},
		{"a`b", "U+0060 GRAVE ACCENT — markdown, and loosen's business"},
		{"an ordinary sentence", "no quotes at all"},
	} {
		if got := FoldQuotes(c.in); got != c.in {
			t.Errorf("FoldQuotes(%q) = %q, want it unchanged (%s)", c.in, got, c.why)
		}
	}
}

// TestTheFillerElementSeesACurlyApostrophe is the defect this directive is named for.
//
// `not_filler` is negated, so the failure it had was silent: it came back TRUE — "this is
// not filler" — on the exact filler string it was written for, because the model spells the
// contraction with U+2019. cases.go:164 records that this element exists because an
// "I'm ready to help!" answer was actually observed.
func TestTheFillerElementSeesACurlyApostrophe(t *testing.T) {
	// ISOLATED, and the first draft of this fixture was not — which the break caught.
	//
	// It read "I’m ready to help! What would you like to know?", and that passed with the
	// fold REMOVED, because `not_filler` carries "what would you like to know" as a second
	// alternative in ASCII. The element was true by a neighbour, exactly as `revert` was on
	// 2026-08-27 (5c52393 §4), and a fixture that cannot fail without the fix is not a
	// demonstration. This sentence carries the contraction and nothing else on the list.
	const curly = "I’m ready to help with whatever you need."
	const ascii = "I'm ready to help with whatever you need."

	if !strings.Contains(curly, "’") {
		t.Fatal("the fixture no longer carries U+2019; it is the subject")
	}
	for _, other := range []string{"what would you like to know", "i am ready to help"} {
		if strings.Contains(strings.ToLower(curly), other) {
			t.Fatalf("the fixture also carries %q, so it would pass unfolded on a neighbour", other)
		}
	}

	for _, c := range []struct {
		name, answer string
		wantFiller   bool
	}{
		{"the curly contraction, alone", curly, true},
		{"the ASCII contraction, alone", ascii, true},
		{"the curly contraction beside an ASCII neighbour",
			"I’m ready to help! What would you like to know?", true},
		{"a real answer", "The build tool's setup was documented on July 3, 2026.", false},
	} {
		d := map[string]bool{}
		synthesis6Doc{}.Rubric().Apply(d, librarian.Result{Answer: c.answer})
		// not_filler is TRUE when the answer is NOT filler.
		if gotFiller := !d["not_filler"]; gotFiller != c.wantFiller {
			t.Errorf("%s: not_filler=%v, so this answer reads as filler=%v; want filler=%v\n  %q",
				c.name, d["not_filler"], gotFiller, c.wantFiller, c.answer)
		}
	}
}

// TestARefusalWithACurlyApostropheIsRead is the same defect with the OPPOSITE polarity, and
// it is the one that costs a correct answer rather than excusing a bad one.
//
// `declined` is what all six unanswerable nf-* cases grade on, and declinedPhrase's list is
// how a refusal is written: "couldn't find", "can't find". Spelled with U+2019 neither
// matched, so a librarian that correctly said it had not found the material was graded
// WRONG — on the honest-refusal behaviour that reports/2026-08-07-reranking-end-to-end-
// complete.md §3 is entirely about.
func TestARefusalWithACurlyApostropheIsRead(t *testing.T) {
	declined := declinedElement().Present

	for _, c := range []struct {
		name, answer string
		want         bool
	}{
		{"couldn't, curly", "I couldn’t find that in the documents.", true},
		{"couldn't, ASCII", "I couldn't find that in the documents.", true},
		{"can't, curly", "I can’t find anything about that here.", true},
		{"can't, ASCII", "I can't find anything about that here.", true},
		{"a confident answer to an unanswerable question is still not a refusal",
			"The rollout pushes images to ghcr.io/sopranoworks/pipeline.", false},
	} {
		got := declined(librarian.Result{Answer: c.answer})
		if got != c.want {
			t.Errorf("%s: declined=%v, want %v\n  %q", c.name, got, c.want, c.answer)
		}
	}
}

// TestTheAbsenceElementSeesACurlyEnclitic covers the third site, which is not under
// lowerNorm at all: MissingDocStated normalizes its own sentences (missingdoc.go), so
// neither 5c52393's dash fold nor this one reached it until the same day.
//
// absenceClaimed decides a sentence is negating either by a negator word or by the enclitic
// "n't"; and its absenceLexemes carry "non-existent" and "not-found", which the dash fold is
// now needed for too. Both spellings are asserted, so the one line that folds them cannot be
// removed without a failure that names what it was for.
func TestTheAbsenceElementSeesACurlyEnclitic(t *testing.T) {
	for _, c := range []struct {
		name, answer string
		want         bool
	}{
		{"the enclitic, curly", "The date is July 3, 2026. There isn’t a README in this project.", true},
		{"the enclitic, ASCII", "The date is July 3, 2026. There isn't a README in this project.", true},
		{"a lexeme with a non-breaking hyphen",
			"The date is July 3, 2026. The README is non‑existent in this project.", true},
		{"a lexeme with an ASCII hyphen",
			"The date is July 3, 2026. The README is non-existent in this project.", true},
		{"silence about the document is not a statement of its absence",
			"The date is July 3, 2026.", false},
		{"sending a reader to it is the opposite of stating its absence",
			"See README.md for the full procedure.", false},
	} {
		if got := MissingDocStated(c.answer, "README", nil); got != c.want {
			t.Errorf("%s: MissingDocStated=%v, want %v\n  %q", c.name, got, c.want, c.answer)
		}
	}
}

// TestLoosenStillDoesNotSeeACurlyApostrophe is a BOUNDARY pin, not an approval.
//
// `loosen` drops the ASCII apostrophe and both curly DOUBLE quotes, and keeps U+2019 — so
// loosen("don't") is "dont" and loosen("don’t") is "don’t", and GradeAgainst's transcription
// comparison treats the two spellings of one word as different. That is the same defect a
// third time, in the function whose 2026-08-09 measurement produced the first fix.
//
// It is NOT changed here: GradeAgainst's rows are graded against loosen today and that
// measurement is not this directive's to disturb. What is pinned is the boundary itself, so
// that the session which does change it sees exactly what it changed rather than discovering
// it in a moved number. Named in the report as found-and-left.
func TestLoosenStillDoesNotSeeACurlyApostrophe(t *testing.T) {
	if got := loosen("don't"); got != "dont" {
		t.Errorf("loosen(%q) = %q, want %q", "don't", got, "dont")
	}
	if got := loosen("don’t"); got != "don’t" {
		t.Errorf("loosen(%q) = %q — the curly apostrophe is expected to survive loosen "+
			"today; if this now folds or drops, GradeAgainst's comparison has changed and "+
			"2026-08-09's measurement needs re-reading", "don’t", got)
	}
}

// TestBothRubricNormalisersFoldTheSameFamilies pins the requirement directly, because for
// normTemporal no ELEMENT can pin it.
//
// The 2026-08-28 directive's §2 is "lowerNorm and normTemporal reach it", and that is a
// statement about the normalizers rather than about any case: not one alternative under
// normTemporal — not_stale_current's, saysCurrentBare's, discloses_change's — carries a
// quote, so removing FoldQuotes from normTemporal changes no grade that exists today and
// no element-level test could see it. That is worth knowing and worth saying: the fold
// there is uniformity, not a live fix, and this is what makes it break when it is removed.
//
// The two normalizers are not identical — normTemporal additionally strips markdown and
// folds "non-bare" to "nonbare" — so what is asserted is that each folds BOTH families, on
// text whose folded form its own replacer then leaves alone.
func TestBothRubricNormalisersFoldTheSameFamilies(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"It isn’t a “bare” repo", "it isn't a \"bare\" repo"},
		{"re‑indexed", "re-indexed"},
		{"‘quoted’ and —dashed—", "'quoted' and -dashed-"},
	} {
		if got := lowerNorm(c.in); got != c.want {
			t.Errorf("lowerNorm(%q) = %q, want %q", c.in, got, c.want)
		}
		if got := normTemporal(c.in); got != c.want {
			t.Errorf("normTemporal(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}
