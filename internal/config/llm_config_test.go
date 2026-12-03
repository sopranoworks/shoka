package config

import (
	"strings"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// llmBaseYAML is the minimum a config needs to pass Validate, so the librarian
// tests below exercise only the librarian block.
const llmBaseYAML = `
server:
  http:
    listen: ":8080"
  mcp:
    plain:
      listen: ":8081"
storage:
  base_dir: "/tmp/shoka"
`

// TestLLM_APIKeyLineRejected: the api_key field was removed, so an `api_key:`
// line in the librarian block is now a strict-decode error — the guardrail telling the
// operator the secret belongs in the environment, not the config.
func TestLLM_APIKeyLineRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_APIKeyLineRejected")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: anthropic
  model: claude-3-5-haiku-latest
  api_key: "sk-should-not-be-here"
`)
	require.Error(t, err, "an api_key line must fail strict decode")
	assert.Contains(t, err.Error(), "api_key", "the error must name the offending key")
}

// TestLLM_ConfiguredLoads: a valid librarian block (provider + model, no key, no
// base_url) loads cleanly and is configured.
func TestLLM_ConfiguredLoads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_ConfiguredLoads")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: openai
  model: gpt-4o
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.IsConfigured())
	assert.Equal(t, "openai", cfg.Librarian.Provider)
}

// TestLLM_NoChatModelIsRequired: ask_the_librarian is semantic search and composes nothing, so
// enabling it asks for no provider and no model.
func TestLLM_NoChatModelIsRequired(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_NoChatModelIsRequired")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  enabled: true
`)
	require.NoError(t, err)
	assert.True(t, cfg.Librarian.LibrarianActive())
	assert.False(t, cfg.Librarian.IsConfigured(), "no chat model is named, and none is needed")
}

// TestLLM_AChatWireJudgeNeedsTheModelThatWritesItsAnswer: the one use of a chat model that is
// left is the writer of a chat-wire ranking judge, and that model has to be named - by
// rerank_model, or by librarian.model when the judge's wire is the chat block's own.
func TestLLM_AChatWireJudgeNeedsTheModelThatWritesItsAnswer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_AChatWireJudgeNeedsTheModelThatWritesItsAnswer")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  enabled: true
  provider: openai
  rerank_provider: openai
  embedding:
    enabled: true
    embedding_model: embed-x
`)
	require.Error(t, err, "a chat-wire judge with no model anywhere must fail validation")
	assert.Contains(t, err.Error(), "model")
}

// TestLLM_KeysThatGovernedTheLoopAreRefused: the composing loop is gone, and a file that still
// sets a key of its own is refused, naming the key, rather than silently ignored.
func TestLLM_KeysThatGovernedTheLoopAreRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_KeysThatGovernedTheLoopAreRefused")()
	for _, key := range []string{"max_steps: 12", "context_tokens: 32768", "return_passages: true"} {
		_, err := loadYAML(t, llmBaseYAML+"\nlibrarian:\n  enabled: true\n  "+key+"\n")
		require.Errorf(t, err, "%s must be refused", key)
		assert.Contains(t, err.Error(), strings.SplitN(key, ":", 2)[0])
	}
}

// TestLLM_UnknownProvider: an unknown provider is a config error.
func TestLLM_UnknownProvider(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_UnknownProvider")()
	_, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: cohere
  model: command-r
`)
	require.Error(t, err, "an unknown provider must fail validation")
	assert.Contains(t, err.Error(), "provider")
}

// TestLLM_GeminiProviderLoads: gemini is a known provider and validates.
func TestLLM_GeminiProviderLoads(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_GeminiProviderLoads")()
	cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: gemini
  model: gemini-2.5-flash
`)
	require.NoError(t, err, "gemini provider + model must validate")
	assert.True(t, cfg.Librarian.IsConfigured())
	assert.Equal(t, "gemini", cfg.Librarian.Provider)
}

// TestLLM_AbsentIsNotConfigured: no librarian block ⇒ not configured, loads fine.
func TestLLM_AbsentIsNotConfigured(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLLM_AbsentIsNotConfigured")()
	cfg, err := loadYAML(t, llmBaseYAML)
	require.NoError(t, err)
	assert.False(t, cfg.Librarian.IsConfigured())
}

// TestTheGenerationsCeilingHasADefaultNobodyHasToChoose pins what an ABSENT
// `librarian.request_timeout` does.
//
// It exists because "absent" was, until 2026-08-21, the state in which the
// librarian's generation had no bound at all: the longest and least predictable
// request on the path ran for as long as its caller allowed, and an MCP caller that
// set no deadline allowed forever. The fix is only a fix if the default is what an
// unconfigured deployment gets, so the default is asserted rather than left as a
// value in applyDefaults that nothing states.
//
// Zero and negative resolve to the same place as absent. There is deliberately no
// spelling of "unbounded": that is the state the key was added to end, and an
// operator whose model genuinely needs longer writes a longer duration.
//
// The NUMBER moved from 10m to 90s on 2026-08-21, after the ceiling's job was
// measured rather than assumed; TestTheCeilingIsSizedByTheCallersPatience holds the
// reasoning, and this test holds only "the default is applied".
func TestTheGenerationsCeilingHasADefaultNobodyHasToChoose(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheGenerationsCeilingHasADefaultNobodyHasToChoose")()
	const want = 90 * time.Second

	t.Run("absent", func(t *testing.T) {
		cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: anthropic
  model: claude-3-5-haiku-latest
`)
		require.NoError(t, err)
		assert.Equal(t, want, cfg.Librarian.RequestTimeout.Std(),
			"a config that says nothing about the ceiling still gets one")
	})

	t.Run("explicitly zero", func(t *testing.T) {
		cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: anthropic
  model: claude-3-5-haiku-latest
  request_timeout: 0
`)
		require.NoError(t, err)
		assert.Equal(t, want, cfg.Librarian.RequestTimeout.Std(),
			"0 is not a way to ask for an unbounded generation")
	})

	t.Run("declared", func(t *testing.T) {
		cfg, err := loadYAML(t, llmBaseYAML+`
librarian:
  provider: anthropic
  model: claude-3-5-haiku-latest
  request_timeout: "45s"
`)
		require.NoError(t, err)
		assert.Equal(t, 45*time.Second, cfg.Librarian.RequestTimeout.Std(),
			"a declared value is used exactly as written")
	})

	t.Run("the embedding role and the librarian are not the same block", func(t *testing.T) {
		// A config with NO librarian block at all still resolves the ceiling, because
		// applyDefaults runs before anything asks whether the librarian is active. This
		// is asserted so the default cannot quietly become conditional on a block whose
		// absence is exactly when nobody is watching.
		cfg, err := loadYAML(t, llmBaseYAML)
		require.NoError(t, err)
		assert.Equal(t, want, cfg.Librarian.RequestTimeout.Std())
	})
}

// TestTheCeilingIsSizedByTheCallersPatience pins the DERIVATION of
// defaultLibrarianRequestTimeout, not its digits.
//
// A test that asserted `90s == 90s` would be a tautology and would let the number be
// changed to anything by changing both sides. What is actually load-bearing is the
// band the number has to sit in, and both edges of that band are real failures:
//
//   - BELOW the window a client waits, Shoka gives up FIRST. Its own answer becomes
//     the fault, and it is reported as an unreachable backend rather than as a
//     configuration that is too tight. That is the worse of the two.
//   - Far ABOVE it, the ceiling stops doing the job it exists for: past the client's
//     window nobody is left to receive the answer, and every further minute is a
//     process-wide rerank gate and a share of the backend held for nothing
//     (measured: pkg/librarian/abandoned_test.go).
//
// The window itself is the client's, not Shoka's — see callerFirstByteTimeout, and
// pkg/mcpserve's TestHandler_NothingReachesTheClientUntilTheToolAnswers for why it is
// the FIRST-BYTE timer and not the longer idle window that binds. When either
// changes, this test is where the change has to be argued.
func TestTheCeilingIsSizedByTheCallersPatience(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheCeilingIsSizedByTheCallersPatience")()
	got := defaultLibrarianRequestTimeout.Std()

	assert.GreaterOrEqual(t, got, callerFirstByteTimeout,
		"the default ceiling (%v) is SHORTER than the window a client waits (%v). Shoka "+
			"would give up before the client does, on calls whose caller is still there, "+
			"and report its own ceiling as an unreachable backend", got, callerFirstByteTimeout)

	assert.LessOrEqual(t, got, 2*callerFirstByteTimeout,
		"the default ceiling (%v) is more than twice the window a client waits (%v). "+
			"Everything past that window is work for a caller who has already gone, and "+
			"an abandoned generation holds the process-wide rerank gate while it runs", got, callerFirstByteTimeout)
}
