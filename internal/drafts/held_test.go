//go:build unix

package drafts

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A draft whose file takes nothing (here a pipe nobody reads) holds up its own save and no
// other draft's.
func TestSaveDraft_AnotherDraftIsSavedWhileOneIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSaveDraft_AnotherDraftIsSavedWhileOneIsHeld")()
	dir := t.TempDir()
	m, err := NewManager(dir)
	require.NoError(t, err)
	stuck, other := filepath.Join(dir, "stuck.md"), filepath.Join(dir, "other.md")
	require.NoError(t, syscall.Mkfifo(stuck, 0o600))

	held := make(chan error, 1)
	go func() { held <- m.SaveDraft(stuck, []byte("held\n")) }()
	// DERIVED: the interval paces the looking; nothing is decided by it.
	look := time.NewTicker(time.Millisecond)
	defer look.Stop()
	for m.saving.Load() == 0 {
		<-look.C
	}
	saved := make(chan error, 1)
	go func() { saved <- m.SaveDraft(other, []byte("saved\n")) }()
	// DERIVED: ends the look for an answer. What is held does not go on, so a call that needs
	// it to has none however long it is given.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case err = <-saved:
		answered = true
	case <-ctx.Done():
	}
	// Release: take what the held save writes.
	pipe, perr := os.OpenFile(stuck, os.O_RDONLY, 0)
	require.NoError(t, perr)
	taken := make([]byte, 5)
	_, perr = pipe.Read(taken)
	require.NoError(t, perr)
	require.NoError(t, pipe.Close())
	assert.NoError(t, <-held, "the held save")
	if !answered {
		err = <-saved
		t.Errorf("saving another draft: no answer while one was held (err %v, once released)", err)
		return
	}
	assert.NoError(t, err)
}
