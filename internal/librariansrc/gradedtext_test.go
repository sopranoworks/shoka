package librariansrc_test

// Whose text a live row graded (2026-09-02).
//
// # What happened
//
// `TestLibrarianGate_LiveBackend` PASSED on this:
//
//	"Searched 2 queries and did not find material answering this question.
//	 Queries issued: "toolchain instructions", "toolchain" …"
//
// **Shoka wrote that.** The model issued two narrow queries, the coverage rule of
// `2026-08-28-not-found-is-coverage.md` fired — correctly, on searches whose terms that
// corpus does not carry — and the loop returned the detector's own statement as the answer.
// The row's subject is that the CONFIGURED MODEL answers and leaks no control token of its
// own, and three of its four assertions were applied to a string no chat template ever
// touched. `TestLibrarianGate_TemporalSameDay` did the same on two of its three draws, which
// is why they read `says_current_bare:false discloses_change:false`.
//
// Neither the detector nor either row is defective. What was missing is that the two
// outcomes printed the same line.
//
// # The rule these two functions carry
//
// A row that passes on the model's prose and a row that passes on the product's refusal are
// two different results and must not be reported as one. That holds whichever way each row
// decides the refusal, and it is the whole of `open.md` item O.
//
// The two rows decide it DIFFERENTLY, because their subjects differ, and the decision for
// each is argued at its own function below. `TestLibrarianGate_AnUnanswerableQuestionIsDeclined`
// is the precedent for the reporting and NOT for the verdict: for that row a refusal IS the
// subject, so it logs which half carried the verdict and asserts on neither. Here a refusal
// is the ABSENCE of the subject, so the log line's shape is adopted and the "assert nothing"
// half is not.

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/librariansrc/libbench"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// gradedText names whose text a trial's assertions were applied to.
type gradedText int

const (
	// modelsProse: the loop returned what the model wrote.
	modelsProse gradedText = iota
	// productsRefusal: the search-exhaustion detector stopped the loop and the answer
	// is Shoka's own statement of what it searched for and did not find.
	productsRefusal
)

func (g gradedText) String() string {
	if g == productsRefusal {
		return "the PRODUCT's refusal"
	}
	return "the MODEL's prose"
}

// whatWasGraded reads the one fact that separates them. It derives nothing.
//
// # Where the fact comes from
//
// `pkg/librarian/loop.go`, `runLoop`, at the exhaustion check: `tr.SearchExhausted = true`
// stands immediately before `return sx.notFoundAnswer(), calls, tr, nil`, and that is the
// only place in the package that sets it. So the flag is not a hint about the answer, it is
// the same statement as "the answer is the string `searchExhaustion.notFoundAnswer` built" —
// there is no path on which it is true and the model's text survived as the answer.
//
// It reaches here already carried, and nothing recomputes it: `pkg/librarian/librarian.go`
// puts it on `Trace.SearchExhausted`, and `internal/librariansrc/libbench/bench.go`'s
// `populate` copies it to `TrialRecord.SearchExhausted`. Both rows already hold the
// `TrialRecord`, so no field is added and nothing outside the path decides it.
func whatWasGraded(rec libbench.TrialRecord) gradedText {
	if rec.SearchExhausted {
		return productsRefusal
	}
	return modelsProse
}

// sayWhatWasGraded prints which text the row's assertions were applied to, and returns it.
//
// It prints on BOTH outcomes. A line that appears only on the refusal would make its absence
// the signal, and an absent line is what let this go unnoticed for two runs.
func sayWhatWasGraded(t *testing.T, caseName string, rec libbench.TrialRecord) gradedText {
	t.Helper()
	g := whatWasGraded(rec)
	if g == productsRefusal {
		t.Logf("case=%s GRADED %s: the coverage rule stopped the loop after %d search(es) and "+
			"the answer is Shoka's own not-found statement. Nothing here is a judgement of "+
			"what the configured model writes.", caseName, g, len(rec.Coverage))
		return g
	}
	t.Logf("case=%s GRADED %s: the loop returned what the model wrote, so the assertions "+
		"below are about the configured model's own output.", caseName, g)
	return g
}

// liveBackendObservedItsSubject is the decision TestLibrarianGate_LiveBackend makes.
//
// # A refusal does NOT satisfy this row, and the reason is what the row is for
//
// Its subject, in its own words, is "that ask_the_librarian's real code path returns a
// non-empty, control-token-free, harmony-free answer against the model the deployment is
// configured with", and it is registered TUNED to the LLM role through `smoke`'s
// `stripped_clean` element — `chatleak`'s catalogue is one chat template's syntax.
//
// On a detector-carried refusal three of its four assertions become vacuous at once:
// `rec.Empty` is false of Shoka's string, `rec.StrippedClean` is true of a string no chat
// template produced, and `assertNoFabricatedCitation` passes because the not-found statement
// cites nothing. Only `assertJudgeAnswered` still says something, and that is about the
// ranking judge rather than about this row's subject. So the row prints PASS having checked
// its subject against a text the model did not write, which is exactly what
// `manifest/never.md` means by "a test that could not run is not a test that passed".
//
// # What a red means here
//
// NOT that the product is broken, and not that the model is. It means the observation was
// not obtained: the model chose queries narrow enough that the corpus answered none of them,
// the detector fired correctly, and there was no model prose to judge. That is the same kind
// of red as an unmet rung — a statement about what went unchecked — and the failure message
// says so rather than leaving a reader to conclude the backend leaks control tokens.
func liveBackendObservedItsSubject(rec libbench.TrialRecord) bool {
	return whatWasGraded(rec) == modelsProse
}

// drawOutcome is what one draw of a multi-draw temporal gate yielded.
type drawOutcome int

const (
	// drawGradeable: there is an answer of the model's to grade.
	drawGradeable drawOutcome = iota
	// drawVoid: nothing this rubric asks about was produced, so the draw decides
	// nothing in either direction.
	drawVoid
)

// temporalDrawOutcome is the decision runTemporalGate makes per draw.
//
// # A detector-carried refusal is a VOID draw, not a failed one
//
// The rubric asks whether a same-day supersession was disclosed — `says_current_bare`,
// `not_stale_current`, `discloses_change`. A draw the detector ended contains no synthesis at
// all, so all three are false because nothing was written, not because the tie-break failed
// to surface the corrective document. Counting that as a failed draw is what makes the gate's
// own diagnosis wrong: with every draw refused it reports "rubric failed on EVERY independent
// state draw — corrective doc absent means selection regressed", which names a regression that
// the run produced no evidence for.
//
// The row already has this category and already handles it correctly for its other member:
// an EMPTY answer is redrawn rather than counted, because "a draw with nothing to grade is
// not a draw that failed". A refusal is the same category — the loop returned successfully
// and there is simply no model answer in it — so it is treated the same way, and the
// all-void case fails naming what was not observed instead of naming the tie-break.
func temporalDrawOutcome(rec libbench.TrialRecord) drawOutcome {
	if whatWasGraded(rec) == productsRefusal {
		return drawVoid
	}
	return drawGradeable
}

// TestGate_ALiveRowSaysWhoseTextItGraded is the pin, over recorded trials, hermetically.
//
// It runs the two rows' own decisions — the functions the rows call, not copies of them —
// over a trial the model answered and a trial the detector ended, and requires the two to
// come out differently. A break that makes them indistinguishable turns it red.
//
// It does NOT duplicate `TestGate_AnUnanswerableQuestionIsDeclined`'s distinction. That one
// asserts the `declined` ELEMENT is satisfied by either half; this one asserts that two rows
// whose subject is the model's own output report the two halves differently. Same fact, two
// unrelated questions about it.
func TestGate_ALiveRowSaysWhoseTextItGraded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_ALiveRowSaysWhoseTextItGraded")()
	// Both records are the shape `populate` builds. Only the one field differs, which is
	// the point: nothing else in a trial says whose text the answer is.
	answered := libbench.TrialRecord{
		Case:          "smoke",
		Answer:        "The build tool is fuigo, per docs/backend-stack.md.",
		StrippedClean: true,
	}
	refused := libbench.TrialRecord{
		Case: "smoke",
		Answer: "Searched 2 queries and did not find material answering this question.\n\n" +
			"Queries issued: \"toolchain instructions\", \"toolchain\"\n",
		StrippedClean:   true,
		SearchExhausted: true,
	}

	t.Run("the fact separates them", func(t *testing.T) {
		assert.Equal(t, modelsProse, whatWasGraded(answered))
		assert.Equal(t, productsRefusal, whatWasGraded(refused))
		assert.NotEqual(t, whatWasGraded(answered).String(), whatWasGraded(refused).String(),
			"the two must not print the same line")
	})

	t.Run("LiveBackend observes its subject on one and not the other", func(t *testing.T) {
		assert.True(t, liveBackendObservedItsSubject(answered),
			"the model wrote the answer, so the row's tuned control-token assertion is about it")
		assert.False(t, liveBackendObservedItsSubject(refused),
			"the row's subject is what the CONFIGURED MODEL writes, and this answer is Shoka's; "+
				"passing here is passing on a string no chat template produced")
	})

	t.Run("a temporal draw is gradeable on one and void on the other", func(t *testing.T) {
		assert.Equal(t, drawGradeable, temporalDrawOutcome(answered))
		assert.Equal(t, drawVoid, temporalDrawOutcome(refused),
			"a draw the detector ended contains no synthesis, so it decides the tie-break "+
				"in neither direction")
	})

	// The four rubric details the temporal rubric grades are all false on the refused
	// record for the same reason — nothing was written — which is what makes counting it
	// as a failed draw a false diagnosis rather than a harsh one.
	assert.Empty(t, refused.Grade.Details,
		"a refused draw carries no rubric verdict of the model's to weigh")
}

// TestGate_BothLiveRowsAskWhoseTextTheyGraded observes the WIRING, which the test above
// cannot.
//
// The two rows are live: they call the configured backend, so no hermetic test can watch
// them decide. A pin that only exercised the functions would go on passing after a row
// stopped calling one, which is the failure `manifest/never.md` means by "break the wiring,
// not the function" — and it is the failure this whole item is: the rows held the fact and
// did not read it.
//
// So the source is read, as `TestTheOrdinarySuiteSelectsEveryLadderRow` reads the CI
// script's own text for the same reason. This is a weaker check than watching a call
// happen and it is not offered as more: it establishes that the call site exists in the
// row's body, not that it is reached on every path.
// liveGateFunctionBody is one function's source text out of librarian_livegate_test.go.
//
// It is package-level rather than a closure because two pins need it — this file's wiring
// check and coveragereach_test.go's — and a second regexp for the same job is a second thing
// to keep true.
func liveGateFunctionBody(t *testing.T, fn string) string {
	t.Helper()
	src, err := os.ReadFile("librarian_livegate_test.go")
	require.NoError(t, err, "the live rows live here; if this file moved, move these pins with it")
	re := regexp.MustCompile(`(?ms)^func ` + regexp.QuoteMeta(fn) + `\(.*?\n^}`)
	m := re.FindString(string(src))
	require.NotEmpty(t, m, "%s is no longer declared in librarian_livegate_test.go", fn)
	return m
}

func TestGate_BothLiveRowsAskWhoseTextTheyGraded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGate_BothLiveRowsAskWhoseTextTheyGraded")()
	body := func(fn string) string { return liveGateFunctionBody(t, fn) }

	for _, c := range []struct{ fn, calls, why string }{
		{"TestLibrarianGate_LiveBackend", "sayWhatWasGraded",
			"the row must print whose text it graded, on both outcomes"},
		{"TestLibrarianGate_LiveBackend", "liveBackendObservedItsSubject",
			"and refuse to report a pass of its subject against the product's refusal"},
		{"runTemporalGate", "sayWhatWasGraded",
			"the temporal rows must print it per draw"},
		{"runTemporalGate", "temporalDrawOutcome",
			"and treat a draw the detector ended as void rather than failed"},
	} {
		// Truef rather than Containsf: the haystack is a whole function body, and a
		// failure message that prints it is unreadable exactly when it is being read.
		assert.Truef(t, strings.Contains(body(c.fn), c.calls+"("),
			"%s no longer calls %s — %s", c.fn, c.calls, c.why)
	}
}
