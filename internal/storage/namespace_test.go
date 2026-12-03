package storage

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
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
	defer testspan.Open(t, testspan.Assert, "TestListAllProjects_CrossNamespaceSorted")()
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
	defer testspan.Open(t, testspan.Assert, "TestListAllProjects_EmptyBaseDir")()
	s := newEmptyStorage(t)
	got, err := s.ListAllProjects()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ListAllProjects() = %v, want empty", got)
	}
}

func TestListNamespaces_ManagedOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListNamespaces_ManagedOnly")()
	// ListNamespaces returns the MANAGED set (the registry), NOT every
	// base-dir subdir. A namespace appears once it is
	// managed — via CreateProject's auto-registration of the parent namespace, or an
	// explicit CreateNamespace (even with zero projects). A bare directory dropped into
	// base_dir is NOT managed and is NOT listed.
	s := newEmptyStorage(t)
	if err := s.CreateProject("shoka", "notes-main"); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProject("gantry", "gantry-dev"); err != nil {
		t.Fatal(err)
	}
	// An explicitly-created EMPTY managed namespace IS listed.
	if _, err := s.CreateNamespace("emptyns"); err != nil {
		t.Fatal(err)
	}
	// A raw, unmanaged directory dropped into base_dir is NOT listed.
	if err := os.MkdirAll(filepath.Join(s.baseDir, "foreign"), 0755); err != nil {
		t.Fatal(err)
	}

	got, err := s.ListNamespaces()
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"emptyns", "gantry", "shoka"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ListNamespaces() = %v, want %v (managed set: emptyns included, raw 'foreign' excluded)", got, want)
	}
}

func TestListNamespaces_EmptyBaseDir(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListNamespaces_EmptyBaseDir")()
	s := newEmptyStorage(t)
	got, err := s.ListNamespaces()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("ListNamespaces() = %v, want empty", got)
	}
}
