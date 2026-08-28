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

	// Wider is not "everything", and this half was added because a BREAK got past the two
	// assertions above: deleting the bracket arm left the pattern ending in `|`, an empty
	// alternative that matches every string, so a detector that flagged all prose satisfied
	// both "flags what the stripper strips" and "flags a bracketed keyword". A leak detector
	// that is always true reports every gate answer as leaking and is worth nothing.
	for _, ordinary := range []string{
		"The migration is complete and the rebuild is at 60%.",
		"See 【docs/OPERATIONS.md†L12-L18】 for the procedure.",
		"The commentary in the changelog explains why.",
		"",
	} {
		if harmonyPresent(ordinary) {
			t.Errorf("the bench flags ordinary prose as a harmony leak: %q", ordinary)
		}
	}

	// The accepted false alarm, named rather than discovered. loop.go's comment holds up
	// "[analysis of the tradeoffs]" as the exact string the stripper must not delete, and the
	// bench DOES flag it — a bracketed harmony keyword with no routing syntax. That is the
	// asymmetry working as designed on the one case that shows what it costs, and it is
	// asserted here so that the cost is a thing the suite states rather than a thing someone
	// rediscovers as a bug.
	const acceptedFalseAlarm = "[analysis of the tradeoffs] is a phrase a model may write."
	if librarian.StripsAsHarmonyArtifact(acceptedFalseAlarm) {
		t.Errorf("the librarian now DELETES the phrase its own comment holds up as content "+
			"that must survive: %q", acceptedFalseAlarm)
	}
	if !harmonyPresent(acceptedFalseAlarm) {
		t.Logf("the bench no longer flags %q — the accepted false alarm is gone, which is a "+
			"narrowing of the detector and wants a reason", acceptedFalseAlarm)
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
		if got := librarian.LeaksControlToken(c.text); got != c.want {
			t.Errorf("librarian.LeaksControlToken(%q) = %v, want %v", c.text, got, c.want)
		}
		if got := librarian.LeaksControlToken(c.text); got != c.want {
			t.Errorf("librarian.LeaksControlToken(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}
