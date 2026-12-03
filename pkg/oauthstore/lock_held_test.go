package oauthstore

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A rewrite of scopes goes over every token series in one write transaction of the store. Held
// at its second series, it does not hold up the refresh of another connection's token.
func TestScopeRewrite_ARefreshIsAnsweredWhileItIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestScopeRewrite_ARefreshIsAnsweredWhileItIsHeld")()
	s, err := Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var last SeriesRecord
	for i := 0; i < 3; i++ {
		last, err = s.NewSeries(fmt.Sprintf("client-%d", i), Principal{}, "https://example.com/mcp", "namespace:x:r", "", time.Now(), accessTTL, refreshTTL)
		if err != nil {
			t.Fatal(err)
		}
	}

	held, release, rewritten := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	series := 0
	go func() {
		_, err := s.RewriteScopes(func(scope string) string {
			if series++; series == 2 {
				close(held)
				<-release
			}
			return scope
		})
		rewritten <- err
	}()
	<-held

	rotated := make(chan error, 1)
	go func() {
		_, err := s.Rotate(last.RefreshToken, time.Now(), accessTTL, refreshTTL)
		rotated <- err
	}()
	// DERIVED: ends the look for an answer. What is held does not go on, so a call that needs
	// it to has none however long it is given.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case err = <-rotated:
		answered = true
	case <-ctx.Done():
	}
	close(release)
	if rerr := <-rewritten; rerr != nil {
		t.Errorf("the rewrite: %v", rerr)
	}
	if !answered {
		err = <-rotated
		t.Errorf("refreshing a token: no answer while the rewrite was held (err %v, once released)", err)
	} else if err != nil {
		t.Errorf("refreshing a token: %v", err)
	}
}
