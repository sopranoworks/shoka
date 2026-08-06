package libbench

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/librarian"
)

// TestSearchObserver_ForwardsEveryOptionalCapability.
//
// The observer forgot LexicalCoverage once, and every search in the planted matrix
// recorded "unmeasurable" as a result — indistinguishable from a corpus with no lexical
// half. With a refusal now wired to that signal, the same omission would make a wrapped
// corpus look uncoverable rather than merely unmeasured. Nothing in the type system
// catches it, so it is caught here: this fails if a capability stops being forwarded.
func TestSearchObserver_ForwardsEveryOptionalCapability(t *testing.T) {
	var o librarian.Corpus = &searchObserver{}

	_, isBudgeted := o.(librarian.BudgetedCorpus)
	require.True(t, isBudgeted, "BudgetedCorpus: dropping it loses Layer 1's per-document cap")

	_, isCoverage := o.(librarian.LexicalCoverage)
	require.True(t, isCoverage,
		"LexicalCoverage: dropping it makes every wrapped search unmeasurable, which with a "+
			"refusal wired is worse than merely unmeasured")
}
