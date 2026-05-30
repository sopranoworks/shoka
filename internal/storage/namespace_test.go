package storage

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func newEmptyStorage(t *testing.T) *FSGitStorage {
	t.Helper()
	dir, err := os.MkdirTemp("", "shoka-ns-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	s, err := NewFSGitStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestListAllProjects_CrossNamespaceSorted(t *testing.T) {
	s := newEmptyStorage(t)
	for _, p := range []struct{ ns, name string }{
		{"shoka", "notes-main"},
		{"gantry", "gantry-dev"},
		{"gantry", "another"},
	} {
		if err := s.CreateProject(p.ns, p.name); err != nil {
			t.Fatal(err)
		}
	}

	got, err := s.ListAllProjects()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gantry/another", "gantry/gantry-dev", "shoka/notes-main"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListAllProjects() = %v, want %v", got, want)
	}
}

func TestListAllProjects_EmptyBaseDir(t *testing.T) {
	s := newEmptyStorage(t)
	got, err := s.ListAllProjects()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ListAllProjects() = %v, want empty", got)
	}
}

func TestListNamespaces_NonEmptyOnly(t *testing.T) {
	s := newEmptyStorage(t)
	if err := s.CreateProject("shoka", "notes-main"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProject("gantry", "gantry-dev"); err != nil {
		t.Fatal(err)
	}
	// A namespace directory with no project subdirectories must not be listed.
	if err := os.MkdirAll(filepath.Join(s.baseDir, "emptyns"), 0755); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListNamespaces()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"gantry", "shoka"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListNamespaces() = %v, want %v (emptyns must be excluded)", got, want)
	}
}

func TestListNamespaces_EmptyBaseDir(t *testing.T) {
	s := newEmptyStorage(t)
	got, err := s.ListNamespaces()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ListNamespaces() = %v, want empty", got)
	}
}
