package chatleak

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"strings"
	"testing"
)

// TestTheCatalogueIsWellFormed pins the properties the two widths are read off, so that a
// form added later cannot quietly break either of them.
//
// The names feed the WARN diagnostic in Librarian.Ask and the strip-log pins, so a duplicate
// name would make a log line ambiguous about which form fired; the removable forms must come
// first because Strip applies them in slice order and the control-token sweep has to run
// after the four harmony passes have each taken a whole artifact.
func TestTheCatalogueIsWellFormed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCatalogueIsWellFormed")()
	seen := map[string]bool{}
	lastRemovable := -1
	firstReportOnly := len(forms)
	controls := 0
	for i, f := range forms {
		if seen[f.name] {
			t.Errorf("form %d repeats the name %q; the name is what a WARN reports", i, f.name)
		}
		seen[f.name] = true
		if f.re == nil {
			t.Fatalf("form %q has no pattern", f.name)
		}
		if f.re.MatchString("") {
			t.Errorf("form %q matches the empty string, so it matches every text. A break "+
				"that reduced a pattern to an empty alternative got past two positive "+
				"assertions in the previous sweep; this is the assertion it would not have "+
				"got past.", f.name)
		}
		if f.removes {
			lastRemovable = i
		} else if i < firstReportOnly {
			firstReportOnly = i
		}
		if f.name == controlTokenForm {
			controls++
		}
	}
	if lastRemovable > firstReportOnly {
		t.Errorf("a removable form stands at %d, after the first report-only form at %d; "+
			"Strip applies the removable forms in slice order and the order is the account",
			lastRemovable, firstReportOnly)
	}
	if controls != 1 {
		t.Errorf("the control-token form appears %d times; ControlToken finds it by name", controls)
	}
	if forms[lastRemovable].name != controlTokenForm {
		t.Errorf("the last removable form is %q, not the control-token sweep. The sweep runs "+
			"last so the harmony passes take their whole artifact — brackets, tokens and the "+
			"json inside — before it takes what they left standing.", forms[lastRemovable].name)
	}
}

// TestEveryRemovableFormIsAlsoReported walks each removable form's own fixture through both
// widths.
//
// The containment is structural — Leaks reads every form and Strips reads a subset — and
// this is what keeps that true of the FIXTURES too, so the property and the behaviour cannot
// drift apart in the way the two old patterns did.
func TestEveryRemovableFormIsAlsoReported(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEveryRemovableFormIsAlsoReported")()
	for _, c := range []struct{ form, text string }{
		{"angle-channel", "Answer. <|start|>assistant<|channel|>commentary to=functions.read<|constrain|>json"},
		{"bracket-routing", `Answer 【commentary to=functions.read <|message|>{"x":1}】`},
		{"bracket-func", "Answer 【functions.search】"},
		{"bare-routing", `Answer to=functions.read json {"x":1}`},
		{controlTokenForm, "Answer <|end|>"},
		// The control-token form carries two templates' spellings, so it needs a fixture
		// for each: a `<|…|>` token above and the reasoning channel below. The three
		// think fixtures are the paired block, the block whose close never arrived, and
		// the orphaned tag — the three shapes the form's three think alternatives are
		// for. Their body is the measured one, cut to its opening clause:
		// reports/2026-09-01-k-calibrate-the-llm-role.md §2.1 quotes the 2010-byte
		// completion this is taken from.
		{controlTokenForm, "The answer.<think>\nWe need answer user: \"Two trains leave at the same time.\"</think>"},
		{controlTokenForm, "The answer.<think>\nWe need answer user: the close never arrived"},
		{controlTokenForm, "The answer.</think>"},
	} {
		a := In(c.text)
		if !a.Strips() {
			t.Errorf("%s: its own fixture is no longer removable: %q", c.form, c.text)
		}
		if !a.Leaks() {
			t.Errorf("%s: removable and not reported — the containment is broken: %q", c.form, c.text)
		}
		stripped, removals := a.Strip()
		if len(removals) == 0 {
			t.Errorf("%s: Strips() is true and Strip() removed nothing: %q", c.form, c.text)
		}
		if strings.Contains(stripped, "functions") || strings.Contains(stripped, "<|") ||
			strings.Contains(stripped, "think>") || strings.Contains(stripped, "We need answer user") {
			t.Errorf("%s: the leak survives the strip: %q", c.form, stripped)
		}
	}
}
