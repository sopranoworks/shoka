package config

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestEmbedding_EmbeddingKeyLoads proves open.md item BT's rename: the CURRENT
// spelling, `librarian.embedding`, decodes into the same struct the old
// `librarian.embedding` spelling always did.
func TestEmbedding_EmbeddingKeyLoads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_EmbeddingKeyLoads")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-nomic-embed-text-v1.5
    embedding_base_url: http://localhost:1234/v1
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.Embedding.Enabled)
	assert.Equal(t, "text-embedding-nomic-embed-text-v1.5", cfg.Librarian.Embedding.EmbeddingModel)
	assert.Equal(t, "http://localhost:1234/v1", cfg.Librarian.Embedding.EmbeddingBaseURL)
}

// TestLegacyKey_OldSpellingStillLoads_NoWarning proves the other half of BT's
// decision: the OLD `librarian.classifier` spelling is accepted at load, not
// refused, with no warning mechanism invoked — Load returns a plain nil error,
// which is the only channel a warning could ride on here.
func TestLegacyKey_OldSpellingStillLoads_NoWarning(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLegacyKey_OldSpellingStillLoads_NoWarning")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.Embedding.Enabled)
	assert.Equal(t, "text-embedding-3-small", cfg.Librarian.Embedding.EmbeddingModel)
}

// TestLegacyKey_BothSpellingsAtOnceIsRejected proves acceptLegacyClassifierKey's
// narrow scope: it is a silent RENAME, not a merge, so a file spelling the block
// both ways is left for strict decoding to reject `classifier` as unknown.
func TestLegacyKey_BothSpellingsAtOnceIsRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLegacyKey_BothSpellingsAtOnceIsRejected")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-3-small
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "classifier")
}

// TestAcceptLegacyClassifierKey_NoOpCases pins the function to data it must
// leave untouched: malformed YAML (so strict decoding's own error, with its
// own line number, is what a genuine mistake ever produces) and a file with
// no librarian block, no classifier key, or nothing to rename at all.
func TestAcceptLegacyClassifierKey_NoOpCases(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAcceptLegacyClassifierKey_NoOpCases")()
	cases := []string{
		"not: [valid: yaml",
		"",
		"server:\n  http:\n    listen: \":8080\"\n",
		"librarian:\n  provider: openai\n",
		"librarian:\n  embedding:\n    enabled: true\n",
	}
	for _, in := range cases {
		out := acceptLegacyClassifierKey([]byte(in))
		assert.Equal(t, in, string(out), "input: %q", in)
	}
}

func TestEmbedding_AbsentIsDisabled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_AbsentIsDisabled")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
`)
	require.NoError(t, err)
	assert.False(t, cfg.Librarian.Embedding.Enabled)
}

func TestEmbedding_EnabledLoads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_EnabledLoads")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-nomic-embed-text-v1.5
    embedding_base_url: http://localhost:1234/v1
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.Embedding.Enabled)
	assert.Equal(t, "text-embedding-nomic-embed-text-v1.5", cfg.Librarian.Embedding.EmbeddingModel)
	assert.Equal(t, "http://localhost:1234/v1", cfg.Librarian.Embedding.EmbeddingBaseURL)
}

func TestEmbedding_EnabledMissingEmbeddingModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_EnabledMissingEmbeddingModel")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "embedding_model")
}

func TestEmbedding_ProviderDefaultsToParent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_ProviderDefaultsToParent")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.Equal(t, "openai", cfg.Librarian.Embedding.ResolvedProvider(cfg.Librarian.Provider))
}

func TestEmbedding_ExplicitProviderOverridesParent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_ExplicitProviderOverridesParent")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: gemini
  model: gemini-2.5-flash
  embedding:
    enabled: true
    provider: openai
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.Equal(t, "openai", cfg.Librarian.Embedding.ResolvedProvider(cfg.Librarian.Provider))
}

func TestEmbedding_AnthropicProviderRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_AnthropicProviderRejected")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: anthropic
  model: claude-3-5-haiku-latest
  embedding:
    enabled: true
    embedding_model: some-model
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not support embeddings")
}

func TestEmbedding_DisabledSkipsValidation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_DisabledSkipsValidation")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: false
`)
	require.NoError(t, err)
	assert.False(t, cfg.Librarian.Embedding.Enabled)
}

// TestEmbedding_InFlightIsAKeyAndNegativeIsRejected (2026-08-30, "dispatch the work"):
// `in_flight` is read from the embedding role block; an absent key is zero — "the client's
// default", resolved by internal/libconfig and not here, so that internal/config keeps
// carrying no dependency on pkg/librarian — and a negative value is a load error that
// names the key.
func TestEmbedding_InFlightIsAKeyAndNegativeIsRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEmbedding_InFlightIsAKeyAndNegativeIsRejected")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-3-small
    in_flight: 4
`)
	require.NoError(t, err)
	assert.Equal(t, 4, cfg.Librarian.Embedding.InFlight)

	absent, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.Equal(t, 0, absent.Librarian.Embedding.InFlight, "absent is zero: the client's default, resolved by the owner")

	_, err = loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  embedding:
    enabled: true
    embedding_model: text-embedding-3-small
    in_flight: -1
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "librarian.embedding.in_flight")
}
