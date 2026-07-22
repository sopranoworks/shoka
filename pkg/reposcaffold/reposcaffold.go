// Package reposcaffold provides the shared namespace/project git-repository
// scaffolding and enumeration primitives used across the Shoka service family
// (Shoka, GitCote, and any future service that models storage as
// <base_dir>/<namespace>/<project> git repositories).
//
// It exists because that scaffolding — name validation, path resolution,
// directory creation, git init, and per-namespace project listing — was
// independently hand-copied into each service's cmd/ and internal/ packages
// (Shoka's internal/storage + internal/utils, GitCote's internal/git). Go's
// internal/ visibility boundary prevents importing across those trees, so the
// fix is to promote the genuinely-shared core here, into the importable pkg
// module, and have each service depend on it.
//
// The narrow, real divergences between the two live callers are expressed as
// Options, not as separate implementations: GitCote is a git host and inits a
// BARE repo (Options.Bare) with HEAD defaulting to "main" (Options.DefaultBranch),
// treating a pre-existing repo as an error; Shoka inits a non-bare working-tree
// repo, leaves go-git's default HEAD (master), and treats a pre-existing repo as
// idempotent. HasGitRepo/ListProjects detect both the bare and non-bare layouts.
//
// go-git version: this package uses go-git v5 to match Shoka's storage tree,
// so Shoka's init-and-open path stays on a single go-git major.
package reposcaffold

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
)

// DefaultNamespace is the namespace an empty namespace argument resolves to. It
// matches the "create a project without naming a namespace" entry point shared
// by every service in the family.
const DefaultNamespace = "default"

// DefaultDirPerm is the permission applied to the created namespace and project
// directories when Options.DirPerm is zero.
const DefaultDirPerm os.FileMode = 0o755

// IsValidName reports whether name is a valid namespace or project segment.
// Allowed characters: alphanumeric, hyphen, underscore, and dot — matching the
// practical GitHub repository naming set. Additional rules:
//   - not empty, max 100 characters
//   - not "." or ".." (filesystem reserved)
//   - must not start with "." (dot-prefixed dirs are service-internal areas)
//   - must not end with ".git" (Git convention)
//   - "@" is excluded (the rune allowlist rejects it; reserved for @-prefixed
//     sibling DB filenames)
//
// The charset allowlist alone bars path separators and whitespace, so a name
// that passes cannot contain "/" or "\"; combined with the bare "."/".."
// rejection this closes path traversal.
func IsValidName(name string) bool {
	if name == "" || len(name) > 100 {
		return false
	}
	if name == "." || name == ".." {
		return false
	}
	if name[0] == '.' {
		return false
	}
	if strings.HasSuffix(name, ".git") {
		return false
	}
	for _, r := range name {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.') {
			return false
		}
	}
	return true
}

// ProjectPath validates namespace and project and returns
// filepath.Join(baseDir, namespace, project). An empty namespace resolves to
// DefaultNamespace. It does not touch the filesystem and does not require the
// path to exist.
func ProjectPath(baseDir, namespace, project string) (string, error) {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if !IsValidName(namespace) {
		return "", fmt.Errorf("invalid namespace: %s", namespace)
	}
	if !IsValidName(project) {
		return "", fmt.Errorf("invalid project name: %s", project)
	}
	return filepath.Join(baseDir, namespace, project), nil
}

// HasGitRepo reports whether dir is a git-backed project, detecting BOTH real
// on-disk layouts:
//   - non-bare (Shoka): a ".git" entry directly under dir (dir/.git — directory
//     or gitfile);
//   - bare (GitCote): the git files sit directly in dir, so HEAD + objects +
//     refs all exist under dir with no ".git" subdirectory.
//
// A directory with neither (a stray dir, or a half-initialized one carrying only
// a lone HEAD file) is not a project. This manual stat check is deliberate over
// git.PlainOpen: it is cheap (HasGitRepo runs per-entry in ListProjects) and
// strictly more correct here — go-git's PlainOpen accepts a directory holding
// only a stray HEAD (no objects/refs) as a repo, which this must reject.
func HasGitRepo(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
		return true // non-bare working tree
	}
	// Bare: HEAD + objects + refs directly under dir.
	for _, name := range []string{"HEAD", "objects", "refs"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			return false
		}
	}
	return true
}

// Options configures Create.
type Options struct {
	// Bare selects a bare repository (git.PlainInit isBare=true) — the git files
	// live directly in the project dir with no .git/ subdirectory (GitCote, which
	// serves git and reads via the object API only). The zero value creates a
	// non-bare, working-tree repository (a .git/ subdir) (Shoka).
	Bare bool
	// DefaultBranch, when non-empty, repoints HEAD to refs/heads/<DefaultBranch>
	// after init (e.g. GitCote's "main"). Empty leaves go-git's own default HEAD
	// (master) — Shoka's behaviour.
	DefaultBranch string
	// DirPerm is the permission for the created directories. Zero uses
	// DefaultDirPerm (0o755).
	DirPerm os.FileMode
}

// Result is the outcome of Create.
type Result struct {
	// Path is the project's working-tree (or bare) path.
	Path string
	// AlreadyExisted is true when a git repository already existed at Path, in
	// which case Create made no change and returned a nil error. The caller
	// decides whether that is success (idempotent) or a conflict (error).
	AlreadyExisted bool
}

// Create validates the names, creates <baseDir>/<namespace>/<project>
// (os.MkdirAll), and initializes a git repository there per opts. If a
// repository already exists it is left untouched and Result.AlreadyExisted is
// true with a nil error.
func Create(baseDir, namespace, project string, opts Options) (Result, error) {
	projPath, err := ProjectPath(baseDir, namespace, project)
	if err != nil {
		return Result{}, err
	}
	perm := opts.DirPerm
	if perm == 0 {
		perm = DefaultDirPerm
	}
	if err := os.MkdirAll(projPath, perm); err != nil {
		return Result{}, fmt.Errorf("failed to create project directory: %w", err)
	}

	repo, err := git.PlainInit(projPath, opts.Bare)
	if err != nil {
		if err == git.ErrRepositoryAlreadyExists {
			return Result{Path: projPath, AlreadyExisted: true}, nil
		}
		return Result{}, fmt.Errorf("failed to initialize git repository: %w", err)
	}

	if opts.DefaultBranch != "" {
		ref := plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName(opts.DefaultBranch))
		if err := repo.Storer.SetReference(ref); err != nil {
			return Result{}, fmt.Errorf("set HEAD to %s: %w", opts.DefaultBranch, err)
		}
	}

	return Result{Path: projPath}, nil
}

// ListProjects enumerates the project directories directly under
// <baseDir>/<namespace> that contain a git repository, in os.ReadDir
// (lexicographic) order. Entries that are non-directories, dot-prefixed
// (service-internal areas, .git), or git-repo-less leftovers are excluded. A
// non-existent namespace directory yields an empty slice, not an error. The
// namespace is validated (empty resolves to DefaultNamespace).
func ListProjects(baseDir, namespace string) ([]string, error) {
	if namespace == "" {
		namespace = DefaultNamespace
	}
	if !IsValidName(namespace) {
		return nil, fmt.Errorf("invalid namespace: %s", namespace)
	}
	nsPath := filepath.Join(baseDir, namespace)
	entries, err := os.ReadDir(nsPath)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("failed to read namespace directory: %w", err)
	}
	var projects []string
	for _, entry := range entries {
		if !entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		if !HasGitRepo(filepath.Join(nsPath, entry.Name())) {
			continue
		}
		projects = append(projects, entry.Name())
	}
	return projects, nil
}
