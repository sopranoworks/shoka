package storage

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// endsAt is a context that has ended from the nth time it is asked: a call whose context ends
// while it walks, at a point that does not depend on how fast it walks.
type endsAt struct {
	context.Context
	asked atomic.Int64
	n     int64
}

func (c *endsAt) Err() error {
	if c.asked.Add(1) >= c.n {
		return context.Canceled
	}
	return nil
}

// A history call returns when its context ends, before the walk or part way through it, and
// does not hand out what it had gathered by then as the answer.
func TestHistoryCalls_ACancelledCallReturns(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestHistoryCalls_ACancelledCallReturns")()
	s, _ := newStore(t, Options{})
	ctx := context.Background()
	require.NoError(t, s.CreateProject("ns", "proj"))
	// The file asked about is touched first only, so its history is a walk of every commit.
	_, err := s.Write(ctx, "", "ns", "proj", "first.md", "first\n", nil)
	require.NoError(t, err)
	const later = 20
	for i := 0; i < later; i++ {
		_, err := s.Write(ctx, "", "ns", "proj", fmt.Sprintf("later-%d.md", i), "later\n", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(walDrainCeilingSweep))

	calls := map[string]func(context.Context) (int, error){
		"get_history": func(ctx context.Context) (int, error) {
			h, err := s.GetHistory(ctx, "ns", "proj", "first.md", 0)
			return len(h), err
		},
		"list_files_since": func(ctx context.Context) (int, error) {
			c, err := s.ListFilesSince(ctx, "ns", "proj", "2000-01-01T00:00:00Z")
			return len(c), err
		},
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			ended, cancel := context.WithCancel(ctx)
			cancel()
			n, err := call(ended)
			assert.ErrorIs(t, err, context.Canceled)
			assert.Zero(t, n)

			// Ended part way: it is asked for objects far fewer times than the walk takes.
			whole := &endsAt{Context: ctx, n: 1 << 62}
			n, err = call(whole)
			require.NoError(t, err)
			require.Positive(t, n)
			require.Greater(t, whole.asked.Load(), int64(later))
			part := &endsAt{Context: ctx, n: whole.asked.Load() / 2}
			n, err = call(part)
			assert.ErrorIs(t, err, context.Canceled)
			assert.Zero(t, n)
			assert.Less(t, part.asked.Load(), whole.asked.Load(), "the walk went on after its context ended")
		})
	}
}
