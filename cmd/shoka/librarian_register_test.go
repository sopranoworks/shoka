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

	srv := setupMCPServer(ctx, cfg, s, logger, nc)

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

// TestAskTheLibrarian_ConditionalRegistration: the tool is ABSENT when the librarian is not
// configured and PRESENT when it is (the translate_file/OAuth conditional pattern, B-73 Stage 5).
// Registration builds no client and makes no request: the tool is semantic search and needs no
// chat model, so enabling it names none.
func TestAskTheLibrarian_ConditionalRegistration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAskTheLibrarian_ConditionalRegistration")()
	// Off: no librarian block.
	off := &config.Config{}
	if listToolNames(t, off)["ask_the_librarian"] {
		t.Error("ask_the_librarian must be ABSENT when the librarian is not configured")
	}

	// On: enabled, with nothing else named.
	enabled := true
	on := &config.Config{}
	on.Librarian = config.LLMConfig{Enabled: &enabled}
	names := listToolNames(t, on)
	if !names["ask_the_librarian"] {
		t.Error("ask_the_librarian must be PRESENT when the librarian is enabled")
	}
	// Core tools remain registered either way.
	if !names["read_file"] || !names["search_files"] {
		t.Error("core tools should always be present")
	}

	// Declared off beside a filled block: absent.
	disabled := false
	offDeclared := &config.Config{}
	offDeclared.Librarian = config.LLMConfig{Enabled: &disabled, Provider: "anthropic", Model: "m"}
	if listToolNames(t, offDeclared)["ask_the_librarian"] {
		t.Error("ask_the_librarian must be ABSENT when the librarian is declared off")
	}
}
