package llm

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
	"golang.org/x/oauth2"
)

type heldTokens struct{ asked, release chan struct{} }

func (h heldTokens) Token() (*oauth2.Token, error) {
	select {
	case h.asked <- struct{}{}:
	default:
	}
	<-h.release
	return &oauth2.Token{AccessToken: "t"}, nil
}

// A ranking asks for its token under the ranker's lock, over the network. A ranking whose own
// context has ended returns, though the token another is waiting for has not come.
func TestGoogle_ARankingThatHasEndedDoesNotWaitForAnothersToken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestGoogle_ARankingThatHasEndedDoesNotWaitForAnothersToken")()
	source := heldTokens{asked: make(chan struct{}, 1), release: make(chan struct{})}
	previous := googleTokens
	googleTokens = func(context.Context) (oauth2.TokenSource, error) { return source, nil }
	t.Cleanup(func() { googleTokens = previous })
	g := &googleRanker{}

	first := make(chan error, 1)
	go func() { _, err := g.token(context.Background()); first <- err }()
	<-source.asked

	ended, end := context.WithCancel(context.Background())
	end()
	second := make(chan error, 1)
	go func() { _, err := g.token(ended); second <- err }()
	// DERIVED: ends the look for a return. The token does not come while it is held, so a call
	// that needs it has none however long it is given.
	given, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	returned := false
	select {
	case <-second:
		returned = true
	case <-given.Done():
	}
	close(source.release)
	if err := <-first; err != nil {
		t.Errorf("the first ranking's token: %v", err)
	}
	if !returned {
		<-second
		t.Error("a ranking whose context had ended did not return while another's token was held")
	}
}
