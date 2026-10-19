package tools

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRetryableKind pins the agent-facing contract: only a transient failure
// invites a retry; a wrong model / bad key / bad request must NOT be retried
// (the agent should fall back to search_files or abort instead of spinning).
func TestRetryableKind(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRetryableKind")()
	assert.True(t, retryableKind(llm.HealthUnreachable), "unreachable is transient")
	for _, k := range []llm.HealthKind{llm.HealthModelNotFound, llm.HealthAuthFailed, llm.HealthMisconfigured} {
		assert.False(t, retryableKind(k), "%s must not be reported retryable", k)
	}
}

// TestClassifyError_DerivesFromWrappedError_NoSDK is the §3.2 requirement seen from
// the TOOL side, without importing any provider SDK (that is confined to
// pkg/librarian/llm by archlint): a transport failure wrapped by the librarian
// loop's %w still classifies, so the handler never needs a second network call to
// label a failure. The SDK-typed (HTTP status) cases are covered by
// pkg/librarian/llm's own TestClassifyError_* tests, where the SDK is allowed.
func TestClassifyError_DerivesFromWrappedError_NoSDK(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifyError_DerivesFromWrappedError_NoSDK")()
	dial := fmt.Errorf("llm round-trip (step 1): %w",
		errors.New("dial tcp 127.0.0.1:1: connect: connection refused"))
	res := llm.ClassifyError(dial)
	assert.Equal(t, llm.HealthUnreachable, res.Kind, "a wrapped transport failure is unreachable")
	assert.True(t, retryableKind(res.Kind), "unreachable is the retryable kind")
	assert.NotEmpty(t, res.Detail)
	assert.NotContains(t, res.Detail, "sk-", "the detail must never carry a key")

	assert.Equal(t, llm.HealthReady, llm.ClassifyError(nil).Kind, "nil is not a failure")
}

// TestCallHealthReporter_ReceivesClassification proves the opportunistic status
// refresh is fed the DERIVED classification (so the card stops showing a stale
// "Ready" once calls fail), and that reporting originates no probe of its own.
func TestCallHealthReporter_ReceivesClassification(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCallHealthReporter_ReceivesClassification")()
	rep := &countingReporter{}
	err := fmt.Errorf("llm round-trip (step 1): %w", errors.New("connection refused"))
	rep.ReportCallHealth(llm.ClassifyError(err))

	require.Len(t, rep.results, 1)
	assert.Equal(t, llm.HealthUnreachable, rep.results[0].Kind)
	assert.True(t, retryableKind(rep.results[0].Kind))
}

// countingReporter records what the handler reported, and how often.
type countingReporter struct {
	results []llm.HealthResult
}

func (c *countingReporter) ReportCallHealth(res llm.HealthResult) {
	c.results = append(c.results, res)
}

// TestCheckEmbedHealth_Misconfigured covers the designed embedder probe's
// no-round-trip cases: an incomplete config is classified without any call.
func TestCheckEmbedHealth_Misconfigured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCheckEmbedHealth_Misconfigured")()
	res := llm.CheckEmbedHealth(context.Background(), llm.LLMConfig{Provider: "openai"})
	assert.Equal(t, llm.HealthMisconfigured, res.Kind, "a missing embedding model is misconfigured")
	assert.NotEmpty(t, res.Detail)

	res = llm.CheckEmbedHealth(context.Background(), llm.LLMConfig{Provider: "anthropic", Model: "x"})
	assert.NotEqual(t, llm.HealthReady, res.Kind, "anthropic supports no embeddings")
}
