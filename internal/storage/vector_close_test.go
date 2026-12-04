package storage

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Close ends the vector worker and does not return while it is still at work: the worker writes
// into the stores Close closes. Its caller need not have cancelled anything first.
func TestClose_WaitsForTheVectorWorker(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestClose_WaitsForTheVectorWorker")()
	s, _ := setupVectorStore(t)
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func(stage, _, _, _ string) {
		if stage == "vector.file" {
			once.Do(func() { close(held); <-release })
		}
	}
	s.passStep.Store(&hook)
	_, err := s.Write(context.Background(), "", "ns", "proj", "doc.md", "a body to embed", nil)
	require.NoError(t, err)
	s.StartVectorWorker(context.Background(), 0)
	<-held

	closed := make(chan error, 1)
	go func() { closed <- s.Close() }()
	returned := false
	select {
	case err = <-closed:
		returned = true
		closed <- err
	// CONFIGURED: the time a Close that waits for no worker is given to return.
	case <-time.After(time.Second):
	}
	close(release)
	require.NoError(t, <-closed)
	assert.False(t, returned, "Close returned while the vector worker was held")
	// DERIVED: a hang bound only; a worker Close has waited for is already gone.
	look, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	assert.True(t, s.WaitVectorWorkerStopped(look), "the worker goes on after Close")
}
