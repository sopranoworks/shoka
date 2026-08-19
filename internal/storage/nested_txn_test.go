package storage

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sopranoworks/shoka/internal/storage/recency"
)

// TestASearchDoesNotDeadlockAgainstAConcurrentWrite is the deadlock, made a test.
//
// # What deadlocked
//
// The term walk held a bbolt read transaction open across its yield, and the scoring
// inside that yield opened a SECOND read transaction on the same database to fetch the
// document's other query terms. bbolt guards its mmap with a sync.RWMutex, and Go's
// RWMutex blocks new readers once a writer is waiting — so an index write arriving
// between the two (the commit-land funnel re-keying a document, most often) parks behind
// the outer reader while the inner reader parks behind IT, and none of the three ever
// moves again. It was observed as a 30-minute hang of the whole package with three
// goroutines: the search inside its nested read, the walworker inside LexSetOrder's
// Update, and the test main waiting for the search.
//
// # What makes this reproduce it
//
// Writes land continuously on the walworker while searches run in a tight loop, so a
// writer is very often waiting exactly where it has to be. Without the fix this hangs
// within a second or two; with it, every search returns.
//
// It is a HANG and not a failure, so the assertion is a deadline: the work is done in a
// goroutine and the test fails if it has not finished in time.
func TestASearchDoesNotDeadlockAgainstAConcurrentWrite(t *testing.T) {
	s, _ := newStore(t, Options{})
	require.NoError(t, s.CreateProject("ns", "proj"))
	ctx := context.Background()
	const seed = 40
	for i := 0; i < seed; i++ {
		_, err := s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("doc%03d.md", i),
			"the beacon and the harbour and the lantern are all mentioned here", nil)
		require.NoError(t, err)
	}
	require.True(t, s.WaitForWAL(60*time.Second), "WAL drain")

	done := make(chan struct{})
	var wg sync.WaitGroup
	stop := make(chan struct{})

	// Writers: every landed commit runs the commit-land funnel, which takes the index's
	// write lock. This is the third goroutine in the deadlock.
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			_, _ = s.Write(ctx, "sess", "ns", "proj", fmt.Sprintf("w%04d.md", i),
				fmt.Sprintf("the beacon and the harbour, revision %d", i), nil)
		}
	}()

	// Searches: each one walks a term's range and scores every document it reaches
	// against the query's other terms.
	go func() {
		defer close(done)
		qterms := lexicalTokens("beacon harbour lantern")
		for i := 0; i < 200; i++ {
			src := s.termSourceFor("ns", "proj", qterms)
			if src == nil {
				continue
			}
			for range termStream(src, qterms, recency.Range{}) {
			}
		}
	}()

	select {
	case <-done:
	case <-time.After(60 * time.Second):
		close(stop)
		wg.Wait()
		t.Fatal("a search did not finish in 60s while writes were landing: " +
			"a read transaction is nested inside another and a writer is between them")
	}
	close(stop)
	wg.Wait()
	require.True(t, s.WaitForWAL(120*time.Second), "WAL drain")
}
