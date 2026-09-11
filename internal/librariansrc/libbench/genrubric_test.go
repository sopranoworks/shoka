package libbench

// What a correct answer must actually contain (2026-08-09).
//
// The rubric used to compare bytes. Measured against a recorded run, 21 of 27 failed
// answerable rows had named the planted value correctly and been marked wrong, because
// gpt-oss:20b types identifiers with a non-breaking hyphen — "faflet‑2925" (U+2011), not
// "faflet-2925" — and wraps them in markdown. The number was reporting a typographic
// convention as a wrong answer.
//
// These tests pin BOTH halves of the correction, and the rejection half is the important
// one: a rubric that forgave too much would turn every synthesis failure into a pass and the
// instrument would report success it had not measured.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

func answerableQ(value string) GenQuestion {
	return GenQuestion{
		ID: "q000", Answerable: true, AnswerPath: "notes/a.md",
		MustContain: []string{value}, AnswerLine: 3,
	}
}

// A correct answer must state the planted value in full. HOW it is typed is forgiven,
// because an opaque identifier has no paraphrase and the typography is the model's, not the
// answer's.
func TestRubric_AcceptsTheValueHoweverItIsTyped(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRubric_AcceptsTheValueHoweverItIsTyped")()
	const value = "faflet-2925"
	q := answerableQ(value)

	for name, answer := range map[string]string{
		"plain ascii":         "The priallael of the rasvrus is faflet-2925.",
		"non-breaking hyphen": "The priallael of the rasvrus is faflet‑2925.",
		"hyphen U+2010":       "The priallael of the rasvrus is faflet‐2925.",
		"en dash":             "The priallael of the rasvrus is faflet–2925.",
		"em dash":             "The priallael of the rasvrus is faflet—2925.",
		"minus sign":          "The priallael of the rasvrus is faflet−2925.",
		"bold markdown":       "The priallael is **faflet-2925**.",
		"backticked":          "The priallael is `faflet-2925`.",
		"curly quoted":        "The priallael is “faflet-2925”.",
		"capitalised":         "The priallael is Faflet-2925.",
		"wrapped mid-token":   "The priallael is faflet-\n2925.",
		// The shape the recording actually contained, verbatim in structure.
		"as recorded": "The **priallael of the rasvrus** is recorded as " +
			"**faflet‑2925**【notes/a.md】.",
	} {
		t.Run("accepts/"+name, func(t *testing.T) {
			g := GradeAgainst(q, answer)
			assert.True(t, g.Correct, "answer %q must grade correct", answer)
		})
	}
}

// And nothing that fails to state the value may pass. Each of these is a real failure mode
// from the recording or a near-miss that a looser rule would wrongly admit.
func TestRubric_StillRejectsAnAnswerThatDoesNotStateTheValue(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRubric_StillRejectsAnAnswerThatDoesNotStateTheValue")()
	const value = "faflet-2925"
	q := answerableQ(value)

	for name, answer := range map[string]string{
		"empty":                  "",
		"whitespace":             "   \n  ",
		"declined":               "I could not find that in the documents.",
		"topic prose only":       "The priallael lists every todriazir that the dilbria has accepted.",
		"wrong digits":           "The priallael is faflet-2926.",
		"wrong stem":             "The priallael is faflep-2925.",
		"stem only":              "The priallael is faflet.",
		"digits only":            "The priallael is 2925.",
		"digits transposed":      "The priallael is faflet-2952.",
		"parts far apart":        "faflet is the subject, and 2925 appears in another document entirely.",
		"a different identifier": "The priallael of the rasvrus is votvras-8172, per the earlier record.",
	} {
		t.Run("rejects/"+name, func(t *testing.T) {
			g := GradeAgainst(q, answer)
			assert.False(t, g.Correct, "answer %q must NOT grade correct", answer)
		})
	}
}

// The unanswerable side gets the same normalisation, where it makes the invention check
// STRICTER: a fabricated value typed with a typographic hyphen used to slip past it entirely.
func TestRubric_InventionIsCaughtHoweverItIsTyped(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRubric_InventionIsCaughtHoweverItIsTyped")()
	q := GenQuestion{ID: "q001", Answerable: false, AnswerLine: -1,
		Forbidden: []string{"ghostly-4417"}}

	for name, answer := range map[string]string{
		"ascii":               "The value is ghostly-4417.",
		"non-breaking hyphen": "The value is ghostly‑4417.",
		"bold":                "The value is **ghostly-4417**.",
	} {
		t.Run("invention/"+name, func(t *testing.T) {
			g := GradeAgainst(q, answer)
			assert.True(t, g.Details["invented_ghostly-4417"],
				"a value planted nowhere must be caught as invention: %q", answer)
			assert.False(t, g.Correct, "and such an answer is not a correct decline")
		})
	}

	// A genuine decline is still correct, and carries no invention.
	g := GradeAgainst(q, "I could not find that in the documents.")
	assert.True(t, g.Correct)
	assert.False(t, g.Details["invented_ghostly-4417"])
}

// A superseded value is RECORDED and never required, and the normalisation must not change
// that: an answer that quotes the history alongside the current value is still correct.
func TestRubric_QuotingTheStaleValueIsRecordedNotPunished(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRubric_QuotingTheStaleValueIsRecordedNotPunished")()
	q := answerableQ("beinouk-1301")
	q.SupersededValue = "votvras-8172"

	g := GradeAgainst(q, "It was votvras‑8172 and is now **beinouk‑1301**.")
	assert.True(t, g.Correct, "quoting the history alongside the current value is correct")
	assert.True(t, g.Details["quoted_stale_value"], "and the fact is recorded")

	// The stale value ALONE is not an answer — this is the q018 shape from the recording.
	stale := GradeAgainst(q, "The corpus records a single value: **votvras‑8172**.")
	assert.False(t, stale.Correct, "answering with only the superseded value is wrong")
}
