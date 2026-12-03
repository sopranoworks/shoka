package tools

import (
	"errors"
	"fmt"
	"syscall"

	"github.com/sopranoworks/shoka/internal/storage"
)

// notAFile words the refusal of a path that cannot be the file a tool takes, the same way for
// every tool: a directory, or a path that runs through a file. verb is the tool's action and takes
// is what it takes there. ok is false for any other error.
func notAFile(err error, verb, namespace, project, path, takes string) (text string, ok bool) {
	where := namespace + "/" + project + "/" + path
	switch {
	case errors.Is(err, storage.ErrIsDirectory), errors.Is(err, syscall.EISDIR):
		return fmt.Sprintf("failed to %s file: %s is a directory (%s)", verb, where, takes), true
	case errors.Is(err, storage.ErrThroughFile), errors.Is(err, syscall.ENOTDIR):
		return fmt.Sprintf("failed to %s file: file not found: %s (the path runs through a file)", verb, where), true
	}
	return "", false
}
