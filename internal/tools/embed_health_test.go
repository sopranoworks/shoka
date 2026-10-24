package tools

import (
	"context"
	"testing"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
)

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
