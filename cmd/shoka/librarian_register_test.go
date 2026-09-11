package main

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/internal/notify"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// listToolNames builds the MCP server via setupMCPServer for the given config and
// returns the set of registered tool names, over a real in-memory tools/list.
func listToolNames(t *testing.T, cfg *config.Config) map[string]bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	s, err := storage.NewFSGitStorage(t.TempDir())
	if err != nil {
		t.Fatalf("storage: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	nc := notify.NewCenter(100)

	srv, _ := setupMCPServer(ctx, cfg, s, logger, nc, nil)

	ct, st := mcp.NewInMemoryTransports()
	if _, err := srv.Connect(ctx, st, nil); err != nil {
		t.Fatalf("server connect: %v", err)
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, nil)
	cs, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := map[string]bool{}
	for _, tl := range res.Tools {
		names[tl.Name] = true
	}
	return names
}

// TestAskTheLibrarian_ConditionalRegistration: the tool is ABSENT when the LLM is
// not configured and PRESENT when it is (the translate_file/OAuth conditional
// pattern, B-73 Stage 5).
//
// The on-config points at unroutableBackend rather than at a plausible local
// endpoint. "Registration builds the client but never calls it" was not quite true:
// setupMCPServer also calls DeriveWindow, which ASKS the backend for its context
// window, so a placeholder aimed at the port a local Ollama listens on made this
// test send a request to whatever was running on the machine. Nothing about
// registration depends on the answer — the derivation falls back and logs — so the
// address is now one nothing can be listening on, and the test is the same test
// without the network.
func TestAskTheLibrarian_ConditionalRegistration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAskTheLibrarian_ConditionalRegistration")()
	// Off: no llm block.
	off := &config.Config{}
	if listToolNames(t, off)["ask_the_librarian"] {
		t.Error("ask_the_librarian must be ABSENT when the LLM is not configured")
	}

	// On: a configured LLM, at an address nothing listens on.
	on := &config.Config{}
	on.Librarian = config.LLMConfig{
		Provider: "anthropic",
		BaseURL:  unroutableBackend,
		Model:    "placeholder-not-a-deployment-model",
		MaxSteps: 4,
	}
	names := listToolNames(t, on)
	if !names["ask_the_librarian"] {
		t.Error("ask_the_librarian must be PRESENT when the LLM is configured")
	}
	// Core tools remain registered either way.
	if !names["read_file"] || !names["search_files"] {
		t.Error("core tools should always be present")
	}
}
