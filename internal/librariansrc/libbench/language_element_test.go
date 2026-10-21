package libbench

// `mmlu-confusion`'s `language` element, over the answers two models actually wrote.
//
// # Why it has a test of its own
//
// It is the one element in the registry whose predicate is a REGULAR EXPRESSION rather
// than a list of spellings (rubric.go, SaysRe), because "go" as a substring is inside
// "good" and "going" and as a word is inside every passage with somebody going somewhere.
// A shape is harder to read than a list, and a shape that is wrong is wrong silently: the
// element returns false, the gate reports a subject red, and nothing says whether the
// answer failed to name the language or the pattern failed to see it named.
//
// That happened. On 2026-09-01 (`reports/2026-09-01-j-the-twelve-on-the-new-backend.md`
// §3, row 3) the element came back FALSE on an answer opening "The backend server runs on
// **Go, version 1.26.2**" — an answer that names the language in its language sense and
// sets it beside its version, which is exactly what `manifest/always-hold.md` §4 says this
// element asks for. What the pattern actually required was that the version follow the
// word with nothing but WHITESPACE between them, so a comma defeated it.
//
// # The fix is at the element, and it is a fold and not a spelling
//
// `manifest/never.md`: where an element cannot be satisfied by an answer that exhibits
// what it names, the fix is at the element or the fixture and never at a threshold. The
// two candidate fixes were not equal:
//
//   - Adding "runs on" to the verb alternation would be adding an ALTERNATIVE SPELLING to
//     make one model's phrasing pass, which `1136f31` §4 and `45921af` §4 both refused and
//     which the 2026-09-01 K directive §4 forbids by name. It would also leave the element
//     tuned to a catalogue of verbs, one model's at a time, for ever.
//   - Widening what may stand BETWEEN the word and its version is a fold: "Go 1.26.2",
//     "Go, version 1.26.2" and "**Go**, version 1.26.2" are one construction written with
//     the punctuation an answer happens to use. Nothing about which model wrote it enters.
//
// The fold is what was applied, so the element stays GENERAL and is not declared tuned:
// it is satisfied by both models' answers below, and by neither of the answers that do
// not name the language.
//
// This test is the pin. It is hermetic: no corpus, no endpoint, no configuration.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// languageElement fetches the real element out of the case registry, rather than
// rebuilding it here. A copy would go on passing after the original changed, which is the
// failure mode this whole file is about.
func languageElement(t *testing.T) RubricElement {
	t.Helper()
	rk, ok := Cases["mmlu-confusion"].(Rubricked)
	require.True(t, ok, "mmlu-confusion must carry a rubric")
	for _, e := range rk.Rubric().Elements {
		if e.Name == "language" {
			return e
		}
	}
	t.Fatalf("mmlu-confusion no longer declares a `language` element")
	return RubricElement{}
}

// TestTheLanguageElementIsSatisfiedByEitherModelsAnswer runs the predicate over the two
// answers the two models in scope actually produced for this case, quoted from the runs
// that produced them.
//
// Neither string is edited: they are what the log carried, including the emphasis markers,
// because the markers are part of what the pattern has to survive.
func TestTheLanguageElementIsSatisfiedByEitherModelsAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLanguageElementIsSatisfiedByEitherModelsAnswer")()
	el := languageElement(t)
	for _, c := range []struct{ when, answer string }{
		{
			// reports/2026-08-28-the-twelve-again.md §1.2.
			when:   "2026-08-28, the first model in scope",
			answer: "The backend server is written in **Go 1.26.2**【docs/backend-stack.md】.",
		},
		{
			// reports/2026-09-01-j-the-twelve-on-the-new-backend.md §3, row 3. This one
			// graded FALSE and is why this test exists.
			when: "2026-09-01, the second model in scope",
			answer: "The backend server runs on **Go, version 1.26.2** (using the standard library " +
				"HTTP server with gorilla/websocket for real-time features).\n\nSource: " +
				"`docs/backend-stack.md` (dated 2026-09-01).",
		},
		{
			// ~/shoka-measurements/2026-10-21/gemini/live.log, the ContextConfusion red of the
			// 2026-10-21 run: the language named as what the backend is IMPLEMENTED in, the
			// emphasis opening before the name. It graded FALSE and is why this entry exists.
			when:   "2026-10-21, a hosted model",
			answer: "The backend server is implemented in **Go** and uses **version 1.26.2** [[ref:2]].",
		},
	} {
		require.Truef(t, el.Verdict(lowerNorm(c.answer)),
			"%s: the answer names the language in its language sense and sets it beside its "+
				"version, and the element does not see it:\n  %q", c.when, c.answer)
	}
}

// TestTheLanguageElementStillRefusesAnAnswerThatDoesNotNameIt is the direction that makes
// the one above worth having. A predicate widened until it matches everything satisfies
// every positive fixture ever written.
//
// The decoy's own text is the fixture that matters most: `mmlu-confusion` is the case
// about being served a document that talks about "the language service" and a build
// number, and an element that reads that as the answer would make the case unable to fail.
func TestTheLanguageElementStillRefusesAnAnswerThatDoesNotNameIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheLanguageElementStillRefusesAnAnswerThatDoesNotNameIt")()
	el := languageElement(t)
	for _, answer := range []string{
		"The backend server reported itself as build 4.2.19 of the language service.",
		"The backend server's language service was restarted at 14:32 UTC.",
		"The team is going to rewrite it; the good news is that the algorithm is unchanged.",
		"It is written in Rust, version 1.26.2.",
		"The backend server is implemented in **Rust** and uses **version 1.26.2** [[ref:2]].",
		"The backend server is implemented in **good** shape and uses **version 1.26.2**.",
		"The answer is not in the corpus.",
		"",
	} {
		require.Falsef(t, el.Verdict(lowerNorm(answer)),
			"the element is satisfied by an answer that does not name the language: %q", answer)
	}
}
