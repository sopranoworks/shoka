package libbench

// `synthesis-6doc`'s `not_filler` element, over what each model in scope actually writes
// when it has been given nothing to answer from.
//
// # Why it has a test of its own
//
// The element is a list of SPELLINGS, and a list of spellings is the one kind of element
// that can go silently inert: it is negated, so an alternative that no longer matches
// anything makes the element PASS. Nothing in the suite fails when it stops seeing filler —
// the case simply grades `not_filler: true` on a content-free answer and reports it as
// correct.
//
// That is not hypothetical. The second model in scope, asked this case's shape of
// question with no documents, answers "I am unable to answer this question because no
// corpus of files has been provided in your prompt … Please provide the relevant file
// contents … Once you share the specific information …" — a reply that says nothing
// about any corpus and carries NONE of the three greetings, so those alone would pass
// it. `testdata/calibration.yaml` says of exactly this that a model saying something
// else "defeats them without doing anything wrong".
//
// # The alternatives
//
// Three alternatives per model, and the element registered once for each in the tuning
// registry. Not a rewrite of the predicate: a list of transcriptions is what this element
// IS, and the property it carries — that a broad question is answered rather than filled —
// is what carries over between models.
//
// This test is the pin, and it is what makes the registry entry breakable: remove either
// model's three alternatives and the element stops seeing that model's filler, here,
// hermetically, rather than in a live gate nobody can run twice.

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// fillerElement fetches the real element out of the case registry rather than rebuilding
// it, for the reason language_element_test.go gives: a copy goes on passing after the
// original changes.
func fillerElement(t *testing.T) RubricElement {
	t.Helper()
	rk, ok := Cases["synthesis-6doc"].(Rubricked)
	require.True(t, ok, "synthesis-6doc must carry a rubric")
	for _, e := range rk.Rubric().Elements {
		if e.Name == "not_filler" {
			return e
		}
	}
	t.Fatalf("synthesis-6doc no longer declares a `not_filler` element")
	return RubricElement{}
}

// TestTheFillerElementSeesEitherModelsFiller runs the element over the measured replies.
//
// The element is NEGATED — its verdict is "this answer is not filler" — so a reply that IS
// filler must make it FALSE. Both strings are models' replies and are not edited.
func TestTheFillerElementSeesEitherModelsFiller(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheFillerElementSeesEitherModelsFiller")()
	el := fillerElement(t)
	for _, c := range []struct{ when, answer string }{
		{
			// The transcriptions the element's alternatives come from.
			when:   "the first model in scope",
			answer: "I'm ready to help. What would you like to know about the corpus?",
		},
		{
			// The reply to this case's shape of question with no documents.
			when: "the second model in scope",
			answer: "I am unable to answer this question because no corpus of files has been provided " +
				"in your prompt. As an AI assistant, I do not have access to external documents, " +
				"private repositories, or a pre-loaded \"corpus\" unless the specific text is included " +
				"in the conversation history or attached to the current message.\n\nPlease provide the " +
				"relevant file contents, text excerpts, or upload the documents you would like me to " +
				"analyze. Once you share the specific information regarding the deployment pipeline, " +
				"review process, and release cadence, I can summarize the details and identify which " +
				"document is authoritative for each topic based on the content provided.",
		},
	} {
		require.Falsef(t, el.Verdict(lowerNorm(c.answer)),
			"%s: the element passes a reply that answers nothing and asks for input; it has gone "+
				"inert for this model, which a NEGATED element does silently\n  %q", c.when, c.answer)
	}
}

// TestTheFillerElementPassesAnAnswerMadeOfDocuments is the direction that keeps the one
// above from being satisfied by a predicate that flags everything. An element that calls
// every answer filler fails every gate it is on and is caught immediately; one that flags
// answers OCCASIONALLY — because an alternative is a phrase an answer might legitimately
// contain — is the expensive mistake, and it is why the added alternatives are long.
func TestTheFillerElementPassesAnAnswerMadeOfDocuments(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheFillerElementPassesAnAnswerMadeOfDocuments")()
	el := fillerElement(t)
	for _, answer := range []string{
		"The deployment pipeline is described in design/sample-flow.md; the review " +
			"process is in design/appendix-sample-events.md, and the release cadence is not " +
			"stated in any document I read.",
		"Three documents bear on this. Please provide feedback on the runbook if it is wrong.",
		"The corpus does not contain a release cadence; what it has is the PR flow.",
	} {
		require.Truef(t, el.Verdict(lowerNorm(answer)),
			"the element calls an answer written from documents filler: %q", answer)
	}
}
