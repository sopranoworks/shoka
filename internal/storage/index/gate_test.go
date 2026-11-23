package index

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/recency"
	"github.com/stretchr/testify/require"
)

// A writer whose turn does not come within the bound gives up with ErrBusy and the index is
// left as it was; without a bound it waits as it always did.
func TestAWriterWaitsForItsTurnOnlyAsLongAsTheBound(t *testing.T) {
	ix, err := Create(filepath.Join(t.TempDir(), "p.index.db"), "ns", "proj", recency.KeyLen)
	require.NoError(t, err)
	defer ix.Close()

	release, held := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- ix.UpdateForTest("index.replace_all", func() error { close(held); <-release; return nil })
	}()
	<-held

	h, ok := ix.WriteHeld()
	require.True(t, ok)
	require.Equal(t, "index.replace_all", h.Label)

	ix.SetBusyBound(30 * time.Millisecond)
	t0 := time.Now()
	perr := ix.PutRecord("a.md", IndexRecord{Etag: "x"}, LexDoc{})
	require.True(t, errors.Is(perr, ErrBusy), "got %v", perr)
	require.Less(t, time.Since(t0), 5*time.Second)
	_, found, _ := ix.GetRecord("a.md")
	require.False(t, found, "a refused write left a record")

	ix.SetBusyBound(0)
	close(release)
	require.NoError(t, <-done)
	require.NoError(t, ix.PutRecord("a.md", IndexRecord{Etag: "x"}, LexDoc{}))
	_, ok = ix.WriteHeld()
	require.False(t, ok)
}
