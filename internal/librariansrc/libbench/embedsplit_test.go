package libbench

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// An arm whose chat model and embedder are different endpoints: the embedder follows the chat
// endpoint unless the arm addresses it itself, and an empty chat BaseURL is a statement only
// beside an embedder of the arm's own.
func TestConfig_TheEmbedderFollowsTheChatEndpointUnlessTheArmAddressesIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestConfig_TheEmbedderFollowsTheChatEndpointUnlessTheArmAddressesIt")()

	same := Config{Provider: "openai", BaseURL: "http://chat.local/v1"}
	require.Equal(t, "openai", same.EmbedderProvider())
	require.Equal(t, "http://chat.local/v1", same.EmbedderBaseURL())
	require.False(t, same.HostedChat())

	split := Config{Provider: "anthropic", EmbedProvider: "openai", EmbedBaseURL: "http://embed.local/v1"}
	require.Equal(t, "openai", split.EmbedderProvider())
	require.Equal(t, "http://embed.local/v1", split.EmbedderBaseURL())
	require.True(t, split.HostedChat(), "no chat base_url beside an embedder of its own is the vendor's endpoint")

	// An empty base_url with no embedder address of its own is an omission, not a statement.
	require.False(t, Config{Provider: "anthropic"}.HostedChat())
	// A chat base_url given is not hosted, whatever the embedder says.
	require.False(t, Config{Provider: "openai", BaseURL: "http://chat.local/v1", EmbedBaseURL: "http://e/v1"}.HostedChat())
}

func TestLoadConfigs_ReadsTheEmbedderKeys(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLoadConfigs_ReadsTheEmbedderKeys")()
	p := filepath.Join(t.TempDir(), "arm.yaml")
	require.NoError(t, os.WriteFile(p, []byte("configs:\n  - name: x\n    provider: gemini\n    model: m\n    embed_model: e\n    embed_provider: openai\n    embed_base_url: \"http://127.0.0.1:1/v1\"\n"), 0o600))
	cs, err := LoadConfigs(p)
	require.NoError(t, err)
	require.Len(t, cs, 1)
	require.Equal(t, "openai", cs[0].EmbedderProvider())
	require.Equal(t, "http://127.0.0.1:1/v1", cs[0].EmbedderBaseURL())
	require.True(t, cs[0].HostedChat())
}

func TestActivates_AHostedChatArmMeetsTheBaseURLNeed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestActivates_AHostedChatArmMeetsTheBaseURLNeed")()
	row := LadderRow{Row: "r", Needs: []string{"base_url", "model", "embed_model"}}
	hosted := Config{Provider: "anthropic", Model: "m", EmbedModel: "e", EmbedProvider: "openai", EmbedBaseURL: "http://127.0.0.1:1/v1"}
	require.True(t, Activates(hosted, row).Active, "a hosted chat arm that addresses its embedder names the need")
	omitted := Config{Provider: "anthropic", Model: "m", EmbedModel: "e"}
	a := Activates(omitted, row)
	require.False(t, a.Active, "an empty base_url that is only an omission still misses the need")
	require.Equal(t, []string{"base_url"}, a.Missing)
}

func TestWithEmbedderAt_SetsOnlyWhatDiffersFromTheChatEndpoint(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWithEmbedderAt_SetsOnlyWhatDiffersFromTheChatEndpoint")()
	shared := Config{Provider: "openai", BaseURL: "http://h/v1"}.WithEmbedderAt("openai", "http://h/v1")
	require.Empty(t, shared.EmbedProvider)
	require.Empty(t, shared.EmbedBaseURL, "an embedder at the chat endpoint leaves the Config as it was before the fields existed")

	split := Config{Provider: "anthropic"}.WithEmbedderAt("openai", "http://e/v1")
	require.Equal(t, "openai", split.EmbedProvider)
	require.Equal(t, "http://e/v1", split.EmbedBaseURL)
	require.True(t, split.HostedChat())
}
