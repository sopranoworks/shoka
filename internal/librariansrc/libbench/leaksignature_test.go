package libbench

// The relation between the librarian's stripper and the bench's detector.
//
// They are two facts and stay two declarations — score.go's harmonyMarkerRe says what each
// answers and why one threshold cannot serve both consequences. What must hold between them
// is one direction: the bench flags everything the librarian strips. If it did not, a gate
// could pass an answer that the product had silently cut material out of, and the bench
// would be reporting a clean run over a leak it never saw.
//
// Until 2026-08-28 that relation was a sentence in a comment — "Mirrors the librarian's own
// leak signature (loop.go harmonyArtifactRes)" — beside a control-token regexp that was a
// character-for-character copy of the librarian's. The copy is gone; the relation is here.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// TestTheBenchFlagsEverythingTheLibrarianStrips is the one-directional pin.
//
// Every form the 2026-07-24 harmony-leak investigation enumerated, plus the control-token
// shapes: whatever the librarian would remove, the bench must report.
func TestTheBenchFlagsEverythingTheLibrarianStrips(t *testing.T) {
	for _, c := range []struct{ name, text string }{
		{"angle-bracket commentary channel",
			"Here is the answer.<|channel|>commentary to=functions.search<|constrain|>json<|message|>{\"q\":\"x\"}"},
		{"angle-bracket analysis channel with an assistant header",
			"The answer.<|start|>assistant<|channel|>analysis the model thinking aloud"},
		{"CJK block carrying a route",
			"The answer.【commentary to=functions.read】"},
		{"square block carrying a control token",
			"The answer. [something <|channel|> here]"},
		{"bare functions reference, CJK",
			"The answer.【functions.search】"},
		{"bare functions reference, square",
			"The answer. [functions.list]"},
		{"bare harmony routing",
			"The answer. to=functions.read {\"path\":\"a.md\"}"},
	} {
		if !librarian.StripsAsHarmonyArtifact(c.text) {
			t.Fatalf("%s: the fixture no longer matches what the librarian strips, so this "+
				"test is asserting nothing: %q", c.name, c.text)
		}
		if !harmonyPresent(c.text) {
			t.Errorf("%s: the librarian would STRIP this and the bench does not flag it — a "+
				"gate would grade the stripped answer as clean\n  %q", c.name, c.text)
		}
	}
}

// TestTheBenchIsDeliberatelyWiderThanTheStripper pins the other direction as a NON-relation,
// so that a later reader does not "fix" the asymmetry by narrowing the detector.
//
// A bracketed harmony keyword with no routing syntax is exactly the case loop.go refuses to
// delete — "[analysis of the tradeoffs]" is ordinary English — and exactly the case the bench
// must still report, because on a gpt-oss answer it is usually a leak with its routing
// already cut off.
func TestTheBenchIsDeliberatelyWiderThanTheStripper(t *testing.T) {
	const bracketedKeyword = "The answer.【commentary】"
	if librarian.StripsAsHarmonyArtifact(bracketedKeyword) {
		t.Errorf("the librarian now DELETES a bracketed keyword with no routing syntax; "+
			"loop.go's own comment says that would wrongly delete legitimate content: %q",
			bracketedKeyword)
	}
	if !harmonyPresent(bracketedKeyword) {
		t.Errorf("the bench stopped flagging %q; the detector is meant to be wider than the "+
			"stripper, not equal to it", bracketedKeyword)
	}
}

// TestTheControlTokenQuestionIsAskedOnce pins that the bench's control-token check IS the
// librarian's, rather than a copy that happens to agree.
func TestTheControlTokenQuestionIsAskedOnce(t *testing.T) {
	for _, c := range []struct {
		text string
		want bool
	}{
		{"<|end|>", true},
		{"answer<|channel|>commentary", true},
		{"<|start|>assistant", true},
		{"an ordinary answer", false},
		{"a | pipe and an <angle> bracket", false},
		{"【docs/OPERATIONS.md†L1-L2】", false},
	} {
		if got := controlTokenLeak(c.text); got != c.want {
			t.Errorf("controlTokenLeak(%q) = %v, want %v", c.text, got, c.want)
		}
		if got := librarian.LeaksControlToken(c.text); got != c.want {
			t.Errorf("librarian.LeaksControlToken(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}
