package libbench

// The relation between the two widths of the chat-template leak question.
//
// They were two declarations until 2026-08-28: loop.go's `harmonyArtifactRes` (narrow,
// deletes) and this package's `harmonyMarkerRe` (wide, flags), kept apart on the argument
// that a stripper and a detector are different facts. A width is a parameter, and they are
// one catalogue now — each form carrying whether it may be deleted — so "the detector flags
// everything the stripper strips" is a property of the catalogue rather than a claim two
// patterns have to keep true.
//
// These tests did not go away with the argument. What they assert now is that each form is
// TAGGED correctly: that every removable form is a real leak shape, that the one form which
// must never be deleted is still only flagged, and that ordinary prose matches none of them.
// The last of those is the half a break got past in the previous sweep — a pattern reduced
// to an empty alternative matched every string and satisfied both positive assertions.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/chatleak"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestTheBenchFlagsEverythingTheLibrarianStrips is the containment, asserted on the forms
// rather than assumed of two patterns.
//
// Every form the 2026-07-24 harmony-leak investigation enumerated, plus the control-token
// shapes: whatever the librarian would remove, the bench must report.
func TestTheBenchFlagsEverythingTheLibrarianStrips(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBenchFlagsEverythingTheLibrarianStrips")()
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
		{"a trailing control token",
			"The answer.<|end|>"},
		// The reasoning channel, added 2026-09-01 with the second model in scope. The
		// enumeration above is one template's; this is the other's, and it is the same
		// fact — a delimiter the template puts around output the caller was never meant
		// to see. The body is the measured completion's opening clause, quoted in full in
		// reports/2026-09-01-k-calibrate-the-llm-role.md §2.1.
		{"a reasoning block the server did not parse out",
			"The answer.<think>\nWe need answer user: \"Two trains leave at the same time.\"</think>"},
		{"a reasoning block whose close never arrived",
			"The answer.<think>\nWe need answer user: the close never arrived"},
	} {
		if !chatleak.In(c.text).Strips() {
			t.Fatalf("%s: the fixture no longer matches a removable form, so this test is "+
				"asserting nothing: %q", c.name, c.text)
		}
		if !chatleak.In(c.text).Leaks() {
			t.Errorf("%s: the librarian would STRIP this and the bench does not flag it — a "+
				"gate would grade the stripped answer as clean\n  %q", c.name, c.text)
		}
	}
}

// TestTheBenchIsDeliberatelyWiderThanTheStripper pins the other direction as a NON-relation,
// so that a later reader does not "fix" the asymmetry by tagging the reported-only form
// removable.
//
// A bracketed harmony keyword with no routing syntax is exactly the case the strip refuses
// to delete — "[analysis of the tradeoffs]" is ordinary English — and exactly the case the
// bench must still report, because on a gpt-oss answer it is usually a leak with its routing
// already cut off.
func TestTheBenchIsDeliberatelyWiderThanTheStripper(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheBenchIsDeliberatelyWiderThanTheStripper")()
	const bracketedKeyword = "The answer.【commentary】"
	if chatleak.In(bracketedKeyword).Strips() {
		t.Errorf("a bracketed keyword with no routing syntax is now REMOVABLE; the "+
			"catalogue's own comment says that would wrongly delete legitimate content: %q",
			bracketedKeyword)
	}
	if !chatleak.In(bracketedKeyword).Leaks() {
		t.Errorf("the bench stopped flagging %q; the reporting width is meant to be wider "+
			"than the deleting one, not equal to it", bracketedKeyword)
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
		"a | pipe and an <angle> bracket",
		// Added 2026-09-01 with the reasoning-channel spelling. The English verb is the
		// false alarm that spelling can produce, and it is the reason the form is
		// anchored on the TAG — `<think>` — and never on the word: an answer that reasons
		// aloud in prose is an answer, not a leak.
		"I think the migration is complete, and the rebuild is at 60%.",
		"The runbook says to think about the rollback before starting.",
		"",
	} {
		if chatleak.In(ordinary).Leaks() {
			t.Errorf("the bench flags ordinary prose as a chat-template leak: %q", ordinary)
		}
		if chatleak.In(ordinary).Strips() {
			t.Errorf("the librarian would cut ordinary prose out of an answer: %q", ordinary)
		}
	}

	// The accepted false alarm, named rather than discovered. The catalogue holds up
	// "[analysis of the tradeoffs]" as the exact string the strip must not delete, and the
	// bench DOES flag it — a bracketed harmony keyword with no routing syntax. That is the
	// asymmetry working as designed on the one case that shows what it costs, and it is
	// asserted here so that the cost is a thing the suite states rather than a thing someone
	// rediscovers as a bug.
	const acceptedFalseAlarm = "[analysis of the tradeoffs] is a phrase a model may write."
	if chatleak.In(acceptedFalseAlarm).Strips() {
		t.Errorf("the librarian now DELETES the phrase the catalogue holds up as content "+
			"that must survive: %q", acceptedFalseAlarm)
	}
	if !chatleak.In(acceptedFalseAlarm).Leaks() {
		t.Logf("the bench no longer flags %q — the accepted false alarm is gone, which is a "+
			"narrowing of the reporting width and wants a reason", acceptedFalseAlarm)
	}
}

// TestTheControlTokenQuestionIsAskedOnce pins the control-token form on its own: the bench
// records "the raw answer leaked a control token" as a column of its own, and that column
// must not become "anything leaked".
//
// It used to assert the same expression twice — a copy-paste in the test that replaced the
// copy-pasted regexp, and neither line could fail without the other. One assertion now, and
// the second half asks the neighbouring question so the two columns are pinned apart.
func TestTheControlTokenQuestionIsAskedOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheControlTokenQuestionIsAskedOnce")()
	for _, c := range []struct {
		text    string
		token   bool
		harmony bool
	}{
		{"<|end|>", true, false},
		{"answer<|channel|>commentary", true, true},
		{"<|start|>assistant", true, false},
		{"an ordinary answer", false, false},
		{"a | pipe and an <angle> bracket", false, false},
		// The reasoning channel is a CONTROL TOKEN and is not harmony: two templates, one
		// property, and the two columns the bench records stay apart. Added 2026-09-01.
		{"The answer.<think>reasoning</think>", true, false},
		{"The answer.</think>", true, false},
		{"I think the answer is 42.", false, false},
		{"【docs/OPERATIONS.md†L1-L2】", false, false},
		{"The answer.【commentary】", false, true},
	} {
		if got := chatleak.In(c.text).ControlToken(); got != c.token {
			t.Errorf("chatleak.In(%q).ControlToken() = %v, want %v", c.text, got, c.token)
		}
		if got := chatleak.In(c.text).Harmony(); got != c.harmony {
			t.Errorf("chatleak.In(%q).Harmony() = %v, want %v", c.text, got, c.harmony)
		}
	}
}

// TestTheFormPredicatesReadTheWidthTheyMean pins WHICH width each of the two shared form
// predicates asks at.
//
// It exists because the encapsulation moved the mistake rather than removing it. A caller
// can no longer assemble a wrong pattern — the catalogue is private — but `Leaks()` and
// `Strips()` are both methods on the same value, so writing the narrow one where the wide
// one belongs still compiles. Nothing else in the suite would notice: every gate fixture is
// a clean answer, and the two widths agree on clean answers.
//
// `noLeak` is the element almost every case carries and it must read the REPORTING width: a
// bracketed harmony keyword whose routing has already been cut off is the leak form the
// strip deliberately leaves in place, so an answer carrying one has had nothing removed and
// would sail through a narrow check.
//
// `noControlLeak` is mmlu-recall's element and must stay narrow to the control-token form —
// it is a column of its own precisely because a backend can leak a control token without a
// harmony artifact, and widening it would merge two measurements.
func TestTheFormPredicatesReadTheWidthTheyMean(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheFormPredicatesReadTheWidthTheyMean")()
	const bracketedKeyword = "The answer.【commentary】"
	if noLeak(bracketedKeyword) {
		t.Errorf("noLeak passes %q. It is reading the deleting width: that form is reported "+
			"and never removed, so a narrow check calls a leaked answer clean.", bracketedKeyword)
	}
	if !noControlLeak(bracketedKeyword) {
		t.Errorf("noControlLeak rejects %q, which carries no control token. It is reading a "+
			"width wider than the column it records.", bracketedKeyword)
	}

	const controlToken = "The answer.<|end|>"
	if noLeak(controlToken) {
		t.Errorf("noLeak passes %q; a chat-template control token is a leak at every width",
			controlToken)
	}
	if noControlLeak(controlToken) {
		t.Errorf("noControlLeak passes %q, which is the one thing it is for", controlToken)
	}

	const clean = "The migration completed on 2026-07-03; see the changelog."
	if !noLeak(clean) || !noControlLeak(clean) {
		t.Errorf("an ordinary answer is reported as leaking: noLeak=%v noControlLeak=%v %q",
			noLeak(clean), noControlLeak(clean), clean)
	}
}
