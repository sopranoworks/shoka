package storage

import (
	"os"
	"path/filepath"
)

// The questions a caller asks before it says what an operation did: was the thing there to begin
// with. Each is a read; none takes a lock, and the answer can be stale by the time the operation
// runs, which only matters to the words of an answer, never to what is stored.

// ProjectExists reports whether the project's directory holds a Git repository.
func (s *FSGitStorage) ProjectExists(namespace, projectName string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	return hasGitRepo(filepath.Join(s.baseDir, namespace, projectName))
}

// NamespaceExists reports whether the namespace is in the managed set or has a directory.
func (s *FSGitStorage) NamespaceExists(namespace string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if s.NamespaceManaged(namespace) {
		return true
	}
	fi, err := os.Stat(filepath.Join(s.baseDir, namespace))
	return err == nil && fi.IsDir()
}

// NamespaceManaged reports whether the namespace has a record in the managed set.
func (s *FSGitStorage) NamespaceManaged(namespace string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if s.nsReg == nil {
		return false
	}
	ok, err := s.nsReg.HasNamespace(namespace)
	return err == nil && ok
}

// ProjectManaged reports whether the project has a record in the managed set.
func (s *FSGitStorage) ProjectManaged(namespace, projectName string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if s.nsReg == nil {
		return false
	}
	ok, err := s.nsReg.HasProject(namespace, projectName)
	return err == nil && ok
}

// HasOrphanedSibling reports whether any of the project's derivative databases is on disk.
func (s *FSGitStorage) HasOrphanedSibling(namespace, name string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	for _, p := range s.siblingDBPaths(namespace, name) {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}
