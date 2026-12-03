package storage

import (
	"os"
	"path/filepath"
)

// The questions asked about whether a thing is there. None takes a lock: a call that reports what
// it did asks them under the lifecycle lock it acts under.

// ProjectExists reports whether there is anything of the project: its directory (with or without a
// repository), its record in the managed set, or one of its databases. A project that is broken is
// there: it can be recovered or deleted.
func (s *FSGitStorage) ProjectExists(namespace, projectName string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if fi, err := os.Stat(filepath.Join(s.baseDir, namespace, projectName)); err == nil && fi.IsDir() {
		return true
	}
	return s.projectManaged(namespace, projectName) || s.hasOrphanedSibling(namespace, projectName)
}

// NamespaceExists reports whether the namespace is in the managed set or has a directory.
func (s *FSGitStorage) NamespaceExists(namespace string) bool {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if s.namespaceManaged(namespace) {
		return true
	}
	fi, err := os.Stat(filepath.Join(s.baseDir, namespace))
	return err == nil && fi.IsDir()
}

// namespaceManaged reports whether the namespace has a record in the managed set.
func (s *FSGitStorage) namespaceManaged(namespace string) bool {
	if s.nsReg == nil {
		return false
	}
	ok, err := s.nsReg.HasNamespace(namespace)
	return err == nil && ok
}

// projectManaged reports whether the project has a record in the managed set.
func (s *FSGitStorage) projectManaged(namespace, projectName string) bool {
	if s.nsReg == nil {
		return false
	}
	ok, err := s.nsReg.HasProject(namespace, projectName)
	return err == nil && ok
}

// hasOrphanedSibling reports whether any of the project's derivative databases is on disk.
func (s *FSGitStorage) hasOrphanedSibling(namespace, name string) bool {
	for _, p := range s.siblingDBPaths(namespace, name) {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	return false
}
