package config

import (
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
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
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_EachRolesKeyBoundsThatRoleAndNoOther")()
	cfg, err := loadYAML(t, aboundPerRoleBase+`
librarian:
  enabled: true
  provider: openai
  model: gpt-4o
  context_tokens: 111111
  rerank_url: "http://127.0.0.1:8090/v1/rerank"
  rerank_model: bge-reranker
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
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_OneRolesKeySetAloneMovesNoOther")()
	for _, tc := range []struct {
		role, key string
		read      func(*Config) (int, int, int)
	}{
		{"embedder", "  classifier:\n    enabled: true\n    embedding_model: m\n    embedding_input_tokens: 4444",
			func(c *Config) (int, int, int) {
				return c.Librarian.Classifier.EmbeddingInputTokens, c.Librarian.RerankInputTokens, c.Librarian.ContextTokens
			}},
		{"rerank", "  rerank_url: \"http://127.0.0.1:8090/v1/rerank\"\n  rerank_model: bge-reranker\n  rerank_input_tokens: 4444",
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
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_MaxInputTokensIsRejected")()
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
	defer testspan.Open(t, testspan.Assert, "TestABoundPerRole_ANegativeBoundIsRejected")()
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
	defer testspan.Open(t, testspan.Assert, "TestInFlightPerRole_EachRolesKeyBoundsThatRoleAndNoOther")()
	cfg, err := loadYAML(t, aboundPerRoleBase+`
librarian:
  enabled: true
  provider: openai
  model: gpt-4o
  in_flight: 5
  rerank_url: "http://127.0.0.1:8090/v1/rerank"
  rerank_model: bge-reranker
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
	defer testspan.Open(t, testspan.Assert, "TestInFlightPerRole_OneRolesKeySetAloneMovesNoOther")()
	for _, tc := range []struct {
		role, key string
		read      func(*Config) (int, int, int)
	}{
		{"chat", "  in_flight: 4",
			func(c *Config) (int, int, int) {
				return c.Librarian.InFlight, c.Librarian.RerankInFlight, c.Librarian.Classifier.InFlight
			}},
		{"rerank", "  rerank_url: \"http://127.0.0.1:8090/v1/rerank\"\n  rerank_model: bge-reranker\n  rerank_in_flight: 4",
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
	defer testspan.Open(t, testspan.Assert, "TestInFlightPerRole_ANegativeCountIsRejectedNamingTheKey")()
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

// The ranking judge is provider-shaped (2026-09-07): `rerank_provider` selects the service,
// an absent value is `crossencoder`, and each provider's required key is refused at load.
// What these pin is the CONFIGURATION's reading of the block — what is a judge, which
// provider it is, and what is refused before anything is built.
//
// # The rule they pin, and what it replaced (2026-09-08)
//
// **The operator says where the ranking goes and which model it asks — except when the
// ranking service is the same VENDOR as the chat model, where the chat block's own
// address and model stand in.** `crossencoder`, `voyage` and `cohere` are nobody's chat
// vendor, so both keys are required of them; `google` is Google's ranking service and
// Google is a chat vendor, so under `provider: gemini` both keys may be absent and mean
// the chat block's; `self` requires both because they are the writer's.
//
// What each of these used to assert instead, and why that is no longer right:
//
//   - `voyage` and `cohere` needed only `rerank_model`, and an absent `rerank_url` meant
//     the vendor's documented endpoint. That default belongs to pkg/librarian/llm, whose
//     caller need not be a configuration file; a deployment inheriting a vendor's address
//     silently is also what made the credential rule ambiguous, since which credential is
//     sent depends on whose address it is.
//   - `crossencoder` needed only `rerank_url`, and `rerank_model` was optional. The
//     provider still SENDS the model only when set — a single-model server may reject one
//     — but the key is now stated rather than defaulted, which is the same rule as every
//     other provider's rather than that one's exception.
//   - `google` needed only `rerank_project`. It still does; what is added is the address
//     and the model, which it may inherit and only from its own vendor's chat block.
//   - `self` inherited `base_url` and `model` from the chat block when absent. That is
//     removed: a deployment that named neither had its ANSWERING model writing a
//     hypothetical for every search, at that model's price, with nothing saying so.

func TestRerankProvider_AbsentIsSystemOneAndAnAddressAloneIsAJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankProvider_AbsentIsSystemOneAndAnAddressAloneIsAJudge")()
	c := LLMConfig{Provider: "openai", Model: "m", RerankURL: "http://127.0.0.1:8090/v1/rerank", RerankModel: "bge-reranker"}
	require.NoError(t, c.Validate())
	assert.True(t, c.JudgeConfigured(), "an address alone is a judge, as it has been since 2026-08-07")
	assert.Equal(t, "systemone", c.ResolvedRerankProvider(),
		"an absent rerank_provider is the decision model (2026-10-19; it was crossencoder before)")

	none := LLMConfig{Provider: "openai", Model: "m", RerankModel: "m"}
	require.NoError(t, none.Validate())
	assert.False(t, none.JudgeConfigured(), "a model alone is no judge: the other keys have no effect without one")

	ws := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "  ", RerankURL: " "}
	assert.False(t, ws.JudgeConfigured(), "whitespace is neither a provider nor an address")
}

// TestRerankProvider_SystemOneIsTheDefaultAndCrossEncoderIsNamed: the
// decision-model wire is a ranking wire like the others - it takes an address, its model is
// optional (the endpoint has a default of its own and the field is left out when empty) - and
// an address alone is it since 2026-10-19, and the cross-encoder is the one that is named.
func TestRerankProvider_SystemOneIsTheDefaultAndCrossEncoderIsNamed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankProvider_SystemOneIsTheDefaultAndCrossEncoderIsNamed")()
	const addr = "http://127.0.0.1:11434/v1/systemone"
	c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "systemone", RerankURL: addr}
	require.NoError(t, c.Validate(), "an address and nothing else, as for crossencoder")
	assert.True(t, c.JudgeConfigured())
	assert.Equal(t, "systemone", c.ResolvedRerankProvider())

	c.RerankModel = "d1-3b"
	require.NoError(t, c.Validate())

	noAddr := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "systemone", RerankModel: "d1-3b"}
	err := noAddr.Validate()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "librarian.rerank_url")

	byAddress := LLMConfig{Provider: "openai", Model: "m", RerankURL: addr}
	assert.Equal(t, "systemone", byAddress.ResolvedRerankProvider(), "the default is the decision model")

	named := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "crossencoder", RerankURL: "http://127.0.0.1:8090/v1/rerank"}
	require.NoError(t, named.Validate())
	assert.Equal(t, "crossencoder", named.ResolvedRerankProvider(), "the cross-encoder is still a provider, named")
}

func TestRerankProvider_AProviderNamedAloneIsAJudge(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankProvider_AProviderNamedAloneIsAJudge")()
	c := LLMConfig{Provider: "anthropic", Model: "m", RerankProvider: "voyage",
		RerankURL: "https://rerank.example.invalid/v1/rerank", RerankModel: "rerank-2.5"}
	require.NoError(t, c.Validate())
	assert.True(t, c.JudgeConfigured(), "a provider named is a judge")
	assert.Equal(t, "voyage", c.ResolvedRerankProvider())
}

// TestRerank_ARankingWireTakesAnAddress (2026-09-08) replaces
// TestRerank_ADedicatedRankingServiceTakesBothKeys.
//
// **What that test used to assert**: that `crossencoder`, `voyage` and `cohere` each
// required BOTH `rerank_url` and `rerank_model`.
//
// **Why the model half is no longer right**: `rerank_model` is required only where the
// service applies no default of its own (`wireAppliesNoDefaultModel`). `voyage` and
// `cohere` take a model in every request and publish no default, so they still state it;
// `crossencoder` serves one model and the field is omitted from the request when the key
// is empty, so an operator with a single-model `/v1/rerank` server states an address and
// nothing else — which is what every deployment since 2026-08-07 has written.
//
// The ADDRESS half stands for all three, and for `google`, and is unchanged.
func TestRerank_ARankingWireTakesAnAddress(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_ARankingWireTakesAnAddress")()
	const addr = "https://rerank.example.invalid/v1/rerank"
	for _, prov := range []string{"crossencoder", "voyage", "cohere"} {
		t.Run(prov+": no address is refused naming rerank_url", func(t *testing.T) {
			c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: prov, RerankModel: "rm"}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "librarian.rerank_url")
			assert.Contains(t, err.Error(), "address", "the message says what to set, not only which key")
		})
		t.Run(prov+": the chat block is not inherited", func(t *testing.T) {
			// A chat address and a chat model are present and they are not this
			// wire's: a ranking wire is nobody's chat block.
			c := LLMConfig{Provider: "openai", Model: "gpt-4o", BaseURL: "https://chat.example.invalid/v1",
				RerankProvider: prov}
			require.Error(t, c.Validate())
		})
	}

	t.Run("voyage and cohere state a model, because their services publish none", func(t *testing.T) {
		for _, prov := range []string{"voyage", "cohere"} {
			c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: prov, RerankURL: addr}
			err := c.Validate()
			require.Error(t, err, "rerank_provider %q", prov)
			assert.Contains(t, err.Error(), "librarian.rerank_model")
			assert.Contains(t, err.Error(), "no default",
				"the refusal says WHY the key cannot be omitted for this wire")

			c.RerankModel = "rm"
			require.NoError(t, c.Validate())
		}
	})

	t.Run("crossencoder needs no model, because a single-model server applies its own", func(t *testing.T) {
		// What a deployment running a /v1/rerank server writes since 2026-10-19: the
		// provider is named, because an address alone is the decision model now.
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "crossencoder", RerankURL: "http://127.0.0.1:8090/v1/rerank"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "crossencoder", c.ResolvedRerankProvider())
		assert.True(t, c.JudgeConfigured())
	})
}

// TestRerank_TheCloudRankingApiIsAWireAndInheritsNothing (2026-09-08) replaces
// TestRerank_TheCloudRankingApiIsADedicatedServiceAndInheritsNothing, which itself replaced
// TestRerank_TheChatVendorsOwnRankingInheritsOnlyFromThatVendor.
//
// **What the previous version asserted that is no longer right**: that `rerank_model` was
// required of `google` under its own vendor's chat block. The Ranking API applies its own
// current default when `model` is absent — the request already omits the field
// (rank_google.go, body) — so the key is optional for this wire. What stands, and is what
// both replacements were written for, is that NOTHING of a chat block ever stands in for a
// ranking wire's keys.
func TestRerank_TheCloudRankingApiIsAWireAndInheritsNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_TheCloudRankingApiIsAWireAndInheritsNothing")()
	const addr = "https://discoveryengine.example.invalid/v1:rank"
	t.Run("the address is required under its own vendor's chat block too", func(t *testing.T) {
		c := LLMConfig{Provider: "gemini", Model: "gemini-2.5-flash", RerankProvider: "google", RerankProject: "my-project"}
		err := c.Validate()
		require.Error(t, err, "a gemini chat block stood in for the Ranking API's address")
		assert.Contains(t, err.Error(), "librarian.rerank_url")

		c.RerankURL = addr
		require.NoError(t, c.Validate(), "the model is optional: the service applies its own default")
		assert.Equal(t, "google", c.ResolvedRerankProvider())
	})
	t.Run("and the chat model never becomes the ranking model", func(t *testing.T) {
		c := LLMConfig{Provider: "gemini", Model: "gemini-2.5-flash", RerankProvider: "google",
			RerankProject: "p", RerankURL: addr}
		require.NoError(t, c.Validate())
		// The absent key means the FIELD IS OMITTED and the service decides, which is
		// the only thing an absent model may mean. Nothing here supplies a name, and
		// internal/libconfig supplies none either (owner_test.go).
		assert.Empty(t, c.RerankModel)
	})
	t.Run("the project is asked of this wire and of no other", func(t *testing.T) {
		c := LLMConfig{Provider: "gemini", Model: "m", RerankProvider: "google", RerankURL: addr}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_project")

		ok := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "voyage",
			RerankURL: addr, RerankModel: "rm"}
		require.NoError(t, ok.Validate())
		ok.RerankProject = "p"
		err = ok.Validate()
		require.Error(t, err, "the project reached a wire that does not send it")
		assert.Contains(t, err.Error(), "librarian.rerank_project")
	})
	t.Run("gemini as a rerank provider is the chat wire, not the Ranking API", func(t *testing.T) {
		// The two spellings are different words in disjoint sets, which is what keeps
		// either from quietly becoming the other.
		c := LLMConfig{Provider: "gemini", Model: "gemini-2.5-flash", RerankProvider: "gemini",
			Classifier: ClassifierConfig{Enabled: true, EmbeddingModel: "embed-m"}}
		require.NoError(t, c.Validate(), "the chat wire's own name needs no ranking key")
		require.Error(t, LLMConfig{Provider: "gemini", Model: "m", RerankProvider: "gemini",
			RerankProject: "p", Classifier: ClassifierConfig{Enabled: true, EmbeddingModel: "e"}}.Validate(),
			"rerank_project reached a name that sends no ranking request")
	})
}

// TestRerank_AChatWireNamedRanksWithThatWiresModel (2026-09-08) replaces
// TestRerank_AChatVendorNamedIsSelfWithThatVendorsModel — the same three names, read as
// WIRES rather than as aliases for a `self` that no longer exists.
//
// **What the previous version asserted that is no longer right**: two of its subtests
// refused `rerank_chat_provider` and `rerank_wire` for these names. Both keys are gone from
// the configuration entirely, so a configuration carrying either is refused by the strict
// decode rather than by this rule — see TestRerank_TheRetiredKeysAreRejectedAtLoad.
func TestRerank_AChatWireNamedRanksWithThatWiresModel(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_AChatWireNamedRanksWithThatWiresModel")()
	// The classifier names its own provider: it inherits the chat one otherwise, and
	// anthropic has no embeddings, which is a fact about that block and not about this
	// rule.
	on := ClassifierConfig{Enabled: true, Provider: "openai", EmbeddingModel: "embed-m"}
	for _, wire := range []string{"anthropic", "openai", "gemini"} {
		t.Run(wire+": the same wire as the chat block needs no key at all", func(t *testing.T) {
			c := LLMConfig{Provider: wire, Model: "chat-m", RerankProvider: wire, Classifier: on}
			require.NoError(t, c.Validate())
			assert.True(t, c.JudgeConfigured(), "a wire named is a judge")
		})
		t.Run(wire+": a different wire states the writer's model", func(t *testing.T) {
			chat := "openai"
			if wire == "openai" {
				chat = "gemini"
			}
			c := LLMConfig{Provider: chat, Model: "chat-m", RerankProvider: wire, Classifier: on}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "librarian.rerank_model")
			assert.Contains(t, err.Error(), wire, "the message names the wire whose model is wanted")

			c.RerankModel = "a-small-model"
			require.NoError(t, c.Validate(),
				"the ADDRESS stays optional: absent is that wire's own documented endpoint")
		})
		t.Run(wire+": without the classifier it is refused", func(t *testing.T) {
			c := LLMConfig{Provider: wire, Model: "chat-m", RerankProvider: wire}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "embedding.enabled")
		})
		t.Run(wire+": an address of the operator's is a supported configuration", func(t *testing.T) {
			// The name selects the SHAPE; the address says who speaks it. This is
			// what bare `self` used to be written as, and it is now the only way
			// to write it. Nothing infers the deployment from the address.
			c := LLMConfig{Provider: "openai", Model: "chat-m", RerankProvider: wire,
				RerankURL: "http://127.0.0.1:11434/v1", RerankModel: "a-small-model", Classifier: on}
			require.NoError(t, c.Validate())
		})
	}
}

// TestRerank_SelfIsRefusedAndNamesTheWireToWriteInstead (2026-09-08) replaces
// TestRerankProviderSelf_NeedsTheVectorsAndOwnsItsOwnKey, which is removed with the value
// it pinned.
//
// **What that test used to assert**: that `rerank_provider: self` was a value — a judge
// needing `classifier.enabled`, `rerank_url`, `rerank_model` and its own
// `rerank_chat_provider` naming the chat wire the address spoke.
//
// **Why that is no longer right**: with the name being the wire, "an address, a model, and
// a key naming the chat wire" IS "the chat wire's name, with an address". The two are the
// same configuration written twice, so the word is refused rather than kept as a second
// spelling — a second value meaning the first is exactly the duplication this rule removes.
// The JUDGE is untouched: it is still built out of a writer and the index's embedder
// (pkg/search, Hypothetical), and it is still reached by naming a chat wire.
func TestRerank_SelfIsRefusedAndNamesTheWireToWriteInstead(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_SelfIsRefusedAndNamesTheWireToWriteInstead")()
	on := ClassifierConfig{Enabled: true, Provider: "openai", EmbeddingModel: "embed-m"}

	t.Run("it is refused however completely it is written", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self",
			RerankURL: "http://127.0.0.1:11434/v1", RerankModel: "a-small-local-model", Classifier: on}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_provider")
		assert.Contains(t, err.Error(), "self")
	})

	t.Run("and the refusal names the wire to write instead", func(t *testing.T) {
		err := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self", Classifier: on}.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "openai",
			"an OpenAI-shaped local server is what self addressed, and that is what to write")
		assert.Contains(t, err.Error(), "librarian.rerank_url",
			"and the address it is written with")
	})

	t.Run("what it used to express is written with the wire's name", func(t *testing.T) {
		// The exact configuration the old `self` + `rerank_chat_provider: openai`
		// pair described: a local chat server writing the hypothetical answer.
		c := LLMConfig{Provider: "anthropic", Model: "claude-x", RerankProvider: "openai",
			RerankURL: "http://127.0.0.1:11434/v1", RerankModel: "a-small-local-model", Classifier: on}
		require.NoError(t, c.Validate())
		assert.True(t, c.JudgeConfigured())
		assert.Equal(t, "openai", c.ResolvedRerankProvider())
	})
}

// TestRerank_TheRetiredKeysAreRejectedAtLoad (2026-09-08). `rerank_wire` and
// `rerank_chat_provider` are gone from LLMConfig, so the strict KnownFields decode refuses
// a configuration carrying either, naming the key and its line — the same mechanism that
// refuses `librarian.rerank` and `classifier.min_similarity`. Neither key ever shipped:
// both existed on one unmerged branch, which is why neither has a *Removed keys* entry and
// why the remedy is a troubleshooting row instead.
func TestRerank_TheRetiredKeysAreRejectedAtLoad(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_TheRetiredKeysAreRejectedAtLoad")()
	const base = `
server:
  http:
    listen: ":8080"
  mcp:
    plain:
      listen: ":8081"
storage:
  base_dir: "/tmp/shoka"
librarian:
  provider: openai
  model: gpt-4o
  rerank_url: "http://127.0.0.1:8090/v1/rerank"
`
	for _, key := range []string{"rerank_wire", "rerank_chat_provider"} {
		t.Run(key, func(t *testing.T) {
			_, err := loadYAML(t, base+"  "+key+": \"openai\"\n")
			require.Error(t, err, "a configuration carrying %s must not load", key)
			assert.Contains(t, err.Error(), key, "the refusal names the key")
		})
	}
	t.Run("and the same configuration without them loads", func(t *testing.T) {
		_, err := loadYAML(t, base)
		require.NoError(t, err)
	})
}

// TestRerank_TheNameIsTheWireSoAServerOfTheOperatorsNeedsNoOtherWord (2026-09-08) replaces
// TestRerank_TheProviderNameIsAFreeWord.
//
// **What that test used to assert**: that `rerank_provider` was a free word — a name
// Shoka had never heard of loaded as a ranking service, and `rerank_wire` said which shape
// it spoke.
//
// **Why that is no longer right**: the premise was wrong. With `rerank_url` given, the
// address is the operator's and the name carries the API shape and nothing else, so a
// server of the operator's is configured by naming the SHAPE it speaks. There was never a
// free word to resolve, and the second key only created the question it answered.
//
// The structural check STANDS: whether a name is a servable shape is not the configuration's
// business, so an unknown name still lands in the ranking arm and is refused by
// pkg/librarian/llm instead of at load.
func TestRerank_TheNameIsTheWireSoAServerOfTheOperatorsNeedsNoOtherWord(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerank_TheNameIsTheWireSoAServerOfTheOperatorsNeedsNoOtherWord")()
	t.Run("a ranking server of your own is a wire name and your address", func(t *testing.T) {
		// A server speaking Cohere's shape, run by the operator, with the operator's
		// own key: one key names the shape, one names the address.
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "cohere",
			RerankURL: "http://rank-box.internal:8080/v2/rerank", RerankModel: "bge-reranker-v2-m3"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "cohere", c.ResolvedRerankProvider())

		// And the plain /v1/rerank shape, which is what `crossencoder` names, with no
		// model at all.
		plain := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "crossencoder",
			RerankURL: "http://rank-box.internal:8080/v1/rerank"}
		require.NoError(t, plain.Validate())
	})
	t.Run("a chat server of your own is a chat wire name and your address", func(t *testing.T) {
		c := LLMConfig{Provider: "anthropic", Model: "claude-x", RerankProvider: "openai",
			RerankURL: "http://127.0.0.1:11434/v1", RerankModel: "a-small-local-model",
			Classifier: ClassifierConfig{Enabled: true, Provider: "openai", EmbeddingModel: "e"}}
		require.NoError(t, c.Validate())
	})
	t.Run("a name that is no wire is not refused at load", func(t *testing.T) {
		// The refusal belongs to the layer that cannot serve the shape
		// (pkg/librarian/llm, NewRanker). The file is valid; the judge is a
		// recorded failure rather than a server that will not start.
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box",
			RerankURL: "http://rank-box.internal:8080/v1/rerank"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "rank-box", c.ResolvedRerankProvider())
	})
	t.Run("no message enumerates the ranking services that exist", func(t *testing.T) {
		// A list of known names in prose is a closed list of the world.
		err := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box"}.Validate()
		require.Error(t, err)
		for _, name := range []string{"voyage", "cohere", "crossencoder", "google"} {
			assert.NotContains(t, err.Error(), name,
				"the refusal of a missing key named the wires Shoka happens to speak")
		}
	})
}

func TestRerankProvider_EachProvidersRequiredKeyIsRefusedAtLoad(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankProvider_EachProvidersRequiredKeyIsRefusedAtLoad")()
	const addr = "https://rerank.example.invalid/v1/rerank"
	for _, tc := range []struct {
		name string
		cfg  LLMConfig
		want string
	}{
		{"crossencoder needs rerank_url", LLMConfig{Provider: "openai", Model: "m", RerankProvider: "crossencoder", RerankModel: "m"}, "rerank_url"},
		{"voyage needs rerank_model", LLMConfig{Provider: "openai", Model: "m", RerankProvider: "voyage", RerankURL: addr}, "rerank_model"},
		{"cohere needs rerank_model", LLMConfig{Provider: "openai", Model: "m", RerankProvider: "cohere", RerankURL: addr}, "rerank_model"},
		{"google needs rerank_project", LLMConfig{Provider: "gemini", Model: "m", RerankProvider: "google", RerankURL: addr, RerankModel: "rm"}, "rerank_project"},
		{"rerank_project is the google wire's alone", LLMConfig{Provider: "openai", Model: "m", RerankProvider: "voyage", RerankURL: addr, RerankModel: "m", RerankProject: "p"}, "rerank_project"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.cfg.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	// **What this subtest used to assert** (as "the chat provider names are not ranking
	// providers"): that `rerank_provider: anthropic|openai|gemini` was REFUSED at load,
	// with a message naming "no ranking service" and listing the four to use instead.
	// It was then re-pinned (2026-09-08) as "self-rerank with that vendor", when the three
	// were read as aliases for `self`.
	//
	// **Why neither wording is right now**: `self` is gone, so these are not aliases for
	// anything — they are the three CHAT WIRES, and naming one selects the judge that
	// ranks with a chat model of that shape. The four-name list was a closed list of the
	// world and is gone with it.
	t.Run("the chat wire names rank with a chat model of that shape", func(t *testing.T) {
		on := ClassifierConfig{Enabled: true, EmbeddingModel: "embed-m"}
		for _, p := range []string{"anthropic", "openai", "gemini"} {
			c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: p,
				RerankModel: "a-writer", Classifier: on}
			require.NoError(t, c.Validate(), "rerank_provider %q", p)
			assert.True(t, c.JudgeConfigured())
			assert.Equal(t, p, c.ResolvedRerankProvider())
		}
	})
	t.Run("google with its project, address and model passes", func(t *testing.T) {
		c := LLMConfig{Provider: "gemini", Model: "m", RerankProvider: "google", RerankProject: "my-project",
			RerankURL: addr, RerankModel: "semantic-ranker-fast-004"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "google", c.ResolvedRerankProvider())
	})
}

// TestRerankInFlight_IsRefusedForAChatWire pins open.md items DE and ES: a chat-wire judge
// sends no ranking request, so `rerank_in_flight` bounds nothing for it — llm.NewRanker is
// never called on that arm — and the key is refused at load rather than resolved to a
// number that governs nothing, the same shape `rerank_project` is refused in for a
// non-google wire (TestRerankProvider_EachProvidersRequiredKeyIsRefusedAtLoad above).
func TestRerankInFlight_IsRefusedForAChatWire(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankInFlight_IsRefusedForAChatWire")()
	on := ClassifierConfig{Enabled: true, EmbeddingModel: "embed-m"}

	c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "openai",
		RerankModel: "a-writer", Classifier: on, RerankInFlight: 3}
	err := c.Validate()
	require.Error(t, err, "rerank_in_flight must be refused for a chat-wire judge")
	assert.Contains(t, err.Error(), "rerank_in_flight")
	assert.Contains(t, err.Error(), "librarian.in_flight")

	// Absent (zero) is the ordinary case and must still pass.
	c.RerankInFlight = 0
	require.NoError(t, c.Validate())

	// A RANKING wire is unaffected: the key bounds its own pool and is not refused.
	c2 := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "voyage",
		RerankURL: "https://rerank.example.invalid/v1/rerank", RerankModel: "rerank-2.5", RerankInFlight: 3}
	require.NoError(t, c2.Validate())
}

// TestRerankProvider_IsValidatedWhateverTheChatToolIs: the judge applies to every search,
// with the librarian off and no classifier included, so its keys are checked in that cell
// too — the way the classifier's are checked alone in its own.
func TestRerankProvider_IsValidatedWhateverTheChatToolIs(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRerankProvider_IsValidatedWhateverTheChatToolIs")()
	off := false
	c := baseValidConfig()
	c.Librarian = LLMConfig{Enabled: &off, RerankProvider: "voyage", RerankURL: "https://rerank.example.invalid/v1/rerank"}
	err := c.Validate()
	require.Error(t, err, "a judge that cannot be built must be refused at load, chat tool or no chat tool")
	assert.Contains(t, err.Error(), "rerank_model")

	c.Librarian = LLMConfig{Enabled: &off, RerankProvider: "voyage",
		RerankURL: "https://rerank.example.invalid/v1/rerank", RerankModel: "rerank-2.5"}
	require.NoError(t, c.Validate())
}
