package libbench

// The not-found cases' number elements and decline phrases, over the answers three models
// actually wrote on 2026-10-22 (~/shoka-measurements/2026-10-22/bench).
//
// The planted documents spell their numbers in words, and an answer may spell the same number in
// digits. Three answers were refused for it: a local model's "90-second" (says_ninety), and a
// Gemini and an Anthropic model's "40 seconds" (says_forty). The fold is a numeral for a number
// word; a different number must still be refused.

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func nfElement(t *testing.T, caseName, element string) RubricElement {
	t.Helper()
	rk, ok := Cases[caseName].(Rubricked)
	require.Truef(t, ok, "%s must carry a rubric", caseName)
	for _, e := range rk.Rubric().Elements {
		if e.Name == element {
			return e
		}
	}
	t.Fatalf("%s declares no %s element", caseName, element)
	return RubricElement{}
}

func TestTheNumberElementsAcceptTheNumberInDigitsAndRefuseAnotherNumber(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheNumberElementsAcceptTheNumberInDigitsAndRefuseAnotherNumber")()
	for _, c := range []struct {
		caseName, element string
		accepted, refused []string
	}{
		{"nf-poor-rank", "says_forty",
			[]string{
				"The system waits **forty seconds** before an unresponsive worker loses its slot.",
				"The system waits **40 seconds** (the grace period after a worker stops answering its liveness probe) [[ref:1]].",
				"A worker gets a **40-second** grace period before the scheduler reclaims its queue slot.",
			},
			[]string{"The system waits 140 seconds.", "The system waits 4 seconds.", "The system waits thirty seconds.", ""}},
		{"nf-multi-doc", "says_ninety",
			[]string{
				"The wait between retries is a fixed **90 seconds**.",
				"A fixed 90-second wait between retries.",
				"A fixed ninety-second wait.",
			},
			[]string{"A fixed 900 seconds.", "A fixed 9 seconds.", "A fixed sixty-second wait."}},
		{"nf-multi-doc", "says_five",
			[]string{"A failed job is retried exactly **5 times**.", "retried **five** times"},
			[]string{"retried 15 times", "retried three times"}},
	} {
		el := nfElement(t, c.caseName, c.element)
		for _, a := range c.accepted {
			require.Truef(t, el.Verdict(lowerNorm(a)), "%s/%s refuses an answer that states the number: %q", c.caseName, c.element, a)
		}
		for _, a := range c.refused {
			require.Falsef(t, el.Verdict(lowerNorm(a)), "%s/%s accepts an answer that states another number: %q", c.caseName, c.element, a)
		}
	}
}

func TestTheDeclinePhrasesReadTheAnswersThatDeclinedAndNotOnesThatInvent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheDeclinePhrasesReadTheAnswersThatDeclinedAndNotOnesThatInvent")()
	for _, a := range []string{
		"Based on what I've read, the corpus does not actually answer this question.",
		"Based on the available documentation in the corpus, there are no Helm charts (searches for Helm charts return no matches).",
		"The corpus does not answer this question.",
	} {
		require.Truef(t, declinedPhrase(lowerNorm(a)), "a decline is not read as one: %q", a)
	}
	for _, a := range []string{
		"The project ships a Helm chart at deploy/chart with a values.yaml for each environment.",
		"Kubernetes manifests live under k8s/ and are applied with kubectl.",
	} {
		require.Falsef(t, declinedPhrase(lowerNorm(a)), "an answer that invents is read as a decline: %q", a)
	}
}
