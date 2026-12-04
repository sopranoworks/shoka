package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A rewrite of scopes goes over every token series. Held at its second series, it does not hold
// up the refresh of another connection's token.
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

// A series issued, and a code put, between a revocation's look and its change are revoked with
// the others.
func TestRevokeByPrincipalEmail_WhatIsIssuedAfterTheLookIsRevoked(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRevokeByPrincipalEmail_WhatIsIssuedAfterTheLookIsRevoked")()
	s, err := Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	who := Principal{Email: "a@example.com"}
	var since SeriesRecord
	s.looked = func() {
		var err error
		if since, err = s.NewSeries("client", who, "https://example.com/mcp", "namespace:x:r", "", time.Now(), accessTTL, refreshTTL); err != nil {
			t.Error(err)
		}
		if err := s.PutCode("a-code", CodeRecord{Principal: who, Expiry: time.Now().Add(time.Minute)}); err != nil {
			t.Error(err)
		}
	}
	n, err := s.RevokeByPrincipalEmail(who.Email)
	if err != nil || n != 1 {
		t.Errorf("revoked %d (%v), want the one issued after the look", n, err)
	}
	if _, err := s.Rotate(since.RefreshToken, time.Now(), accessTTL, refreshTTL); !errors.Is(err, ErrNotFound) {
		t.Errorf("refreshing it: %v, want %v", err, ErrNotFound)
	}
	if _, err := s.TakeCode("a-code", time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("the code: %v, want %v", err, ErrNotFound)
	}
}

// A revocation held part way through its look does not hold up another connection's refresh.
func TestRevocation_ARefreshIsAnsweredWhileItLooks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestRevocation_ARefreshIsAnsweredWhileItLooks")()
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
	held, release, revoked := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	series := 0
	go func() {
		_, err := s.revoke(func(_ reading, _ SeriesRecord) bool {
			if series++; series == 2 {
				close(held)
				<-release
			}
			return false
		}, nil, nil)
		revoked <- err
	}()
	<-held
	rotated := make(chan error, 1)
	go func() {
		_, err := s.Rotate(last.RefreshToken, time.Now(), accessTTL, refreshTTL)
		rotated <- err
	}()
	// DERIVED: ends the look for an answer, as above.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case err = <-rotated:
		answered = true
	case <-ctx.Done():
	}
	close(release)
	if rerr := <-revoked; rerr != nil {
		t.Errorf("the revocation: %v", rerr)
	}
	if !answered {
		err = <-rotated
		t.Errorf("refreshing a token: no answer while the revocation was held (err %v, once released)", err)
	} else if err != nil {
		t.Errorf("refreshing a token: %v", err)
	}
}

// Each series is rewritten in a transaction of its own: while the rewrite is at its second, the
// first is already as it will be.
func TestScopeRewrite_ASeriesIsDoneBeforeTheNextIsTaken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestScopeRewrite_ASeriesIsDoneBeforeTheNextIsTaken")()
	s, err := Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for i := 0; i < 2; i++ {
		if _, err := s.NewSeries(fmt.Sprintf("client-%d", i), Principal{}, "https://example.com/mcp", "namespace:x:r", "", time.Now(), accessTTL, refreshTTL); err != nil {
			t.Fatal(err)
		}
	}
	calls, rewritten := 0, 0
	n, err := s.RewriteScopes(func(string) string {
		// Two looks, then each series' own turn: the fourth call is the second's.
		if calls++; calls == 4 {
			all, err := s.List()
			if err != nil {
				t.Error(err)
			}
			for _, r := range all {
				if r.Scope == "namespace:y:r" {
					rewritten++
				}
			}
		}
		return "namespace:y:r"
	})
	if err != nil || n != 2 {
		t.Fatalf("rewrote %d (%v)", n, err)
	}
	if rewritten != 1 {
		t.Errorf("series rewritten while the second was taken: %d, want the first", rewritten)
	}
}
