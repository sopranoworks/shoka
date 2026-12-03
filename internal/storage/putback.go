package storage

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// A write, a delete and a move change the disk and then append the record the repository is made
// from. A change that cannot be completed or recorded is put back, so that no call leaves the disk
// saying something the repository will never be told.
//
// A crash between the change and the record is the case this cannot cover: the next start finds
// the working tree differing from the catalog and reports the project corrupted, with the paths.

// before is what a path held when the mutation under its per-file lock began.
type before struct {
	full, rel string
	existed   bool
	content   []byte
	madeDirs  []string // the directories the mutation has to make for it, deepest first
}

func heldBefore(projectPath, full, rel string, content []byte, existed bool) before {
	b := before{full: full, rel: rel, existed: existed, content: content}
	for d := filepath.Dir(full); len(d) > len(projectPath); d = filepath.Dir(d) {
		if _, err := os.Lstat(d); !errors.Is(err, os.ErrNotExist) {
			break
		}
		b.madeDirs = append(b.madeDirs, d)
	}
	return b
}

// undone puts the paths back, in the order given, and returns the error of the mutation: lead is
// what failed, nothing is what is then true of the call. The first path that cannot be put back
// ends the putting back (a move gives its source back before it takes the target away, so the
// content is never taken from both), and the error says of it and of every later path what is
// there now and what was there before the call.
func (s *FSGitStorage) undone(ctx context.Context, sessionID, lead, nothing string, cause error, paths ...before) error {
	var left []string
	for _, b := range paths {
		if len(left) == 0 {
			err := s.putBack(ctx, sessionID, b)
			if err == nil {
				continue
			}
			left = append(left, fmt.Sprintf("%s is now %s and was %s (%v)", b.rel, nowAt(b.full), b.was(), err))
			continue
		}
		left = append(left, fmt.Sprintf("%s is now %s and was %s", b.rel, nowAt(b.full), b.was()))
	}
	if len(left) == 0 {
		return fmt.Errorf("%s, %s: %w", lead, nothing, cause)
	}
	return fmt.Errorf("%s: %w; the disk could not be put back: %s; the repository records no change", lead, cause, strings.Join(left, "; "))
}

// putBack makes a path hold what it held. It is owed whether or not the caller is still waiting,
// so the caller's cancellation is not heard. The directory locks are those of a write: a reaper
// may be after the same directory.
func (s *FSGitStorage) putBack(ctx context.Context, sessionID string, b before) error {
	ctx = context.WithoutCancel(ctx)
	if err := s.locks.WithDirLock(ctx, sessionID, filepath.Dir(b.full), func() error {
		if b.existed {
			if now, err := os.ReadFile(b.full); err == nil && sha256Hex(now) == sha256Hex(b.content) {
				return nil
			}
			if err := os.MkdirAll(filepath.Dir(b.full), 0o755); err != nil {
				return err
			}
			return atomicWriteFile(b.full, b.content)
		}
		if err := os.Remove(b.full); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}); err != nil {
		return err
	}
	for _, d := range b.madeDirs {
		// One that something else has since put a file in stays.
		if err := s.locks.WithDirLock(ctx, sessionID, d, func() error { _ = os.Remove(d); return nil }); err != nil {
			return err
		}
	}
	return nil
}

func (b before) was() string {
	if !b.existed {
		return "absent"
	}
	return "the file with etag " + sha256Hex(b.content)
}

func nowAt(path string) string {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "absent"
	case err != nil:
		return "unreadable"
	case fi.IsDir():
		return "a directory"
	}
	content, err := os.ReadFile(path)
	if err != nil {
		return "unreadable"
	}
	return "the file with etag " + sha256Hex(content)
}
