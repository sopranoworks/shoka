package tests

import (
	"context"
	"os"
	"reflect"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestListProjects_CrossNamespace covers the namespace surface of
// list_projects: with no namespace it returns every project across all
// namespaces as "<ns>/<name>" strings (sorted); with an explicit namespace it
// returns only that namespace's projects, in the same string shape.
func TestListProjects_CrossNamespace(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListProjects_CrossNamespace")()
	tmpDir, err := os.MkdirTemp("", "shoka-ns-surface-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	s, err := storage.NewFSGitStorage(tmpDir)
	if err != nil {
		t.Fatalf("failed to create storage: %v", err)
	}
	defer s.Close()

	if err := s.CreateProject("shoka", "notes-main"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProject("gantry", "gantry-dev"); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	handler := tools.ListProjectsHandler(s)

	// No namespace argument → all namespaces, "<ns>/<name>", sorted.
	_, all, err := handler(ctx, nil, tools.ListProjectsInput{})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	wantAll := []string{"gantry/gantry-dev", "shoka/notes-main"}
	if !reflect.DeepEqual(all.Projects, wantAll) {
		t.Fatalf("list_projects() = %v, want %v", all.Projects, wantAll)
	}

	// Explicit namespace → only that namespace, same "<ns>/<name>" shape.
	_, scoped, err := handler(ctx, nil, tools.ListProjectsInput{Namespace: "gantry"})
	if err != nil {
		t.Fatalf("handler error: %v", err)
	}
	wantScoped := []string{"gantry/gantry-dev"}
	if !reflect.DeepEqual(scoped.Projects, wantScoped) {
		t.Fatalf("list_projects(namespace=gantry) = %v, want %v", scoped.Projects, wantScoped)
	}
}
