// Package chatleak holds the ONE declaration of what a model's chat template leaves
// behind in an answer, and of which of those forms may be deleted.
//
// # Why it is a type and not two pattern sets
//
// It was two, and then three, and the third was found by this directive:
//
//   - `pkg/librarian/loop.go`'s `harmonyArtifactRes` — four forms, NARROW, because
//     what it feeds deletes text unconditionally from every model's output and
//     "[analysis of the tradeoffs]" is ordinary English.
//   - `internal/librariansrc/libbench/score.go`'s `harmonyMarkerRe` — one alternation,
//     WIDE, because what it feeds tells a human a leak may have happened, and a false
//     alarm costs less than a silent cut.
//   - `cmd/gate-multimodel/main.go` and `tests/librarian_e2e_test.go` each carried a
//     character-for-character copy of the control-token regexp — the same copy
//     2026-08-28 removed from `score.go` while leaving these two standing, because the
//     sweep that found it grepped the packages it was already editing.
//
// The 2026-08-28 sweep left the first two apart on the argument that a stripper and a
// detector are different facts. They are not. **A width is a parameter.** There is one
// catalogue of leak forms, each form carries whether it may be REMOVED, and the two
// questions are two readings of that one catalogue:
//
//   - Leaks() reads every form. It is what a report is made from.
//   - Strips() and Strip() read the removable ones. They are what an answer is cut with.
//
// Because the removable forms are a subset of all of them, "the detector flags everything
// the stripper strips" stopped being a claim a test has to keep true and became a property
// of the catalogue. The tests that asserted it remain, and now assert that each form is
// tagged correctly and that ordinary prose matches none of them — which is the half a
// break got past in the previous sweep.
//
// # The data is private
//
// No pattern, no list of forms and no per-form predicate is exported. A caller cannot
// obtain the regexps and decide for itself which to apply, because that decision — WHICH
// width — is the one that was made differently in four places.
package chatleak

import (
	"regexp"
	"strings"
)

// form is one shape a chat-template leak takes, and whether it may be deleted.
//
// removes is the whole of the width parameter. A form that may be deleted is anchored on
// syntax that is structurally impossible in prose from any model — a <|…|> control token,
// the `to=functions` routing syntax, or a bracketed reference to one of the librarian's own
// dotted tool names — never on the bare English words "commentary" or "analysis", because
// the strip is applied unconditionally to every provider's output and those two words are
// ordinary prose. A form that may only be REPORTED is anchored on less than that, on
// purpose: on a gpt-oss answer a bracketed harmony keyword whose routing has already been
// cut off is usually a leak, and saying so costs a false alarm rather than a sentence.
type form struct {
	name    string
	re      *regexp.Regexp
	removes bool
}

// forms is the catalogue. The removable ones come first and IN APPLICATION ORDER: the
// harmony passes run before the control-token sweep so each takes a whole artifact
// (brackets or tokens, and the json inside), and the sweep then takes any standalone
// <|…|> that remains.
//
// Coverage of the removable half is complete for every real leak form enumerated in
// reports/2026-07-24-investigate-harmony-leak-origin-complete.md: each documented
// bracketed leak that carries a channel keyword ALSO carries `to=functions` and/or a
// <|…|> token, so anchoring on that syntax rather than on the keyword loses no real leak.
var forms = []form{
	// 1. Angle-bracket harmony message on the commentary/analysis channel (optionally
	//    with its <|start|>assistant header). <|channel|> is a chat-template control
	//    token; the leak is trailing junk, removed to end.
	{"angle-channel", regexp.MustCompile(`(?s)\s*(?:<\|start\|>\s*assistant)?\s*<\|channel\|>\s*(?:commentary|analysis)\b.*$`), true},
	// 2. A 【…】 or […] block that CARRIES harmony routing/control syntax — a
	//    `to=functions` route or a <|…|> token — including an unterminated trailing one.
	//    Anchored on that prose-impossible syntax, NOT on the English keyword, so
	//    "[analysis of the tradeoffs]" (no routing) is kept.
	{"bracket-routing", regexp.MustCompile(`\s*[【\[][^】\]]*(?:to=functions|<\|)[^】\]]*(?:[】\]]|$)`), true},
	// 3. A 【…】 or […] block that is a bare functions.<tool> reference to one of the
	//    librarian's own tools (the 【functions.search】 leak form). These exact dotted
	//    names are the harmony function namespace, not a file path — a real citation like
	//    【src/functions.go】 does not start with `functions.` and is preserved.
	{"bracket-func", regexp.MustCompile(`\s*[【\[]\s*functions\.(?:search|read|list)\b[^】\]]*(?:[】\]]|$)`), true},
	// 4. Bare harmony routing to a function tool. `to=functions.<name>` is harmony
	//    syntax, never prose; strip it through its trailing json arguments.
	{"bare-routing", regexp.MustCompile(`(?s)\s*(?:commentary|analysis)?\s*to=functions\.\w+.*$`), true},
	// 5. A chat-template control token, in either of the two shapes measured against the
	//    two models in scope. It is swept LAST so the four passes above take their whole
	//    artifact first and this takes only what they left standing.
	//
	//    `<|…|>` — `<|end|>`, `<|channel|>`, anything of that shape.
	//
	//    `<think>…</think>` — the reasoning channel, added 2026-09-01. It is the SAME
	//    fact at a different spelling: a delimiter the chat template puts around output
	//    that was never meant for the caller. Measured, not assumed — the same request
	//    answered twice against the configured backend, once as the deployment serves it
	//    and once asking the server not to parse the channel out:
	//
	//      reasoning parsed out (the default): message keys are role, content,
	//      reasoning_content — the block is a SIBLING FIELD and `content` is clean.
	//      Shoka never reads that field (llm/openai.go's fromOpenAIMessage takes Content
	//      and ToolCalls), so nothing reaches the caller.
	//
	//      reasoning left in place: message keys are role, content — and `content` opens
	//      `"<think>\nWe need answer user: …"` and runs 2010 bytes through `</think>`
	//      into the answer. No `<|` anywhere in it.
	//
	//    So the block is what this template leaves behind, and a deployment that does not
	//    parse it hands it to the caller. The paired alternative comes first so Strip
	//    takes the whole block rather than leaving its body behind between two cut tags;
	//    the unterminated alternative takes a block whose close never arrived, to end, as
	//    the angle-channel form above does for the same reason; the bare alternative then
	//    takes an orphaned closing tag.
	//    reports/2026-09-01-k-calibrate-the-llm-role.md §2.1.
	{controlTokenForm, regexp.MustCompile(`(?s)\s*<think>.*?</think>|\s*<think>.*$|</?think>|<\|[^|]*\|>`), true},

	// --- reported, never removed -------------------------------------------------
	// 6. A bracketed harmony keyword with no routing syntax at all: the exact form
	//    pattern 2 refuses to delete. loop.go's own comment holds up "[analysis of the
	//    tradeoffs]" as legitimate content that must survive, and it does — this form
	//    flags it and nothing deletes it. That accepted false alarm is asserted, not
	//    discovered: see the bench's leak-signature test.
	//
	//    It must not match a legitimate 【path†Lx-Ly】 citation, which is why the arm
	//    requires a harmony keyword rather than any bracket.
	{"bracket-keyword", regexp.MustCompile(`[【\[]\s*(?:commentary|analysis|functions\.(?:search|read|list))`), false},
	// 7. The routing head on its own, without the tool name pattern 4 needs. Same
	//    reasoning one step weaker: `to=functions.` is not English.
	{"routing-head", regexp.MustCompile(`to=functions\.`), false},
}

// controlTokenForm names the control-token sweep in the strip account, and is how
// ControlToken finds its form without an index anyone has to keep in step.
const controlTokenForm = "control-token"

// Removal records that one form matched, and the substrings it removed, in the order the
// removable forms are applied. It feeds the WARN diagnostic in Librarian.Ask: because
// content stripping is invisible to the tool caller (only RawAnswer keeps it), the log is
// the sole place a future debugger can see WHAT leaked and WHICH form caught it (the
// standing requirement from commit 767f614).
type Removal struct {
	Pattern string   // the form's diagnostic name
	Removed []string // the substrings that form removed at its stage
}

// Answer is a piece of model output, examined for what the chat template left in it.
//
// It is the only way to ask any of these questions. A caller holds the text and asks; it
// cannot hold a pattern, and so cannot ask at a width it chose for itself.
type Answer struct{ s string }

// In reads text as model output to be examined.
func In(s string) Answer { return Answer{s: s} }

// Leaks reports at the REPORTING width: does this text carry anything a human should be
// told about. Every form in the catalogue counts, removable or not.
//
// This is the question a bench asks of an answer it is about to grade, and the question a
// gate asks of an answer it is about to pass.
func (a Answer) Leaks() bool {
	for _, f := range forms {
		if f.re.MatchString(a.s) {
			return true
		}
	}
	return false
}

// Harmony reports at the reporting width, restricted to the HARMONY forms: the
// commentary/analysis channel leaks, in any of the wrappers a serving backend renders them
// in. It excludes the control-token form.
//
// The two are asked apart because the bench records them apart — RawControlTokenLeak and
// RawHarmonyLeak are two columns, and they were two columns when the leak was first
// investigated because a backend can emit either without the other.
func (a Answer) Harmony() bool {
	for _, f := range forms {
		if f.name != controlTokenForm && f.re.MatchString(a.s) {
			return true
		}
	}
	return false
}

// Strips reports at the DELETING width: would Strip remove something from this text.
//
// It is the narrow half of the same catalogue, and it is narrow for one reason — what it
// answers for is deletion, which costs content when it is wrong. Every form it reads is
// also read by Leaks, so a text this returns true for is a text Leaks returns true for,
// by construction rather than by agreement.
func (a Answer) Strips() bool {
	for _, f := range forms {
		if f.removes && f.re.MatchString(a.s) {
			return true
		}
	}
	return false
}

// ControlToken reports whether the text carries a chat-template control token — `<|end|>`,
// `<|channel|>`, anything of that shape.
//
// It is asked on its own by the bench, which records "the raw answer leaked a control
// token" as a fact separate from "the answer carries a harmony artifact"; the two were
// measured separately when the leak was first investigated and the record keeps them so.
func (a Answer) ControlToken() bool {
	for _, f := range forms {
		if f.name == controlTokenForm {
			return f.re.MatchString(a.s)
		}
	}
	return false
}

// Strip removes every removable form and returns the trimmed caller-facing text together
// with a per-form account of what was taken, IN APPLICATION ORDER.
//
// Each form's matches are computed against the PROGRESSIVELY-STRIPPED text, not the raw
// answer, so the account never double-counts a span a broader earlier form already took
// (the angle-channel form and the bare-routing form both reach the end of the same leaked
// tail — accounted once, against the pass that actually removed it). That accuracy is what
// makes the WARN it feeds trustworthy for diagnosis.
func (a Answer) Strip() (string, []Removal) {
	s := a.s
	var removals []Removal
	for _, f := range forms {
		if !f.removes {
			continue
		}
		if m := f.re.FindAllString(s, -1); len(m) > 0 {
			removals = append(removals, Removal{Pattern: f.name, Removed: m})
			s = f.re.ReplaceAllString(s, "")
		}
	}
	return strings.TrimSpace(s), removals
}
