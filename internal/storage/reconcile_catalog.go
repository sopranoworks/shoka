package storage

// The catalog is compared with the working tree, and corrected, one path at a time, each under
// that path's own lock. Nothing is held across the comparison or the rebuild: a call to a file
// waits for at most the look at that file.
//
// What makes that consistent across files without a wider lock: a write, a move and a delete
// change a file, the log and the catalog under the file's lock, so whoever holds it finds the
// three agreeing. What the repository holds lags until the worker commits, and only for a path
// with a pending record: for one with none, HEAD read under the lock is up to date, and for one
// with a record the file is as Shoka last left it. So each path has a verdict of its own that no
// change to another path can make false.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"syscall"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/sopranoworks/shoka/internal/storage/catalog"
)

// openCatalog returns a project's catalog, ready to be compared: the registered one, or the one
// on disk, or, where that cannot be read, a new empty one in its place, marked as rebuilding. A
// new one is registered before anything is put in it, so every call reaches the same catalog
// while it is filled.
func (s *FSGitStorage) openCatalog(namespace, projectName string) (*catalog.Catalog, error) {
	done, err := s.examine(namespace, projectName)
	if err != nil {
		return nil, err
	}
	defer done()
	key := projectKey(namespace, projectName)
	unlock := s.catOpen.lock(key)
	defer unlock()
	if c := s.cachedCatalog(key); c != nil {
		if _, err := c.Meta(catalog.MetaSchemaVersion); err == nil {
			return c, nil
		}
		_ = s.takeCatalog(key).Close()
	}
	p := s.catalogPath(namespace, projectName)
	c, err := catalog.Open(p)
	if err != nil {
		if rerr := os.Remove(p); rerr != nil && !os.IsNotExist(rerr) {
			return nil, fmt.Errorf("remove stale catalog: %w", rerr)
		}
		if c, err = s.newCatalog(p, namespace, projectName); err != nil {
			return nil, err
		}
	}
	s.cacheCatalog(key, c)
	return c, nil
}

// newCatalog creates an empty catalog. Over a repository that already has a history it records
// nothing yet that it should, and says so until it has been filled.
func (s *FSGitStorage) newCatalog(path, namespace, projectName string) (*catalog.Catalog, error) {
	c, err := catalog.Create(path, namespace, projectName)
	if err != nil {
		return nil, fmt.Errorf("create catalog: %w", err)
	}
	r, err := git.PlainOpen(filepath.Join(s.baseDir, namespace, projectName))
	if err != nil {
		return c, nil // no repository: the drift check's own finding
	}
	if _, err := r.Head(); err != nil {
		return c, nil // nothing committed: an empty catalog is the whole of it
	}
	if err := c.SetRebuilding(true); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("mark new catalog: %w", err)
	}
	return c, nil
}

// headFiles reads a repository's HEAD as it is at the moment it is asked.
type headFiles struct {
	r    *git.Repository
	at   plumbing.Hash
	tree *object.Tree // nil while nothing is committed
}

func (h *headFiles) current() (*object.Tree, error) {
	ref, err := h.r.Head()
	if errors.Is(err, plumbing.ErrReferenceNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD: %w", err)
	}
	if h.tree != nil && ref.Hash() == h.at {
		return h.tree, nil
	}
	commit, err := h.r.CommitObject(ref.Hash())
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD commit: %w", err)
	}
	tree, err := commit.Tree()
	if err != nil {
		return nil, fmt.Errorf("resolve HEAD tree: %w", err)
	}
	h.at, h.tree = ref.Hash(), tree
	return tree, nil
}

// paths is every file HEAD holds.
func (h *headFiles) paths() ([]string, error) {
	tree, err := h.current()
	if err != nil || tree == nil {
		return nil, err
	}
	var out []string
	err = tree.Files().ForEach(func(f *object.File) error {
		out = append(out, f.Name)
		return nil
	})
	return out, err
}

// etag is the etag of what HEAD holds at rel, and whether it holds a file there.
func (h *headFiles) etag(rel string) (string, bool, error) {
	tree, err := h.current()
	if err != nil || tree == nil {
		return "", false, err
	}
	f, err := tree.File(rel)
	if errors.Is(err, object.ErrFileNotFound) || errors.Is(err, object.ErrDirectoryNotFound) || errors.Is(err, object.ErrEntryNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read %s at HEAD: %w", rel, err)
	}
	rd, err := f.Reader()
	if err != nil {
		return "", false, err
	}
	defer rd.Close()
	data, err := io.ReadAll(rd)
	if err != nil {
		return "", false, err
	}
	return sha256Hex(data), true, nil
}

// onDisk is a file as it is now.
type onDisk struct {
	there bool
	etag  string
	entry catalog.FileEntry
}

func lookAt(full string) (onDisk, error) {
	info, err := os.Stat(full)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || (err == nil && info.IsDir()) {
		return onDisk{}, nil
	}
	if err != nil {
		return onDisk{}, err
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return onDisk{}, err
	}
	etag := sha256Hex(data)
	return onDisk{there: true, etag: etag,
		entry: catalog.FileEntry{Etag: etag, Size: info.Size(), ModifiedAt: info.ModTime().UTC()}}, nil
}

// lookingAt runs fn on one path of a project under that path's lock.
func (s *FSGitStorage) lookingAt(namespace, projectName, rel string, fn func(cat *catalog.Catalog, full string) error) error {
	full := filepath.Join(s.baseDir, namespace, projectName, filepath.FromSlash(rel))
	return s.locks.Look(context.Background(), full, func() error {
		done, err := s.examine(namespace, projectName)
		if err != nil {
			return err
		}
		defer done()
		cat, err := s.catalogFor(namespace, projectName)
		if err != nil {
			return err
		}
		return fn(cat, full)
	})
}

// finding is what one path's comparison came to.
type finding struct {
	kind  string // "" where nothing is wrong, else as catalog.InvariantViolation's
	stale bool   // the catalog was behind a history that moved without Shoka, and was corrected
}

// comparePath compares what the catalog records at rel with the file. Where they differ it asks
// which is behind: the catalog, which is then corrected, or the working tree, which is drift.
func (s *FSGitStorage) comparePath(head *headFiles, namespace, projectName, rel string) (found finding, err error) {
	err = s.lookingAt(namespace, projectName, rel, func(cat *catalog.Catalog, full string) error {
		recorded, has, err := cat.GetFile(rel)
		if err != nil || !has {
			return err
		}
		disk, err := lookAt(full)
		if err != nil {
			return err
		}
		if disk.there && disk.etag == recorded.Etag {
			return nil
		}
		wrong := "etag_mismatch"
		if !disk.there {
			wrong = "missing_from_working_tree"
		}
		if pending, ok := s.wal.PendingFor(namespace, projectName, rel); ok {
			// Shoka's own change, which the catalog did not follow.
			removes := pending.Op == "delete" || pending.MoveFrom == rel
			switch {
			case removes && !disk.there:
				return cat.DeleteFile(rel)
			case !removes && disk.there && disk.etag == pending.Version:
				return cat.PutFile(rel, disk.entry)
			}
			found.kind = wrong
			return nil
		}
		committed, inHead, err := head.etag(rel)
		if err != nil {
			return err
		}
		switch {
		case !inHead: // not tracked: nothing it can have drifted from
			found.stale = true
			return cat.DeleteFile(rel)
		case disk.there && disk.etag == committed:
			found.stale = true
			return cat.PutFile(rel, disk.entry)
		}
		found.kind = wrong
		return nil
	})
	return found, err
}

// adoptCommitted records the files HEAD holds, as they are on disk, that the catalog does not:
// what a history moved without Shoka brought in.
func (s *FSGitStorage) adoptCommitted(head *headFiles, namespace, projectName string, cat *catalog.Catalog) error {
	paths, err := head.paths()
	if err != nil {
		return err
	}
	for _, rel := range paths {
		s.step("drift.adopt", namespace, projectName, rel)
		if has, err := cat.HasFile(rel); err != nil {
			return err
		} else if has {
			continue
		}
		if err := s.lookingAt(namespace, projectName, rel, func(cat *catalog.Catalog, full string) error {
			if has, err := cat.HasFile(rel); err != nil || has {
				return err
			}
			if _, ok := s.wal.PendingFor(namespace, projectName, rel); ok {
				return nil
			}
			committed, inHead, err := head.etag(rel)
			if err != nil || !inHead {
				return err
			}
			disk, err := lookAt(full)
			if err != nil || !disk.there || disk.etag != committed {
				return err
			}
			return cat.PutFile(rel, disk.entry)
		}); err != nil {
			return err
		}
	}
	return nil
}

// fillCatalog makes a catalog record exactly the files HEAD holds, each as it is on disk, and
// whatever Shoka has changed and not yet committed. A file HEAD holds that is gone with no record
// of its going is reported: missing says so.
// pass: held at catalog.rebuild
func (s *FSGitStorage) fillCatalog(head *headFiles, namespace, projectName string) (missing bool, err error) {
	cat, err := s.openCatalog(namespace, projectName)
	if err != nil {
		return false, err
	}
	committed, err := head.paths()
	if err != nil {
		return false, err
	}
	recorded, err := cat.Paths()
	if err != nil {
		return false, err
	}
	all := map[string]bool{}
	for _, p := range append(committed, recorded...) {
		all[p] = true
	}
	pendingHeads, err := s.wal.ListPending()
	if err != nil {
		return false, err
	}
	for _, h := range pendingHeads {
		if h.Namespace == namespace && h.Project == projectName {
			all[h.Path] = true
		}
	}
	paths := make([]string, 0, len(all))
	for p := range all {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, rel := range paths {
		s.step("catalog.rebuild", namespace, projectName, rel)
		if err := s.lookingAt(namespace, projectName, rel, func(cat *catalog.Catalog, full string) error {
			_, inHead, err := head.etag(rel)
			if err != nil {
				return err
			}
			pending, isPending := s.wal.PendingFor(namespace, projectName, rel)
			writing := isPending && pending.Op != "delete" && pending.MoveFrom != rel
			disk, err := lookAt(full)
			if err != nil {
				return err
			}
			if disk.there && (writing || (inHead && !isPending)) {
				return cat.PutFile(rel, disk.entry)
			}
			if !disk.there && inHead && !isPending {
				s.log().Error("rebuild: HEAD path missing from working tree",
					"namespace", namespace, "project", projectName, "path", rel)
				missing = true
			}
			return cat.DeleteFile(rel)
		}); err != nil {
			return missing, err
		}
	}
	cat, err = s.openCatalog(namespace, projectName)
	if err != nil {
		return missing, err
	}
	return missing, cat.SetRebuilding(false)
}

// found records a verdict, unless the project has gone or is going from this name.
func (s *FSGitStorage) found(namespace, projectName string, state ProjectState) error {
	done, err := s.examine(namespace, projectName)
	if err != nil {
		return err
	}
	defer done()
	s.setState(namespace, projectName, state)
	return nil
}

// rebuildAndRegister makes a project's catalog afresh from its repository and working tree
// (directive §7), in place and a path at a time.
func (s *FSGitStorage) rebuildAndRegister(namespace, projectName string) error {
	r, err := git.PlainOpen(filepath.Join(s.baseDir, namespace, projectName))
	if err != nil {
		return fmt.Errorf("open git: %w", err)
	}
	cat, err := s.openCatalog(namespace, projectName)
	if err != nil {
		return err
	}
	if err := cat.SetRebuilding(true); err != nil {
		return err
	}
	if err := cat.ForgetCommitTimes(); err != nil {
		return err
	}
	missing, err := s.fillCatalog(&headFiles{r: r}, namespace, projectName)
	if err != nil {
		return fmt.Errorf("rebuild catalog: %w", err)
	}
	if missing {
		return s.found(namespace, projectName, StateCorrupted)
	}
	return nil
}
