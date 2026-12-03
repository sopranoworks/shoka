package storage

import (
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/go-git/go-git/v5/plumbing"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// MinCommitRefLen is the shortest commit reference a caller may pass in place of a full hash,
// and the length every result prints (docs/contracts/mcp-v1.md, "Commit hashes").
const MinCommitRefLen = 12

var (
	// ErrCommitRefTooShort: a reference shorter than MinCommitRefLen.
	ErrCommitRefTooShort = errors.New("commit reference too short")
	// ErrCommitRefInvalid: a reference that is not hexadecimal, or longer than a full hash.
	ErrCommitRefInvalid = errors.New("commit reference is not a commit hash")
	// ErrCommitRefAmbiguous: more than one commit starts with the reference.
	ErrCommitRefAmbiguous = errors.New("commit reference is ambiguous")
	// ErrCommitRefUnknown: no commit starts with the reference.
	ErrCommitRefUnknown = errors.New("no commit matches the reference")
)

// ResolveCommit turns a commit reference into the full hash of a commit in the project's
// repository: a full 40-character hash (checked to be a commit of it), or a unique prefix of
// at least MinCommitRefLen characters. It is the one place a prefix is expanded; nothing stores a
// prefix, so whatever is stored or written ahead is the full hash it returns.
//
// An unknown or ambiguous prefix is an error that says which and what to do: the ambiguous one
// names how many commits match and asks for more characters.
func (s *FSGitStorage) ResolveCommit(namespace, projectName, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	// A reference that cannot be a commit is refused before the repository is opened.
	if len(ref) > 40 || !isHex(ref) {
		return "", fmt.Errorf("%w: %q", ErrCommitRefInvalid, ref)
	}
	if len(ref) < MinCommitRefLen {
		return "", fmt.Errorf("%w: give at least %d characters of the hash (got %d)", ErrCommitRefTooShort, MinCommitRefLen, len(ref))
	}
	projectPath, err := s.getProjectPath(namespace, projectName)
	if err != nil {
		return "", err
	}
	r, err := git.PlainOpen(projectPath)
	if err != nil {
		return "", fmt.Errorf("failed to open git repository: %w", err)
	}
	return resolveRef(r, ref)
}

// resolveCommitIn expands a lower-case hex prefix of MinCommitRefLen..39 characters in r.
func resolveCommitIn(r *git.Repository, ref string) (string, error) {
	var found []string
	if st, ok := r.Storer.(*filesystem.Storage); ok {
		// HashesWithPrefix takes whole bytes; a longer odd prefix is narrowed by the string test.
		raw, err := hex.DecodeString(ref[:len(ref)&^1])
		if err != nil {
			return "", fmt.Errorf("%w: %q", ErrCommitRefInvalid, ref)
		}
		hashes, err := st.HashesWithPrefix(raw)
		if err != nil {
			return "", fmt.Errorf("look up commit: %w", err)
		}
		for _, h := range hashes {
			if !strings.HasPrefix(h.String(), ref) {
				continue
			}
			if _, cerr := r.CommitObject(h); cerr == nil { // a tree or a blob sharing the prefix is not a candidate
				found = append(found, h.String())
			}
		}
	} else {
		it, err := r.CommitObjects()
		if err != nil {
			return "", fmt.Errorf("look up commit: %w", err)
		}
		_ = it.ForEach(func(c *object.Commit) error {
			if strings.HasPrefix(c.Hash.String(), ref) {
				found = append(found, c.Hash.String())
			}
			return nil
		})
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("%w: no commit starts with %s", ErrCommitRefUnknown, ref)
	case 1:
		return found[0], nil
	default:
		return "", fmt.Errorf("%w: %d commits start with %s; give more characters", ErrCommitRefAmbiguous, len(found), ref)
	}
}

func isHex(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			return false
		}
	}
	return true
}

// resolveRef is ResolveCommit over an open repository: a full hash is checked to be a commit, a prefix is
// expanded, anything else is the typed error.
func resolveRef(r *git.Repository, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	switch {
	case len(ref) == 40 && isHex(ref):
		full := strings.ToLower(ref)
		if _, err := r.CommitObject(plumbing.NewHash(full)); err != nil {
			return "", fmt.Errorf("%w: no commit starts with %s", ErrCommitRefUnknown, full[:MinCommitRefLen])
		}
		return full, nil
	case len(ref) > 40 || !isHex(ref):
		return "", fmt.Errorf("%w: %q", ErrCommitRefInvalid, ref)
	case len(ref) < MinCommitRefLen:
		return "", fmt.Errorf("%w: give at least %d characters of the hash (got %d)", ErrCommitRefTooShort, MinCommitRefLen, len(ref))
	}
	return resolveCommitIn(r, strings.ToLower(ref))
}
