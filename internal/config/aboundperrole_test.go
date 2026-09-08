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

func TestRerankProvider_AbsentIsCrossEncoderAndAnAddressAloneIsAJudge(t *testing.T) {
	c := LLMConfig{Provider: "openai", Model: "m", RerankURL: "http://127.0.0.1:8090/v1/rerank", RerankModel: "bge-reranker"}
	require.NoError(t, c.Validate())
	assert.True(t, c.JudgeConfigured(), "an address alone is a judge, as it has been since 2026-08-07")
	assert.Equal(t, "crossencoder", c.ResolvedRerankProvider(),
		"an absent rerank_provider is the provider every existing rerank_url configuration runs")

	none := LLMConfig{Provider: "openai", Model: "m", RerankModel: "m"}
	require.NoError(t, none.Validate())
	assert.False(t, none.JudgeConfigured(), "a model alone is no judge: the other keys have no effect without one")

	ws := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "  ", RerankURL: " "}
	assert.False(t, ws.JudgeConfigured(), "whitespace is neither a provider nor an address")
}

func TestRerankProvider_AProviderNamedAloneIsAJudge(t *testing.T) {
	c := LLMConfig{Provider: "anthropic", Model: "m", RerankProvider: "voyage",
		RerankURL: "https://rerank.example.invalid/v1/rerank", RerankModel: "rerank-2.5"}
	require.NoError(t, c.Validate())
	assert.True(t, c.JudgeConfigured(), "a provider named is a judge")
	assert.Equal(t, "voyage", c.ResolvedRerankProvider())
}

// TestRerank_ADedicatedRankingServiceTakesBothKeys is the first branch of the rule:
// crossencoder, voyage and cohere are nobody's chat vendor, so there is no block for an
// absent key to mean, and each error names the key and what to set.
func TestRerank_ADedicatedRankingServiceTakesBothKeys(t *testing.T) {
	const addr = "https://rerank.example.invalid/v1/rerank"
	for _, prov := range []string{"crossencoder", "voyage", "cohere"} {
		t.Run(prov+": both set loads", func(t *testing.T) {
			c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: prov, RerankURL: addr, RerankModel: "rm"}
			require.NoError(t, c.Validate())
			assert.Equal(t, prov, c.ResolvedRerankProvider())
		})
		t.Run(prov+": no address is refused naming rerank_url", func(t *testing.T) {
			c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: prov, RerankModel: "rm"}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "librarian.rerank_url")
			assert.Contains(t, err.Error(), "address", "the message says what to set, not only which key")
		})
		t.Run(prov+": no model is refused naming rerank_model", func(t *testing.T) {
			c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: prov, RerankURL: addr}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "librarian.rerank_model")
			assert.Contains(t, err.Error(), "model")
		})
		t.Run(prov+": the chat block is not inherited", func(t *testing.T) {
			// A chat address and a chat model are present and they are not this
			// service's: a dedicated ranking service is not the chat vendor, so
			// nothing about the chat block can stand in for its keys.
			c := LLMConfig{Provider: "openai", Model: "gpt-4o", BaseURL: "https://chat.example.invalid/v1",
				RerankProvider: prov}
			require.Error(t, c.Validate())
		})
	}
}

// TestRerank_TheCloudRankingApiIsADedicatedServiceAndInheritsNothing (2026-09-08) replaces
// TestRerank_TheChatVendorsOwnRankingInheritsOnlyFromThatVendor.
//
// **What that test used to assert**: that `google` was "the chat vendor's own ranking
// service", so that under `librarian.provider: gemini` both `rerank_url` and `rerank_model`
// could be absent and mean the chat block's own, and under any other chat provider both
// were required.
//
// **Why that is no longer right**: the three names that mean "this deployment's own vendor"
// are the CHAT provider names — anthropic, openai, gemini — and naming one of them is
// self-rerank with that vendor's chat model as the writer. `google` is not one of them: it
// is the Cloud Ranking API, a ranking service, and it is nobody's chat block. So it
// inherits nothing, and the inheritance that was there could hand the Ranking API a Gemini
// CHAT model's name.
func TestRerank_TheCloudRankingApiIsADedicatedServiceAndInheritsNothing(t *testing.T) {
	const addr = "https://discoveryengine.example.invalid/v1:rank"
	t.Run("both keys are required under its own vendor's chat block too", func(t *testing.T) {
		c := LLMConfig{Provider: "gemini", Model: "gemini-2.5-flash", RerankProvider: "google", RerankProject: "my-project"}
		err := c.Validate()
		require.Error(t, err, "a gemini chat block stood in for the Ranking API's address")
		assert.Contains(t, err.Error(), "librarian.rerank_url")

		c.RerankURL = addr
		err = c.Validate()
		require.Error(t, err, "a gemini chat block stood in for the Ranking API's model")
		assert.Contains(t, err.Error(), "librarian.rerank_model")

		c.RerankModel = "semantic-ranker-fast-004"
		require.NoError(t, c.Validate())
		assert.Equal(t, "google", c.ResolvedRerankProvider())
	})
	t.Run("and under any other chat block, the same two", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "google", RerankProject: "p",
			RerankURL: addr, RerankModel: "semantic-ranker-fast-004"}
		require.NoError(t, c.Validate())
	})
	t.Run("the project is required, and by the WIRE rather than the name", func(t *testing.T) {
		c := LLMConfig{Provider: "gemini", Model: "m", RerankProvider: "google",
			RerankURL: addr, RerankModel: "rm"}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_project")

		// A server of the operator's speaking that wire needs it for the same reason:
		// the project is a header and a path segment of that request.
		own := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box", RerankWire: "google",
			RerankURL: addr, RerankModel: "rm"}
		err = own.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_project")
		own.RerankProject = "p"
		require.NoError(t, own.Validate())
	})
	t.Run("gemini as a rerank provider is the chat model, not the Ranking API", func(t *testing.T) {
		// The two spellings are different words in disjoint sets, which is what keeps
		// either from quietly becoming the other.
		c := LLMConfig{Provider: "gemini", Model: "gemini-2.5-flash", RerankProvider: "gemini",
			Classifier: ClassifierConfig{Enabled: true, EmbeddingModel: "embed-m"}}
		require.NoError(t, c.Validate(), "the chat vendor's own name is self-rerank and needs no ranking key")
		require.Error(t, LLMConfig{Provider: "gemini", Model: "m", RerankProvider: "gemini",
			RerankProject: "p", Classifier: ClassifierConfig{Enabled: true, EmbeddingModel: "e"}}.Validate(),
			"rerank_project reached a provider that sends no ranking request")
	})
}

// TestRerank_AChatVendorNamedIsSelfWithThatVendorsModel (2026-09-08) is the reading itself:
// anthropic, openai and gemini are aliases for `self`, so each of them needs the vectors
// the index measured and none of them needs a ranking key.
func TestRerank_AChatVendorNamedIsSelfWithThatVendorsModel(t *testing.T) {
	// The classifier names its own provider: it inherits the chat one otherwise, and
	// anthropic has no embeddings, which is a fact about that block and not about this
	// rule.
	on := ClassifierConfig{Enabled: true, Provider: "openai", EmbeddingModel: "embed-m"}
	for _, alias := range []string{"anthropic", "openai", "gemini"} {
		t.Run(alias+": the same vendor as the chat block needs no key at all", func(t *testing.T) {
			c := LLMConfig{Provider: alias, Model: "chat-m", RerankProvider: alias, Classifier: on}
			require.NoError(t, c.Validate())
			assert.True(t, c.JudgeConfigured(), "a vendor named is a judge")
		})
		t.Run(alias+": a different vendor states the writer's model", func(t *testing.T) {
			chat := "openai"
			if alias == "openai" {
				chat = "gemini"
			}
			c := LLMConfig{Provider: chat, Model: "chat-m", RerankProvider: alias, Classifier: on}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "librarian.rerank_model")
			assert.Contains(t, err.Error(), alias, "the message names the vendor whose model is wanted")

			c.RerankModel = "a-small-model"
			require.NoError(t, c.Validate(),
				"the ADDRESS stays optional: absent is that vendor's own documented endpoint")
		})
		t.Run(alias+": without the classifier it is refused, exactly as bare self is", func(t *testing.T) {
			c := LLMConfig{Provider: alias, Model: "chat-m", RerankProvider: alias}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "classifier.enabled")
		})
		t.Run(alias+": rerank_chat_provider has nothing to say", func(t *testing.T) {
			c := LLMConfig{Provider: alias, Model: "chat-m", RerankProvider: alias,
				RerankChatProvider: "openai", Classifier: on}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "rerank_chat_provider")
		})
		t.Run(alias+": rerank_wire has nothing to say either", func(t *testing.T) {
			c := LLMConfig{Provider: alias, Model: "chat-m", RerankProvider: alias,
				RerankWire: "voyage", Classifier: on}
			err := c.Validate()
			require.Error(t, err)
			assert.Contains(t, err.Error(), "rerank_wire")
		})
		t.Run(alias+": an address of the operator's is a supported configuration", func(t *testing.T) {
			// The name selects that vendor's chat WIRE; the address says who speaks
			// it. Nothing infers the deployment from the address.
			c := LLMConfig{Provider: "openai", Model: "chat-m", RerankProvider: alias,
				RerankURL: "http://127.0.0.1:11434/v1", RerankModel: "a-small-model", Classifier: on}
			require.NoError(t, c.Validate())
		})
	}
}

// TestRerank_TheProviderNameIsAFreeWord (2026-09-08) is §2b: the dedicated arm is defined
// negatively, so a name this repository has never heard of is a ranking service and is
// checked for what a ranking service needs — not against a list of the ones that exist.
// An operator who stands up their own ranking server has no vendor's name to write.
func TestRerank_TheProviderNameIsAFreeWord(t *testing.T) {
	const addr = "http://rank-box.internal:8080/v1/rerank"
	t.Run("a name nothing knows loads with an address and a model", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box",
			RerankURL: addr, RerankModel: "bge-reranker-v2-m3"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "rank-box", c.ResolvedRerankProvider())
	})
	t.Run("and is held to both keys like any other ranking service", func(t *testing.T) {
		err := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box", RerankModel: "x"}.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_url")
		err = LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box", RerankURL: addr}.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_model")
	})
	t.Run("rerank_wire says which shape it speaks, and absent is its own name", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box",
			RerankURL: addr, RerankModel: "m", RerankWire: "cohere"}
		require.NoError(t, c.Validate())
		assert.Equal(t, "cohere", c.ResolvedRerankWire())
		assert.Equal(t, "rank-box", c.ResolvedRerankProvider(), "the wire did not become the name")

		bare := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "voyage",
			RerankURL: addr, RerankModel: "m"}
		assert.Equal(t, "voyage", bare.ResolvedRerankWire(), "an absent wire is the provider's own name")
	})
	t.Run("a wire this repository does not serve is NOT refused at load", func(t *testing.T) {
		// The refusal belongs to the layer that cannot serve the name
		// (pkg/librarian/llm, NewRanker). The file is valid; the judge is a
		// recorded failure rather than a server that will not start.
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box",
			RerankURL: addr, RerankModel: "m", RerankWire: "no-such-shape"}
		require.NoError(t, c.Validate())
	})
	t.Run("no message enumerates the ranking services that exist", func(t *testing.T) {
		// A list of known names in prose is the closed list again.
		err := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "rank-box"}.Validate()
		require.Error(t, err)
		for _, name := range []string{"voyage", "cohere", "crossencoder"} {
			assert.NotContains(t, err.Error(), name,
				"the refusal of a missing key named the providers Shoka happens to know")
		}
	})
}

func TestRerankProvider_EachProvidersRequiredKeyIsRefusedAtLoad(t *testing.T) {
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
	//
	// **Why that is no longer right**: those three names are aliases for `self` — naming a
	// chat vendor means self-rerank whose writer is that vendor's chat model — so each of
	// them loads, and the four-name list was the closed list the free word replaces.
	t.Run("the chat provider names are self-rerank with that vendor", func(t *testing.T) {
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

// TestRerankProvider_IsValidatedWhateverTheChatToolIs: the judge applies to every search,
// with the librarian off and no classifier included, so its keys are checked in that cell
// too — the way the classifier's are checked alone in its own.
// TestRerankProviderSelf_NeedsTheVectorsAndOwnsItsOwnKey. `self` ranks by the cosine
// between the hypothetical answer and the vectors the INDEX measured, so a deployment
// with no embedder has nothing for it to compare against — a configuration fact, known at
// load, refused there rather than degrading every search. And `rerank_chat_provider` is
// that provider's alone, the way `rerank_project` is google's.
func TestRerankProviderSelf_NeedsTheVectorsAndOwnsItsOwnKey(t *testing.T) {
	on := func() ClassifierConfig {
		return ClassifierConfig{Enabled: true, EmbeddingModel: "embed-m"}
	}
	// The writer's address and model, which this provider requires (2026-09-08).
	writes := func(c LLMConfig) LLMConfig {
		c.RerankURL = "http://127.0.0.1:11434/v1"
		c.RerankModel = "a-small-local-model"
		return c
	}

	t.Run("it is a judge, and it is never inferred", func(t *testing.T) {
		c := writes(LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self", Classifier: on()})
		require.NoError(t, c.Validate())
		assert.True(t, c.JudgeConfigured())
		assert.Equal(t, "self", c.ResolvedRerankProvider())

		// A chat model and an embedder do NOT make a self judge. Absent is still
		// crossencoder, and with no address that is no judge at all.
		implied := LLMConfig{Provider: "openai", Model: "m", Classifier: on()}
		require.NoError(t, implied.Validate())
		assert.False(t, implied.JudgeConfigured(),
			"a deployment does not acquire a judge it never asked for")
	})

	t.Run("without an enabled classifier it is refused at load", func(t *testing.T) {
		c := writes(LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self"})
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "classifier.enabled")
	})

	t.Run("the writer's address is required and never the chat model's", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "gpt-4o", BaseURL: "https://chat.example.invalid/v1",
			RerankProvider: "self", RerankModel: "a-small-local-model", Classifier: on()}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_url")
		assert.Contains(t, err.Error(), "hypothetical", "the message says what the address is for")
	})

	t.Run("the writer's model is required and never the chat model's", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "gpt-4o", RerankProvider: "self",
			RerankURL: "http://127.0.0.1:11434/v1", Classifier: on()}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "librarian.rerank_model")
		assert.Contains(t, err.Error(), "hypothetical")
	})

	t.Run("rerank_chat_provider is self's alone", func(t *testing.T) {
		c := LLMConfig{Provider: "openai", Model: "m", RerankProvider: "voyage",
			RerankURL:   "https://rerank.example.invalid/v1/rerank",
			RerankModel: "rerank-2.5", RerankChatProvider: "openai"}
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rerank_chat_provider")
	})

	t.Run("and it must name a chat style", func(t *testing.T) {
		c := writes(LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self",
			RerankChatProvider: "voyage", Classifier: on()})
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rerank_chat_provider")

		ok := writes(LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self",
			RerankChatProvider: "gemini", Classifier: on()})
		require.NoError(t, ok.Validate(), "a chat style is what the writer takes")
	})

	t.Run("rerank_project has no meaning for it", func(t *testing.T) {
		c := writes(LLMConfig{Provider: "openai", Model: "m", RerankProvider: "self",
			RerankProject: "p", Classifier: on()})
		err := c.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "rerank_project")
	})
}

func TestRerankProvider_IsValidatedWhateverTheChatToolIs(t *testing.T) {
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
