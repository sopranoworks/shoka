package storage

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Distinguishable restore errors (§3.3): a caller can tell "no such commit" from
// "the path did not exist (as a file) at that commit".
var (
	// ErrRestoreCommitNotFound: the requested commit hash is not in the repository.
	ErrRestoreCommitNotFound = errors.New("restore: commit not found")
	// ErrRestorePathNotAtCommit: the path was absent (or not a regular file) at the
	// requested commit, so there is no content to restore.
	ErrRestorePathNotAtCommit = errors.New("restore: path did not exist at that commit")
)

// RestoreFileToVersion restores path's content to its state at commitHash, as a NEW
// forward commit — never a history rewrite. It:
//
//  1. Reads the content of path as of commitHash (reusing ReadFileAtVersion — the
//     same lock-free git read the read_file_at_version tool uses; no bespoke commit
//     path). A missing commit / absent-at-commit path is a distinguishable error.
//  2. Compares that content to the file's CURRENT content (the working tree, which is
//     what every reader sees). If they are equal it does nothing — no commit, no
//     store write — and returns changed=false with the current etag (the idempotent
//     no-op the directive requires).
//  3. Otherwise writes the content forward via s.Write, landing as an ordinary new
//     commit. Riding s.Write means it inherits synchronous full-text indexPut plus
//     async vectorEnqueue for free — no per-route index/vector wiring (the reason the
//     index-consistency investigation was ordered before this tool).
//
// A file that is currently deleted is coherently handled: its current content is
// absent, so it differs from any real version and the restore writes it back —
// un-deleting it forward-only. The commit-land deleted-log hook (op "write") then
// drops it from the currently-deleted set, exactly as revive_file relies on.
//
// This is NOT revive_file: revive_file's from_commit is the DELETION commit and it
// restores that commit's PARENT blob (the last content before deletion); here
// commitHash is the commit whose content is restored directly. The two share only
// the forward-write core (s.Write); revive_file is unchanged.
func (s *FSGitStorage) RestoreFileToVersion(ctx context.Context, sessionID, namespace, projectName, path, commitHash string) (etag string, changed bool, err error) {
	content, verr := s.ReadFileAtVersion(namespace, projectName, path, commitHash)
	if verr != nil {
		// ReadFileAtVersion wraps go-git's two failure modes with stable messages;
		// map them to distinguishable sentinels for the caller (§3.3). The cause is
		// preserved so errors.Is still reaches the underlying git error.
		msg := verr.Error()
		switch {
		case strings.Contains(msg, "commit object"):
			return "", false, fmt.Errorf("%w (%s): %w", ErrRestoreCommitNotFound, commitHash, verr)
		case strings.Contains(msg, "file from tree"):
			return "", false, fmt.Errorf("%w (%q @ %s): %w", ErrRestorePathNotAtCommit, path, commitHash, verr)
		default:
			return "", false, verr
		}
	}

	// Idempotence (a requirement, not an optimization): if the current content already
	// equals the requested version, do nothing and report the no-op. A currently-absent
	// file (rerr != nil) is treated as "differs", so a restore un-deletes it.
	if current, curEtag, rerr := s.ReadFileWithETag(namespace, projectName, path); rerr == nil && current == content {
		return curEtag, false, nil
	}

	// Forward-only write via the shared write path (writeTransformed — the same
	// critical section behind Write), with a descriptive commit subject so history is
	// self-explanatory (§3.4). This still rides the shared path — full-text indexPut +
	// async vectorEnqueue run exactly as for any write; nothing is bypassed. The
	// identity transform ignores current bytes (a whole-file replace), and ifMatch is
	// nil (the restore is unconditional; the idempotence check above already made it a
	// no-op when nothing would change).
	subject := fmt.Sprintf("Restore %s to content at %s", path, shortHash(commitHash))
	newEtag, werr := s.writeTransformed(ctx, sessionID, namespace, projectName, path, nil, false, subject,
		func(_ []byte) ([]byte, error) { return []byte(content), nil })
	if werr != nil {
		return "", false, werr
	}
	return newEtag, true, nil
}

// shortHash abbreviates a git commit hash to 12 chars for a commit subject, leaving
// a shorter-or-already-abbreviated hash untouched.
func shortHash(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}
