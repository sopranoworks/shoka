package storage

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/sopranoworks/shoka/pkg/librarian/llm"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/require"
)

// TestDeriveMaxBytes proves the portability property: the request width derives
// from the configured embedder — 2048 B for ollama+nomic (~2048 tok) and 8191 B for
// OpenAI text-embedding-3-large (8191 tok) — never a hardcoded 6000.
//
// The three numbers all fell on 2026-09-05, and they fell by the same factor. This asserted
// 5529, 22115 and 11059 — `tokens × 3.0 × 0.9` — and asserts the CEILING now: a token spans
// at least one byte, so a token limit is satisfied by that many bytes, exactly and without
// an estimate. It is `Equal` rather than `InDelta` for the same reason: there is nothing
// left to be approximately right about.
func TestDeriveMaxBytes(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeriveMaxBytes")()
	// A local runtime with nothing to say — no asker, no stable name — rests at the RESTING
	// width: the widest limit the repository documents. This line asserted 2048 until
	// 2026-09-06, the constant `fallbackMaxTokens`, whose provenance was one backend's
	// observed cap; the constant is gone and the resting width is derived from the
	// published table (llm.RestingInputTokens), so it is asserted as that derivation and
	// not as a number. reports/progress/2026-09-05-where-the-width-starts.md §1.
	ollama := &VectorIndexConfig{Model: "nomic-embed-text", Provider: "openai", BaseURL: "http://localhost:11434/v1"}
	assert.Equal(t, llm.RestingInputTokens(), deriveMaxBytes(ollama), "ollama+nomic, nothing answered: the resting width")

	openai := &VectorIndexConfig{Model: "text-embedding-3-large", Provider: "openai", BaseURL: ""}
	assert.Equal(t, 8191, deriveMaxBytes(openai), "OpenAI 3-large: the published 8191 tokens")

	// The operator's rung goes through the same ceiling as the rest, which is the point
	// of the ceiling: four rungs state a token count and one conversion serves all four.
	explicit := &VectorIndexConfig{Model: "whatever", MaxInputTokens: 4096}
	assert.Equal(t, 4096, deriveMaxBytes(explicit))
}

func TestDeriveModelIdentity(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestDeriveModelIdentity")()
	// Official — base_url omitted (SDK default): name is a stable identifier, no digest.
	id, kind := deriveModelIdentity(&VectorIndexConfig{Model: "text-embedding-3-large"})
	assert.Equal(t, "official", kind)
	assert.Equal(t, "official:default:text-embedding-3-large", id)

	// Official — recognized host.
	_, kind = deriveModelIdentity(&VectorIndexConfig{Model: "m", BaseURL: "https://api.openai.com/v1"})
	assert.Equal(t, "official", kind)

	// Explicit operator override wins over everything.
	id, kind = deriveModelIdentity(&VectorIndexConfig{ModelIdentity: "pinned-xyz", BaseURL: "http://anything"})
	assert.Equal(t, "explicit", kind)
	assert.Equal(t, "pinned-xyz", id)

	// Unknown — an unrecognized, unreachable endpoint exposing no digest.
	id, kind = deriveModelIdentity(&VectorIndexConfig{Model: "m", BaseURL: "http://127.0.0.1:1/v1"})
	assert.Equal(t, "unknown", kind)
	assert.True(t, strings.HasPrefix(id, "unknown:"))

	// Local — a stub /api/tags exposing a weights digest → identity carries it.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/tags" {
			_, _ = w.Write([]byte(`{"models":[{"name":"m","digest":"sha256:deadbeef"}]}`))
			return
		}
		w.WriteHeader(404)
	}))
	defer srv.Close()
	id, kind = deriveModelIdentity(&VectorIndexConfig{Model: "m", BaseURL: srv.URL + "/v1"})
	assert.Equal(t, "local", kind)
	assert.Contains(t, id, "@sha256:deadbeef", "local identity must include the weights digest")

	// A re-pull (different digest) changes the identity → would trigger a rebuild.
	// (Confirmed indirectly: the digest is part of the string; a different digest
	// yields a different identity, which firstDiff catches — see TestBuildConditionsFirstDiff.)
}

func TestBuildConditionsFirstDiff(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBuildConditionsFirstDiff")()
	base := BuildConditions{
		SchemaVersion: "2", Model: "m", Dimensions: 768, Provider: "openai",
		BaseURL: "u", ChunkerVersion: 1, MaxBytes: 5500, EmbedInputVersion: 1, ModelIdentity: "id",
	}
	if _, _, _, differs := base.firstDiff(base); differs {
		t.Fatalf("identical conditions must not differ")
	}

	mutations := map[string]func(*BuildConditions){
		"schema_version":      func(c *BuildConditions) { c.SchemaVersion = "3" },
		"model":               func(c *BuildConditions) { c.Model = "x" },
		"dimensions":          func(c *BuildConditions) { c.Dimensions = 1024 },
		"provider":            func(c *BuildConditions) { c.Provider = "gemini" },
		"base_url":            func(c *BuildConditions) { c.BaseURL = "v" },
		"chunker_version":     func(c *BuildConditions) { c.ChunkerVersion = 2 },
		"max_bytes":           func(c *BuildConditions) { c.MaxBytes = 22000 },
		"embed_input_version": func(c *BuildConditions) { c.EmbedInputVersion = 2 },
		"model_identity":      func(c *BuildConditions) { c.ModelIdentity = "id2" },
	}
	for name, mut := range mutations {
		cur := base
		mut(&cur)
		field, _, _, differs := base.firstDiff(cur)
		require.True(t, differs, "%s change must be detected", name)
		assert.Equal(t, name, field, "the changed field must be named")
	}

	// Dimensions == 0 in current (not yet resolved at startup) is treated as a match
	// so an unresolved startup does not force a needless rebuild.
	cur := base
	cur.Dimensions = 0
	if _, _, _, differs := base.firstDiff(cur); differs {
		t.Errorf("dimensions=0 in current must be skipped, not treated as a change")
	}
}
