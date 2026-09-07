package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A bound per role (2026-09-05). Three models — chat, embedder, reranker — with three
// input limits, and until now one setting between them, in a block that named neither the
// role it governed nor the one it sat under.
//
// What these hold is the shape, not a number: each role's key lands in that role's own
// field and moves no other, and the key that used to do all three jobs is REJECTED rather
// than quietly ignored, which is what strict decoding buys and what an alias would have
// thrown away.
//
// The two new keys were spelled `..._input_bytes` when this file was written and are
// `..._input_tokens` since 2026-09-05 (one-shape-for-three-roles). Only the spelling and
// the unit moved; every assertion below claims exactly what it claimed then. The unit
// itself is pinned in oneshape_test.go and, where it is spent, in internal/storage.

const aboundPerRoleBase = `
server:
  http:
    listen: ":8080"
  mcp:
    plain:
      listen: ":8081"
storage:
  base_dir: "/tmp/shoka"
`

// TestABoundPerRole_EachRolesKeyBoundsThatRoleAndNoOther is §4's first pin.
//
// Three distinct values, one per role, so no assertion can pass by coincidence: a wiring
// that crossed two of them would have to produce the other's number, and the numbers are
// not equal. It reads the CONFIG, which is where the three keys are separate; the wiring
// that carries each to its own client is one call each in internal/libconfig/owner.go and
// is held by internal/archlint/one_owner_test.go to live only there.
func TestABoundPerRole_EachRolesKeyBoundsThatRoleAndNoOther(t *testing.T) {
	cfg, err := loadYAML(t, aboundPerRoleBase+`
librarian:
  enabled: true
  provider: openai
  model: gpt-4o
  context_tokens: 111111
  rerank_url: "http://127.0.0.1:8090/v1/rerank"
  rerank_input_tokens: 2222
  classifier:
    enabled: true
    embedding_model: nomic-embed-text
    embedding_input_tokens: 3333
`)
	require.NoError(t, err)

	assert.Equal(t, 111111, cfg.Librarian.ContextTokens,
		"the chat window override is the chat role's, and it already existed")
	assert.Equal(t, 2222, cfg.Librarian.RerankInputTokens,
		"the rerank passage bound is the rerank role's")
	assert.Equal(t, 3333, cfg.Librarian.Classifier.EmbeddingInputTokens,
		"the embedder's input bound is the embedder's")
}

// TestABoundPerRole_OneRolesKeySetAloneMovesNoOther is the other half of the same claim,
// and it is the half a single all-three config cannot make: with only the embedder's key
// written, the other two roles must still read ZERO — their own "absent", not a value
// inherited from the one that was set.
func TestABoundPerRole_OneRolesKeySetAloneMovesNoOther(t *testing.T) {
	for _, tc := range []struct {
		role, key string
		read      func(*Config) (int, int, int)
	}{
		{"embedder", "  classifier:\n    enabled: true\n    embedding_model: m\n    embedding_input_tokens: 4444",
			func(c *Config) (int, int, int) {
				return c.Librarian.Classifier.EmbeddingInputTokens, c.Librarian.RerankInputTokens, c.Librarian.ContextTokens
			}},
		{"rerank", "  rerank_url: \"http://127.0.0.1:8090/v1/rerank\"\n  rerank_input_tokens: 4444",
			func(c *Config) (int, int, int) {
				return c.Librarian.RerankInputTokens, c.Librarian.Classifier.EmbeddingInputTokens, c.Librarian.ContextTokens
			}},
		{"chat", "  context_tokens: 4444",
			func(c *Config) (int, int, int) {
				return c.Librarian.ContextTokens, c.Librarian.Classifier.EmbeddingInputTokens, c.Librarian.RerankInputTokens
			}},
	} {
		t.Run(tc.role, func(t *testing.T) {
			cfg, err := loadYAML(t, aboundPerRoleBase+"librarian:\n  enabled: true\n  provider: openai\n  model: gpt-4o\n"+tc.key+"\n")
			require.NoError(t, err)
			set, otherA, otherB := tc.read(cfg)
			assert.Equal(t, 4444, set, "the %s's own key did not land in the %s's field", tc.role, tc.role)
			assert.Zero(t, otherA, "setting the %s's key moved another role's bound", tc.role)
			assert.Zero(t, otherB, "setting the %s's key moved another role's bound", tc.role)
		})
	}
}

// TestABoundPerRole_MaxInputTokensIsRejected is §4's second pin.
//
// The removed key must FAIL the load and the error must name it, because the whole value
// of removing rather than aliasing is that an operator learns something changed at
// config-check time rather than from an index silently rebuilt at another bound.
//
// What changed is no longer the unit — `embedding_input_tokens` is in tokens, as
// `max_input_tokens` was — but what Shoka DERIVES from it: the old key was multiplied by
// 3.0 bytes per token and discounted 0.9, so 2048 chunked at 5529 bytes and the same
// number now chunks at 2048. Same value, different bound, and the bound is a build
// condition. docs/OPERATIONS.md's *Removed keys* carries that.
func TestABoundPerRole_MaxInputTokensIsRejected(t *testing.T) {
	_, err := loadYAML(t, aboundPerRoleBase+`
librarian:
  enabled: true
  provider: openai
  model: gpt-4o
  classifier:
    enabled: true
    embedding_model: nomic-embed-text
    max_input_tokens: 2048
`)
	require.Error(t, err, "a config carrying the removed key must fail the load")
	assert.Contains(t, err.Error(), "max_input_tokens", "the error must name the removed key")
}

// TestABoundPerRole_ANegativeBoundIsRejected: a negative size is not an "absent" spelling,
// and in_flight already established that reading here.
func TestABoundPerRole_ANegativeBoundIsRejected(t *testing.T) {
	t.Run("embedder", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", Classifier: ClassifierConfig{
			Enabled: true, EmbeddingModel: "e", EmbeddingInputTokens: -1}}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "embedding_input_tokens")
	})
	t.Run("rerank", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankInputTokens: -1}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rerank_input_tokens")
	})
}

// The request pool (2026-09-07): three in_flight keys, one per role, in the same shape as
// the three input bounds above — each lands in its own field and moves no other, absent
// is zero (the role's default is pkg/librarian/llm's and is resolved by the owner), and
// negative is rejected naming the key.

func TestInFlightPerRole_EachRolesKeyBoundsThatRoleAndNoOther(t *testing.T) {
	cfg, err := loadYAML(t, aboundPerRoleBase+`
librarian:
  enabled: true
  provider: openai
  model: gpt-4o
  in_flight: 5
  rerank_url: "http://127.0.0.1:8090/v1/rerank"
  rerank_in_flight: 6
  classifier:
    enabled: true
    embedding_model: nomic-embed-text
    in_flight: 7
`)
	require.NoError(t, err)
	assert.Equal(t, 5, cfg.Librarian.InFlight, "the chat count is the chat role's")
	assert.Equal(t, 6, cfg.Librarian.RerankInFlight, "the ranking count is the rerank role's")
	assert.Equal(t, 7, cfg.Librarian.Classifier.InFlight, "the embedding count is the embedder's")
}

func TestInFlightPerRole_OneRolesKeySetAloneMovesNoOther(t *testing.T) {
	for _, tc := range []struct {
		role, key string
		read      func(*Config) (int, int, int)
	}{
		{"chat", "  in_flight: 4",
			func(c *Config) (int, int, int) {
				return c.Librarian.InFlight, c.Librarian.RerankInFlight, c.Librarian.Classifier.InFlight
			}},
		{"rerank", "  rerank_url: \"http://127.0.0.1:8090/v1/rerank\"\n  rerank_in_flight: 4",
			func(c *Config) (int, int, int) {
				return c.Librarian.RerankInFlight, c.Librarian.InFlight, c.Librarian.Classifier.InFlight
			}},
		{"embedder", "  classifier:\n    enabled: true\n    embedding_model: m\n    in_flight: 4",
			func(c *Config) (int, int, int) {
				return c.Librarian.Classifier.InFlight, c.Librarian.InFlight, c.Librarian.RerankInFlight
			}},
	} {
		t.Run(tc.role, func(t *testing.T) {
			cfg, err := loadYAML(t, aboundPerRoleBase+"librarian:\n  enabled: true\n  provider: openai\n  model: gpt-4o\n"+tc.key+"\n")
			require.NoError(t, err)
			set, otherA, otherB := tc.read(cfg)
			assert.Equal(t, 4, set, "the %s's own key did not land in the %s's field", tc.role, tc.role)
			assert.Zero(t, otherA, "setting the %s's key moved another role's count", tc.role)
			assert.Zero(t, otherB, "setting the %s's key moved another role's count", tc.role)
		})
	}
}

func TestInFlightPerRole_ANegativeCountIsRejectedNamingTheKey(t *testing.T) {
	t.Run("chat", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", InFlight: -1}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.in_flight")
	})
	t.Run("rerank", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankInFlight: -1}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_in_flight")
	})
}
