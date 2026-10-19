package libbench

import (
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"

	"github.com/sopranoworks/shoka/pkg/librarian/textfold"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The dash fold, demonstrated on the answer that found the defect.
//
// `lowerNorm` folded whitespace and nothing else until 2026-08-28, so no hyphenated
// alternative in any rubric could match this model's output: gpt-oss:20b types compound
// words, identifiers and dates with U+2011 NON-BREAKING HYPHEN. The measurement is in
// reports/2026-08-27-the-twelve-with-the-reranker.md §5.1 — `mmlu-multifact` graded `oom`
// FALSE against an answer whose second sentence says the failure mode in full.
//
// These are hermetic: no corpus, no backend, no endpoint. They grade a recorded string.

// gateAnswer2026_08_27 is what TestLibrarianGate_SynthesisCases/MultiFact logged on
// 2026-08-27, VERBATIM, to the 374 characters the gate's own truncateLive kept. Its
// trailing "…" is truncateLive's marker and is not the model's, so it is not here; the
// answer continued past it and the rest was not recorded.
//
// Every hyphen inside a compound word here is U+2011. The two ASCII hyphens in the file
// path are the model's own, inside a code span, and they matter — see
// TestTheDateWasTrueOnlyByTheFilePath.
const gateAnswer2026_08_27 = "**2026‑07‑06 – Scoring Algorithm Revert**  \n" +
	"*File:* `changelog/2026-07-06-scoring-revert.md`  \n" +
	"The score‑ranked search feature was rolled back to the previous keyword‑based implementation because high‑concurrency tests triggered out‑of‑memory crashes (memory usage > 4 GB). The revert was applied immediately after production monitoring confirmed OOM events.\n" +
	"\n**2026‑07‑07 –"

// TestTheRubricReadsANonBreakingHyphen is the fix, on the answer that failed without it.
//
// It fails on the pre-fix `lowerNorm` — lower case and a space fold, with no dash fold — at
// `oom`, which is the break scripts/dev/break-and-restore.sh applies. The unfolded baseline
// below is spelled `strings.ToLower` alone: the space fold is not what either assertion is
// about, and the date in question carries U+2011, not a space.
func TestTheRubricReadsANonBreakingHyphen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheRubricReadsANonBreakingHyphen")()
	// The typography this is about, asserted rather than assumed: if a future edit
	// "tidies" the fixture to ASCII, the test would pass while checking nothing.
	if !strings.Contains(gateAnswer2026_08_27, "out\u2011of\u2011memory") {
		t.Fatal("the fixture no longer carries U+2011 in \"out-of-memory\"; it is the subject")
	}
	if strings.Contains(gateAnswer2026_08_27, "out-of-memory") {
		t.Fatal("the fixture carries an ASCII \"out-of-memory\"; the element would pass unfolded")
	}

	d := map[string]bool{}
	mmluMultiFact{}.Rubric().Apply(d, librarian.Result{RawAnswer: gateAnswer2026_08_27})

	if !d["oom"] {
		t.Errorf("oom is false on an answer that says \"triggered out\u2011of\u2011memory crashes\": " +
			"the rubric is reading the model's typography as a wrong answer")
	}
}

// TestTheDateWasTrueOnlyByTheFilePath is §3 of the 2026-08-28 directive, on the one
// element where the neighbouring spelling can be pointed at exactly.
//
// `revert_date` asks for "july 6" or "2026-07-06". The answer's own heading spells the
// date "2026\u201107\u201106" and would not have matched; what matched was the ASCII
// "2026-07-06" inside the code span naming the changelog file. The element was true on
// 2026-08-27 by a filename, not by the date the answer states — and a run whose model
// cited no path would have failed it. Both halves are pinned so neither can drift.
func TestTheDateWasTrueOnlyByTheFilePath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDateWasTrueOnlyByTheFilePath")()
	const heading = "**2026\u201107\u201106 \u2013 Scoring Algorithm Revert**"
	const path = "`changelog/2026-07-06-scoring-revert.md`"

	if !strings.Contains(gateAnswer2026_08_27, heading) || !strings.Contains(gateAnswer2026_08_27, path) {
		t.Fatal("the fixture no longer holds both spellings of the date")
	}

	// The heading alone: false before the fold, true after it.
	if got := lowerNorm(heading); !strings.Contains(got, "2026-07-06") {
		t.Errorf("the folded heading does not carry the ASCII date: %q", got)
	}
	if strings.Contains(strings.ToLower(heading), "2026-07-06") {
		t.Error("the unfolded heading already carried the ASCII date; then the fold is not what makes this true")
	}
	// The path alone, which is what carried the element before the fold.
	if !strings.Contains(strings.ToLower(path), "2026-07-06") {
		t.Error("the unfolded file path does not carry the ASCII date; then something else made revert_date true")
	}
}

// TestTheTemporalNormalizerSeesANonBreakingHyphen is the worse half of the defect.
//
// `not_stale_current` is a Lacks: it FAILS when the answer presents the superseded state
// as current. normTemporal's replacer keys on the ASCII "non-bare", so before the fold an
// answer saying "non\u2011bare" passed straight through it, matched no "…nonbare"
// alternative, and the element came back TRUE. A missed match in a negated element is not
// a false red — it is a false green, on the one thing the temporal cases exist to catch.
func TestTheTemporalNormalizerSeesANonBreakingHyphen(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheTemporalNormalizerSeesANonBreakingHyphen")()
	const stale = "GitYard stores its repositories as non\u2011bare checkouts, with a working tree."

	d := map[string]bool{}
	temporalSameDay{}.Rubric().Apply(d, librarian.Result{Answer: stale})

	if d["not_stale_current"] {
		t.Error("not_stale_current is TRUE on an answer that states the superseded state as current, " +
			"spelled with U+2011: the negated element cannot see what it exists to catch")
	}
	// The ASCII spelling of the same sentence must fail it too — that half worked before
	// and must keep working, so the fold is not trading one blindness for another.
	d2 := map[string]bool{}
	temporalSameDay{}.Rubric().Apply(d2, librarian.Result{
		Answer: "GitYard stores its repositories as non-bare checkouts, with a working tree."})
	if d2["not_stale_current"] {
		t.Error("not_stale_current is TRUE on the ASCII spelling; that is a regression, not this defect")
	}
}

// TestFoldDashesFoldsTheFamilyAndNothingElse is GONE from this package, and it was moved
// rather than deleted: it is TestIsDashIsTheFamilyAndNothingElse in pkg/librarian/textfold,
// where the family it pins is now declared. Its old header and the row whose assertion
// inverted (U+2015) are quoted there. This note stands so a reader looking for it here is
// not left to conclude a pin was dropped.

// TestLoosenIsUnchangedExceptForTheQuoteFamily is the whole-contract pin on loosen, and it
// was renamed on 2026-08-28 because the thing it used to assert is no longer true.
//
// It was TestLoosenIsUnchangedByTheSharedFold, written when loosen's dash list moved out to
// isDashFamily, and its header said:
//
//	pins loosen's behaviour across the extraction of its dash list into isDashFamily. The
//	directive that moved it forbade changing what it does — GradeAgainst's rows are graded
//	against it today, and 2026-08-09's measurement is what it is — so its whole contract is
//	asserted here rather than assumed from a diff.
//
// That was right until now, and for the reason it gave: the extraction was a refactor, and
// a refactor that moved a graded number would have been a silent re-measurement. This
// commit is not a refactor. It changes loosen deliberately, for the U+2019 case, and the
// number is re-measured in the same commit and reported rather than absorbed
// (reports/2026-08-28-loosen-folds-the-apostrophe.md §3).
//
// So every row below that is NOT about the quote family is unchanged, character for
// character, from the version this replaces — that is the part of the contract that did not
// move, and it is still asserted here rather than assumed. The quote rows are new.
//
// ONE MORE ROW INVERTED on 2026-08-28, when the four declarations of two families became
// one (pkg/librarian/textfold). It asserted
//
//	{"a\u2015b", "a\u2015b"},  // U+2015 is not in the family
//
// which was true and was never a decision: U+2015 HORIZONTAL BAR was in citations.go's
// seven and not in this package's six, named and left three times because widening it moves
// what GradeAgainst measured. It is measured in the commit that widened it. The name of this
// test is now half wrong — loosen is unchanged except for the quote family AND U+2015 — and
// it is kept, because renaming it a second time would lose the thread a reader follows from
// TestLoosenIsUnchangedByTheSharedFold.
func TestLoosenIsUnchangedExceptForTheQuoteFamily(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoosenIsUnchangedExceptForTheQuoteFamily")()
	cases := []struct{ in, want string }{
		// Unchanged from the version this replaces.
		{"Siala\u20118978", "siala-8978"},             // the dash family, folded
		{"siala- 8978", "siala-8978"},                 // a space around the hyphen, dropped
		{"**`siala-8978`**", "siala-8978"},            // markdown and backticks, dropped
		{"\u201csiala\u20138978\u201d", "siala-8978"}, // curly quotes and an en dash
		{"Out\u2011Of\u2011Memory", "out-of-memory"},  // lower case, with the fold
		{"a\u2015b", "a-b"},                           // U+2015 — INVERTED 2026-08-28, see below
		{"don't", "dont"},                             // the apostrophe is dropped

		// New on 2026-08-28. The first is the defect itself; the rest say that the fold
		// reaches quoteFold's whole table and lands where the ASCII spellings already did.
		{"don\u2019t", "dont"},                   // U+2019, folded then dropped
		{"\u2018siala-8978\u2019", "siala-8978"}, // U+2018 comes with its pair
		{"the operator\u2019s siala\u20118978", "theoperatorssiala-8978"},
		{"\u201cthe value\u201d", "thevalue"}, // the doubles, as before the fold
	}
	for _, c := range cases {
		if got := textfold.Loose(c.in).String(); got != c.want {
			t.Errorf("textfold.Loose(%q) = %q, want %q", c.in, got, c.want)
		}
	}

	// The point of the whole thing, stated as the comparison that grades every generated
	// row rather than as a normalizer identity.
	if !valueStated("It is \u2018siala\u20118978\u2019, per the record.", "siala-8978") {
		t.Error("valueStated: a value in curly single quotes with a non-breaking hyphen is " +
			"the value; this is the comparison GradeAgainst grades every answerable row by")
	}
}
