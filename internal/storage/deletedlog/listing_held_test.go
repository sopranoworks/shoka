package deletedlog

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A listing held while it decodes what it read does not hold up a write that has to grow the
// file: an open read transaction would, so the listing has none by then.
func TestListing_AGrowingWriteDoesNotWaitForIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListing_AGrowingWriteDoesNotWaitForIt")()
	st := mustCreate(t)
	if err := st.Upsert(DeletedRecord{Path: "first.md", DeletionCommit: "h1", DeletedAt: time.Now()}, 0); err != nil {
		t.Fatal(err)
	}
	held, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	st.decoding = func() { once.Do(func() { close(held); <-release }) }
	type listing struct {
		n   int
		err error
	}
	listed := make(chan listing, 1)
	go func() {
		records, err := st.List()
		listed <- listing{len(records), err}
	}()
	<-held
	grown := make(chan error, 1)
	// Larger than the file's mapping, so that it has to be mapped again.
	go func() {
		grown <- st.Upsert(DeletedRecord{Path: "grown.md", DeletionCommit: strings.Repeat("x", 4<<20), DeletedAt: time.Now()}, 0)
	}()
	// DERIVED: ends the look for an answer. What is held does not go on, so a write that needs
	// it to has none however long it is given.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var err error
	answered := false
	select {
	case err = <-grown:
		answered = true
	case <-ctx.Done():
	}
	close(release)
	got := <-listed
	if !answered {
		err = <-grown
		t.Errorf("the growing write: no answer while the listing was held (err %v, once released)", err)
	} else if err != nil {
		t.Errorf("the growing write: %v", err)
	}
	// And the listing is of the file as it was when read.
	if got.err != nil || got.n != 1 {
		t.Errorf("the listing: %d records (%v), want the one there was", got.n, got.err)
	}
}
