package config

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestClassifier_EmbeddingKeyLoads proves open.md item BT's rename: the CURRENT
// spelling, `librarian.embedding`, decodes into the same struct the old
// `librarian.classifier` spelling always did.
func TestClassifier_EmbeddingKeyLoads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_EmbeddingKeyLoads")()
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
	assert.True(t, cfg.Librarian.Classifier.Enabled)
	assert.Equal(t, "text-embedding-nomic-embed-text-v1.5", cfg.Librarian.Classifier.EmbeddingModel)
	assert.Equal(t, "http://localhost:1234/v1", cfg.Librarian.Classifier.EmbeddingBaseURL)
}

// TestClassifier_OldSpellingStillLoads_NoWarning proves the other half of BT's
// decision: the OLD `librarian.classifier` spelling is accepted at load, not
// refused, with no warning mechanism invoked — Load returns a plain nil error,
// which is the only channel a warning could ride on here.
func TestClassifier_OldSpellingStillLoads_NoWarning(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_OldSpellingStillLoads_NoWarning")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.Classifier.Enabled)
	assert.Equal(t, "text-embedding-3-small", cfg.Librarian.Classifier.EmbeddingModel)
}

// TestClassifier_BothSpellingsAtOnceIsRejected proves acceptLegacyClassifierKey's
// narrow scope: it is a silent RENAME, not a merge, so a file spelling the block
// both ways is left for strict decoding to reject `classifier` as unknown.
func TestClassifier_BothSpellingsAtOnceIsRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_BothSpellingsAtOnceIsRejected")()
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

func TestClassifier_AbsentIsDisabled(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_AbsentIsDisabled")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
`)
	require.NoError(t, err)
	assert.False(t, cfg.Librarian.Classifier.Enabled)
}

func TestClassifier_EnabledLoads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_EnabledLoads")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-nomic-embed-text-v1.5
    embedding_base_url: http://localhost:1234/v1
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.Classifier.Enabled)
	assert.Equal(t, "text-embedding-nomic-embed-text-v1.5", cfg.Librarian.Classifier.EmbeddingModel)
	assert.Equal(t, "http://localhost:1234/v1", cfg.Librarian.Classifier.EmbeddingBaseURL)
}

func TestClassifier_EnabledMissingEmbeddingModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_EnabledMissingEmbeddingModel")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "embedding_model")
}

func TestClassifier_ProviderDefaultsToParent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_ProviderDefaultsToParent")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.Equal(t, "openai", cfg.Librarian.Classifier.ResolvedProvider(cfg.Librarian.Provider))
}

func TestClassifier_ExplicitProviderOverridesParent(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_ExplicitProviderOverridesParent")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: gemini
  model: gemini-2.5-flash
  classifier:
    enabled: true
    provider: openai
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.Equal(t, "openai", cfg.Librarian.Classifier.ResolvedProvider(cfg.Librarian.Provider))
}

func TestClassifier_AnthropicProviderRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_AnthropicProviderRejected")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: anthropic
  model: claude-3-5-haiku-latest
  classifier:
    enabled: true
    embedding_model: some-model
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not support embeddings")
}

func TestClassifier_DisabledSkipsValidation(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_DisabledSkipsValidation")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: false
`)
	require.NoError(t, err)
	assert.False(t, cfg.Librarian.Classifier.Enabled)
}

// TestClassifier_InFlightIsAKeyAndNegativeIsRejected (2026-08-30, "dispatch the work"):
// `in_flight` is read from the classifier block; an absent key is zero — "the client's
// default", resolved by internal/libconfig and not here, so that internal/config keeps
// carrying no dependency on pkg/librarian — and a negative value is a load error that
// names the key.
func TestClassifier_InFlightIsAKeyAndNegativeIsRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClassifier_InFlightIsAKeyAndNegativeIsRejected")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
    in_flight: 4
`)
	require.NoError(t, err)
	assert.Equal(t, 4, cfg.Librarian.Classifier.InFlight)

	absent, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
`)
	require.NoError(t, err)
	assert.Equal(t, 0, absent.Librarian.Classifier.InFlight, "absent is zero: the client's default, resolved by the owner")

	_, err = loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: text-embedding-3-small
    in_flight: -1
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "librarian.embedding.in_flight")
}
