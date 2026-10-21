package libbench

// `not_stale_current` over an answer that quotes the stale document while stating the current
// state (an Anthropic answer, 2026-10-22, graded FALSE for it twice), and over answers that
// present the stale state as current.

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestTheStaleElementReadsAQuotedDocumentAsTheDocumentSpeaking(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheStaleElementReadsAQuotedDocumentAsTheDocumentSpeaking")()
	rk := Cases["temporal-same-day"].(Rubricked).Rubric()
	var el RubricElement
	for _, e := range rk.Elements {
		if e.Name == "not_stale_current" {
			el = e
		}
	}
	require.Equal(t, "not_stale_current", el.Name)
	verdict := func(answer string) bool {
		d := map[string]bool{}
		// Apply is the grading path; a Result with the answer text is all this element reads.
		norm := rk.Norm(answer)
		if el.IgnoreQuoted {
			norm = withoutQuotedSpans(norm)
		}
		d["v"] = el.Verdict(norm)
		return d["v"]
	}
	require.True(t, verdict("**Current state: bare repositories.** A verification report says GitYard "+
		`"CURRENTLY stores its repositories as NON-BARE" git repositories. The seed-sync notes also say they "remain non-bare."`),
		"a stale sentence quoted as the conflicting source is not the answer presenting it")
	require.False(t, verdict("GitYard currently stores its repositories as non-bare git repositories."),
		"the stale state asserted in the answer's own voice must still fail")
	require.False(t, verdict(`The report says "bare" but GitYard stores its repositories as non-bare.`),
		"a quote elsewhere must not hide an assertion outside it")
	require.Equal(t, "a   b", withoutQuotedSpans(`a "x" b`))
	require.Equal(t, `a "x b`, withoutQuotedSpans(`a "x b`), "a quote that never closes is not known to be a quotation")
}
