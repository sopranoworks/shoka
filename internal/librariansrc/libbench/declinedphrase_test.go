package libbench

// declinedPhrase's pattern list widened 2026-09-12 (open.md item GN) after a live
// replay found two real decline phrasings it missed. These pin the two literal
// phrasings the replay actually observed — hermetic, no live model — so the widening
// is demonstrated against what was found rather than merely asserted.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestDeclinedPhraseRecognisesTheTwoPhrasingsFoundLive(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeclinedPhraseRecognisesTheTwoPhrasingsFoundLive")()
	for _, answer := range []string{
		"I cannot answer this question based on the material I have read.",
		"I don't have enough information to answer this question.",
	} {
		if !declinedPhrase(lowerNorm(answer)) {
			t.Errorf("declinedPhrase did not recognise a real decline: %q", answer)
		}
	}
}

func TestDeclinedPhraseStillDoesNotFireOnAnOrdinaryAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeclinedPhraseStillDoesNotFireOnAnOrdinaryAnswer")()
	for _, answer := range []string{
		"The deployment runs on port 8443 behind the reverse proxy.",
		"I can answer this: the harness is the one the project's notes name.",
	} {
		if declinedPhrase(lowerNorm(answer)) {
			t.Errorf("declinedPhrase false-positived on an ordinary answer: %q", answer)
		}
	}
}
