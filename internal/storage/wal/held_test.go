//go:build unix

package wal

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An append whose entry's file takes nothing (here a pipe nobody reads, in the place the first
// entry is written) holds up its own caller. Another project's append is answered, and the log
// answers what is pending.
func TestAppend_AnotherAppendIsAnsweredWhileOneIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestAppend_AnotherAppendIsAnsweredWhileOneIsHeld")()
	base := t.TempDir()
	l, err := Open(base)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	stuck := filepath.Join(l.tmpDir, seqName(l.NextSeq()))
	require.NoError(t, syscall.Mkfifo(stuck, 0o600))

	held := make(chan error, 1)
	go func() {
		_, err := l.Append(Entry{Namespace: "ns", Project: "stuck", Path: "a.md", Op: "write", Content: bytes.Repeat([]byte("held\n"), 1<<20)})
		held <- err
	}()
	// Opening the pipe for reading returns once the append has opened it to write; what it
	// writes is far more than a pipe takes unread, so it stays there.
	pipe, err := os.OpenFile(stuck, os.O_RDONLY, 0)
	require.NoError(t, err)

	asked := make(chan error, 1)
	go func() {
		_, err := l.Append(Entry{Namespace: "ns", Project: "other", Path: "b.md", Op: "write", Content: []byte("x\n")})
		l.PendingCount()
		asked <- err
	}()
	// DERIVED: ends the look for an answer. What is held does not go on, so a call that needs
	// it to has none however long it is given.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case err = <-asked:
		answered = true
	case <-ctx.Done():
	}
	// Release: take what the held append writes.
	_, err2 := io.Copy(io.Discard, pipe)
	require.NoError(t, err2)
	require.NoError(t, pipe.Close())
	require.NoError(t, <-held)
	if !answered {
		err = <-asked
		t.Errorf("another append: no answer while one was held (err %v, once released)", err)
		return
	}
	assert.NoError(t, err)
	assert.Equal(t, 1, l.ProjectCount("ns", "other"))
	assert.Equal(t, 1, l.ProjectCount("ns", "stuck"))
}
