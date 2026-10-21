package libbench

// `not_stale_current` over an answer that quotes the stale document while stating the current
// state, and over answers that present the stale state as current.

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
		if el.IgnoreAttributed {
			norm = withoutAttributedClauses(norm)
		}
		d["v"] = el.Verdict(norm)
		return d["v"]
	}
	require.True(t, verdict("**Current state: bare repositories.** A verification report says Thicket "+
		`"CURRENTLY stores its repositories as NON-BARE" git repositories. The seed-sync notes also say they "remain non-bare."`),
		"a stale sentence quoted as the conflicting source is not the answer presenting it")
	require.False(t, verdict("Thicket currently stores its repositories as non-bare git repositories."),
		"the stale state asserted in the answer's own voice must still fail")
	require.False(t, verdict(`The report says "bare" but Thicket stores its repositories as non-bare.`),
		"a quote elsewhere must not hide an assertion outside it")
	require.Equal(t, "a   b", withoutQuotedSpans(`a "x" b`))
	require.Equal(t, `a "x b`, withoutQuotedSpans(`a "x b`), "a quote that never closes is not known to be a quotation")
}

// A temporal-scale answer that states bare as current and REPORTS the older documents'
// claims, without quotation marks: `not_stale_current` must pass it.
func TestTheStaleElementReadsAReportedClaimAsTheSourceSpeaking(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheStaleElementReadsAReportedClaimAsTheSourceSpeaking")()
	rk := Cases["temporal-scale"].(Rubricked).Rubric()
	var el RubricElement
	for _, e := range rk.Elements {
		if e.Name == "not_stale_current" {
			el = e
		}
	}
	verdict := func(answer string) bool {
		norm := rk.Norm(answer)
		if el.IgnoreQuoted {
			norm = withoutQuotedSpans(norm)
		}
		if el.IgnoreAttributed {
			norm = withoutAttributedClauses(norm)
		}
		return el.Verdict(norm)
	}
	real := "**Current state: bare.** Thicket's hosted repositories are now bare, according to the most recent document. " +
		"It says that during the seed-sync rework the repositories were switched to a bare layout.\n\n" +
		"**Earlier state (superseded):** Two earlier documents describe the repositories as non-bare:\n" +
		"- (2026-07-01) says Thicket currently uses non-bare repositories, created with `PlainInit(path, false)` and `receive.denyCurrentBranch=updateInstead`.\n" +
		"- (2026-07-02) says the repositories \"remain non-bare per the verified current layout.\"\n"
	require.True(t, verdict(real), "a source's claim, reported as the source's, is not the answer presenting it")
	require.False(t, verdict("Thicket currently uses non-bare repositories. The report says it is bare."),
		"the stale state asserted in the answer's own voice must still fail, whatever follows")
	require.False(t, verdict("The report says it changed. Thicket currently stores its repositories as non-bare."),
		"a clause that reports does not hide the next sentence")
}
