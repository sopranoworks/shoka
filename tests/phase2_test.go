package tests

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func TestPhase2Tools_Integration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestPhase2Tools_Integration")()
	tmpDir, err := os.MkdirTemp("", "shoka-phase2-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	s, err := storage.NewFSGitStorage(tmpDir)
	if err != nil {
		t.Fatalf("failed to create storage: %v", err)
	}
	defer s.Close()

	ctx := context.Background()
	namespace := "phase2-ns"
	projectName := "phase2-project"

	// Setup: Create project
	err = s.CreateProject(namespace, projectName)
	if err != nil {
		t.Fatalf("failed to create project: %v", err)
	}

	// Test ListFiles tool
	t.Run("ListFilesTool", func(t *testing.T) {
		// Create some files
		s.WriteFile(namespace, projectName, "file1.txt", "content1")
		s.WriteFile(namespace, projectName, "dir/file2.txt", "content2")

		handler := tools.ListFilesHandler(s)
		input := tools.ListFilesInput{
			Namespace:   namespace,
			ProjectName: projectName,
		}
		res, output, err := handler(ctx, nil, input)
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if res != nil && res.IsError {
			t.Fatalf("tool returned error: %v", res.Content[0].(*mcp.TextContent).Text)
		}

		// Note: ListFiles might return files in different order
		foundFile1 := false
		foundDir := false
		for _, f := range output.Files {
			if f == "file1.txt" {
				foundFile1 = true
			}
			if f == "dir/" {
				foundDir = true
			}
		}
		if !foundFile1 || !foundDir {
			t.Errorf("expected file1.txt and dir/, got %v", output.Files)
		}
	})

	// Test DeleteFile tool
	t.Run("DeleteFileTool", func(t *testing.T) {
		handler := tools.DeleteFileHandler(s)
		input := tools.DeleteFileInput{
			Namespace:   namespace,
			ProjectName: projectName,
			Path:        "file1.txt",
		}
		res, output, err := handler(ctx, nil, input)
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if res != nil && res.IsError {
			t.Fatalf("tool returned error: %v", res.Content[0].(*mcp.TextContent).Text)
		}
		if output.Message == "" {
			t.Error("expected success message, got empty")
		}

		// Verify file is gone
		_, err = s.ReadFile(namespace, projectName, "file1.txt")
		if err == nil {
			t.Error("expected error reading deleted file, got nil")
		}

		// Commits are asynchronous; wait for the delete (and the earlier writes)
		// to land before inspecting git HEAD.
		if !s.WaitForWAL(storage.WALDrainCeiling) {
			t.Fatal("WAL did not drain")
		}

		// Verify the delete commit landed at HEAD, via the public history API
		// (storage owns git; tests assert through its business-intent surface —
		// 2026-06-01 gitwrap directive).
		hist, err := s.GetHistory(context.Background(), namespace, projectName, "", 1)
		if err != nil {
			t.Fatalf("GetHistory failed: %v", err)
		}
		if len(hist) == 0 {
			t.Fatalf("expected at least one commit")
		}
		if !strings.HasPrefix(hist[0].Message, "Delete file1.txt") {
			t.Errorf("expected commit message to start with 'Delete file1.txt', got %q", hist[0].Message)
		}
	})

	// Test GetHistory tool
	t.Run("GetHistoryTool", func(t *testing.T) {
		// Create/Update a file multiple times
		s.WriteFile(namespace, projectName, "history.txt", "v1")
		s.WriteFile(namespace, projectName, "history.txt", "v2")
		if !s.WaitForWAL(storage.WALDrainCeiling) {
			t.Fatal("WAL did not drain")
		}

		handler := tools.GetHistoryHandler(s)
		input := tools.GetHistoryInput{
			Namespace:   namespace,
			ProjectName: projectName,
			Path:        "history.txt",
		}
		res, output, err := handler(ctx, nil, input)
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if res != nil && res.IsError {
			t.Fatalf("tool returned error: %v", res.Content[0].(*mcp.TextContent).Text)
		}

		if len(output.History) != 2 {
			t.Errorf("expected 2 history entries, got %d", len(output.History))
		}
		if !strings.HasPrefix(output.History[0].Message, "Update history.txt") {
			t.Errorf("expected latest commit message to start with 'Update history.txt', got %q", output.History[0].Message)
		}
	})

	// Test ReadFileAtVersion tool
	t.Run("ReadFileAtVersionTool", func(t *testing.T) {
		// Get history to find v1 hash
		historyHandler := tools.GetHistoryHandler(s)
		_, historyOutput, _ := historyHandler(ctx, nil, tools.GetHistoryInput{
			Namespace:   namespace,
			ProjectName: projectName,
			Path:        "history.txt",
		})

		if len(historyOutput.History) < 2 {
			t.Fatalf("expected at least 2 history entries, got %d", len(historyOutput.History))
		}

		v1Hash := historyOutput.History[1].Hash // history[0] is v2, history[1] is v1

		handler := tools.ReadFileAtVersionHandler(s)
		input := tools.ReadFileAtVersionInput{
			Namespace:   namespace,
			ProjectName: projectName,
			Path:        "history.txt",
			CommitHash:  v1Hash,
		}
		res, output, err := handler(ctx, nil, input)
		if err != nil {
			t.Fatalf("handler returned error: %v", err)
		}
		if res != nil && res.IsError {
			t.Fatalf("tool returned error: %v", res.Content[0].(*mcp.TextContent).Text)
		}

		if output.Content != "v1" {
			t.Errorf("expected content 'v1', got %q", output.Content)
		}
	})
}
