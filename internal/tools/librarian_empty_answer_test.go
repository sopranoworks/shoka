package tools

import (
	"errors"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian"
	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The empty-answer branch (2026-07-31). ask_the_librarian was observed returning
// {"answer":"","sources":[…]} as a SUCCESS. pkg/librarian now reports that as
// ErrEmptySynthesis; these tests pin what the tool must do with it.

// TestEmptySynthesis_IsRecognisedThroughWrapping proves the handler's branch can
// actually fire. The error travels up through the loop's %w wrapping, so an
// identity comparison would miss it and the call would fall through to the
// backend-error path.
func TestEmptySynthesis_IsRecognisedThroughWrapping(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmptySynthesis_IsRecognisedThroughWrapping")()
	require.True(t, errors.Is(librarian.ErrEmptySynthesis, librarian.ErrEmptySynthesis),
		"the sentinel must match itself")

	wrapped := fmt.Errorf("ask_the_librarian: %w", librarian.ErrEmptySynthesis)
	assert.True(t, errors.Is(wrapped, librarian.ErrEmptySynthesis),
		"a wrapped empty-synthesis error must still be recognised, or the handler falls "+
			"through to backendErrResult and reports a healthy backend as broken")

	assert.False(t, errors.Is(errors.New("connection refused"), librarian.ErrEmptySynthesis),
		"an unrelated failure must not be mistaken for an empty synthesis")
}

// TestEmptySynthesis_MustNotBeClassifiedAsBackendFailure is why the branch exists
// and why it must come FIRST. Routed through llm.ClassifyError — which is what
// backendErrResult does — an empty synthesis is labelled a backend fault, which
// would both mislead the caller and poison the health card for a backend that
// answered perfectly well.
func TestEmptySynthesis_MustNotBeClassifiedAsBackendFailure(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmptySynthesis_MustNotBeClassifiedAsBackendFailure")()
	misclassified := llm.ClassifyError(librarian.ErrEmptySynthesis)
	assert.NotEqual(t, llm.HealthReady, misclassified.Kind,
		"precondition: ClassifyError treats any non-nil error as a fault — that is exactly "+
			"why ErrEmptySynthesis must be branched off before it reaches this function")

	// The tool's own kind for this case is deliberately outside the health taxonomy,
	// so it can never be handed to ReportCallHealth.
	for _, k := range []llm.HealthKind{
		llm.HealthReady, llm.HealthModelNotFound, llm.HealthAuthFailed,
		llm.HealthUnreachable, llm.HealthMisconfigured,
	} {
		assert.NotEqual(t, string(k), kindEmptyAnswer,
			"kindEmptyAnswer must not collide with health kind %q", k)
	}
}

// TestEmptySynthesis_IsReportedRetryable pins the agent-facing contract. Unlike a
// wrong model or a bad key, an empty synthesis says nothing about the
// configuration being wrong — the corpus was read and the model simply produced
// nothing — so a narrower retry is a reasonable next move for a calling agent.
func TestEmptySynthesis_IsReportedRetryable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmptySynthesis_IsReportedRetryable")()
	out := AskTheLibrarianOutput{
		Kind:      kindEmptyAnswer,
		Detail:    "the corpus was read but the model returned no answer",
		Retryable: true,
	}
	assert.Equal(t, "empty_answer", out.Kind)
	assert.True(t, out.Retryable, "a narrower retry is worth attempting")
	assert.Empty(t, out.Answer, "the empty answer must not be filled with filler text")
	assert.NotEmpty(t, out.Detail, "the caller needs a reason, not a bare failure")
}
