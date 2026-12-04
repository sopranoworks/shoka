package storage

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage/wal"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// treeOf is the working tree as it stands: every directory, and every file with its content.
func treeOf(t *testing.T, project string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(project, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(project, path)
		switch {
		case rel == ".git":
			return filepath.SkipDir
		case rel == ".":
		case d.IsDir():
			out[rel+"/"] = ""
		default:
			b, rerr := os.ReadFile(path)
			if rerr != nil {
				return rerr
			}
			out[rel] = string(b)
		}
		return nil
	}))
	return out
}

var errNoRecord = errors.New("injected: the record cannot be appended")

// unrecordedWriters are the calls that change the disk and then record the change. Each starts from
// a.md holding "two\n" (after "one\n"), t.md holding "target\n", and gone.md deleted.
func unrecordedWriters() []struct {
	name, refusal string
	call          func(s *FSGitStorage, first string) error
} {
	ctx := context.Background()
	str := func(v string) *string { return &v }
	return []struct {
		name, refusal string
		call          func(s *FSGitStorage, first string) error
	}{
		{"write over a file", "the file was not written", func(s *FSGitStorage, _ string) error {
			_, err := s.Write(ctx, "", "ns", "p", "a.md", "three\n", nil)
			return err
		}},
		{"write a new file in new directories", "the file was not written", func(s *FSGitStorage, _ string) error {
			_, err := s.Write(ctx, "", "ns", "p", "x/y/new.md", "new\n", nil)
			return err
		}},
		{"create", "the file was not written", func(s *FSGitStorage, _ string) error {
			_, err := s.Create(ctx, "", "ns", "p", "x/y/made.md", "new\n")
			return err
		}},
		{"patch", "the file was not written", func(s *FSGitStorage, _ string) error {
			_, err := s.PatchFile(ctx, "", "ns", "p", "a.md", "two", "three", nil)
			return err
		}},
		{"append", "the file was not written", func(s *FSGitStorage, _ string) error {
			_, err := s.AppendToFile(ctx, "", "ns", "p", "a.md", "more\n", "end", "", nil)
			return err
		}},
		{"restore", "the file was not written", func(s *FSGitStorage, first string) error {
			_, _, err := s.RestoreFileToVersion(ctx, "", "ns", "p", "a.md", first, nil)
			return err
		}},
		{"write over a file, without a context", "the file was not written", func(s *FSGitStorage, _ string) error {
			return s.WriteFile("ns", "p", "a.md", "three\n")
		}},
		{"write over a version", "the file was not written", func(s *FSGitStorage, _ string) error {
			_, err := s.WriteFileVersioned("ns", "p", "a.md", "three\n", sha256Hex([]byte("two\n")))
			return err
		}},
		{"delete", "the file was not deleted", func(s *FSGitStorage, _ string) error {
			return s.DeleteFile("ns", "p", "a.md")
		}},
		{"delete a version", "the file was not deleted", func(s *FSGitStorage, _ string) error {
			_, err := s.DeleteFileVersioned("ns", "p", "a.md", sha256Hex([]byte("two\n")))
			return err
		}},
		{"revive", "the file was not written", func(s *FSGitStorage, _ string) error {
			return s.ReviveFile(ctx, "ns", "p", "gone.md", "", nil)
		}},
		{"move to a new path in new directories", "the file was not moved", func(s *FSGitStorage, _ string) error {
			_, _, err := s.Move(ctx, "", "ns", "p", "a.md", "x/y/b.md", nil)
			return err
		}},
		{"move over a file", "the file was not moved", func(s *FSGitStorage, _ string) error {
			_, _, err := s.Move(ctx, "", "ns", "p", "a.md", "t.md", str(sha256Hex([]byte("target\n"))))
			return err
		}},
	}
}

// writtenProject is the state unrecordedWriters start from; first is the commit where a.md is "one\n".
func writtenProject(t *testing.T) (s *FSGitStorage, project, first string) {
	t.Helper()
	ctx := context.Background()
	s, _, project = oneFile(t)
	history, err := s.GetHistory(context.Background(), "ns", "p", "a.md", 1)
	require.NoError(t, err)
	first = history[0].Hash
	for path, content := range map[string]string{"a.md": "two\n", "t.md": "target\n", "gone.md": "gone\n"} {
		_, err = s.Write(ctx, "", "ns", "p", path, content, nil)
		require.NoError(t, err)
	}
	drain(t, s)
	require.NoError(t, s.Delete(ctx, "", "ns", "p", "gone.md", nil))
	drain(t, s)
	return s, project, first
}

// A change the log does not take is not left on the disk: the call is an error, and the working
// tree, the repository and the catalog are as they were.
func TestUnrecorded_ARecordThatCannotBeAppendedLeavesTheDiskAsItWas(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUnrecorded_ARecordThatCannotBeAppendedLeavesTheDiskAsItWas")()
	for _, w := range unrecordedWriters() {
		t.Run(w.name, func(t *testing.T) {
			s, project, first := writtenProject(t)
			tree, held, commits := treeOf(t, project), lsTree(t, project), commitsOf(t, s)
			s.appendRecord = func(wal.Entry) (uint64, error) { return 0, errNoRecord }

			err := w.call(s, first)

			require.True(t, errors.Is(err, errNoRecord), "the call = %v", err)
			assert.Contains(t, err.Error(), w.refusal)
			assert.Equal(t, tree, treeOf(t, project), "the working tree")
			drain(t, s)
			assert.Equal(t, held, lsTree(t, project), "git ls-tree -r HEAD")
			assert.Equal(t, commits, commitsOf(t, s), "commits")
			drift, derr := s.DetectDrift("ns", "p")
			require.NoError(t, derr)
			assert.Equal(t, StateHealthy, drift.State, "drift %+v", drift)
			s.appendRecord = nil
			assert.NoError(t, w.call(s, first), "the same call once the log takes records")
		})
	}
}

// Where the disk cannot be put back the error says what is on it and what was there.
func TestUnrecorded_ADiskThatCannotBePutBackIsDescribed(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUnrecorded_ADiskThatCannotBePutBackIsDescribed")()
	two := sha256Hex([]byte("two\n"))
	inTheWay := func(path string) {
		_ = os.Remove(path)
		_ = os.MkdirAll(filepath.Join(path, "in-the-way"), 0o755)
	}
	t.Run("write", func(t *testing.T) {
		s, project, _ := writtenProject(t)
		s.appendRecord = func(wal.Entry) (uint64, error) {
			inTheWay(filepath.Join(project, "a.md"))
			return 0, errNoRecord
		}
		_, err := s.Write(context.Background(), "", "ns", "p", "a.md", "three\n", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "the disk could not be put back: a.md is now a directory and was the file with etag "+two)
	})
	t.Run("move", func(t *testing.T) {
		s, project, _ := writtenProject(t)
		s.appendRecord = func(wal.Entry) (uint64, error) {
			inTheWay(filepath.Join(project, "a.md"))
			return 0, errNoRecord
		}
		_, _, err := s.Move(context.Background(), "", "ns", "p", "a.md", "b.md", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "a.md is now a directory and was the file with etag "+two)
		// The source could not be given back, so the target keeps the content.
		assert.Contains(t, err.Error(), "b.md is now the file with etag "+two+" and was absent")
		assert.FileExists(t, filepath.Join(project, "b.md"))
	})
}

// A move whose source cannot be removed does not leave the target written.
func TestUnrecorded_AMoveThatCannotRemoveItsSourceWritesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUnrecorded_AMoveThatCannotRemoveItsSourceWritesNothing")()
	for _, target := range []string{"x/y/b.md", "t.md"} {
		t.Run(strings.ReplaceAll(target, "/", "_"), func(t *testing.T) {
			s, project, _ := writtenProject(t)
			tree, commits := treeOf(t, project), commitsOf(t, s)
			s.removeFile = func(path string) error {
				if strings.HasSuffix(path, "a.md") {
					return &os.PathError{Op: "remove", Path: path, Err: syscall.EACCES}
				}
				return os.Remove(path)
			}
			match := sha256Hex([]byte("target\n"))
			ifMatch := &match
			if target != "t.md" {
				ifMatch = nil
			}
			_, _, err := s.Move(context.Background(), "", "ns", "p", "a.md", target, ifMatch)
			require.True(t, errors.Is(err, syscall.EACCES), "Move = %v", err)
			assert.Equal(t, tree, treeOf(t, project), "the working tree")
			drain(t, s)
			assert.Equal(t, commits, commitsOf(t, s), "commits")
		})
	}
}
