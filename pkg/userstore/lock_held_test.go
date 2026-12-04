package userstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A rewrite of scopes goes over every account. Held at its second account, it does not hold up
// a request of another's session.
func TestScopeRewrite_ASessionIsAnsweredWhileItIsHeld(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestScopeRewrite_ASessionIsAnsweredWhileItIsHeld")()
	s := openTestStore(t)
	for _, email := range []string{"a@example.com", "b@example.com", "c@example.com"} {
		if err := s.CreateUser(&UserRecord{Email: email, Scope: "namespace:x:r"}); err != nil {
			t.Fatal(err)
		}
	}
	session, err := s.CreateSession("c@example.com", time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}

	held, release, rewritten := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	accounts := 0
	go func() {
		_, err := s.RewriteScopes(func(scope string) string {
			if accounts++; accounts == 2 {
				close(held)
				<-release
			}
			return scope
		})
		rewritten <- err
	}()
	<-held

	looked := make(chan error, 1)
	go func() {
		_, err := s.LookupSession(session.ID, time.Now())
		if err == nil {
			// And one that writes: the look holds the store's writer from nobody.
			_, err = s.CreateSession("a@example.com", time.Now(), time.Hour)
		}
		looked <- err
	}()
	// DERIVED: ends the look for an answer. What is held does not go on, so a call that needs
	// it to has none however long it is given.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case err = <-looked:
		answered = true
	case <-ctx.Done():
	}
	close(release)
	if rerr := <-rewritten; rerr != nil {
		t.Errorf("the rewrite: %v", rerr)
	}
	if !answered {
		err = <-looked
		t.Errorf("looking up a session: no answer while the rewrite was held (err %v, once released)", err)
	} else if err != nil {
		t.Errorf("looking up a session: %v", err)
	}
}

// A session opened between a disable's look at the sessions and its change is ended with the
// others: the writer is not held over the look, and nothing slips past it.
func TestSetUserDisabled_ASessionOpenedAfterTheLookIsEnded(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestSetUserDisabled_ASessionOpenedAfterTheLookIsEnded")()
	s := openTestStore(t)
	if err := s.CreateUser(&UserRecord{Email: "a@example.com"}); err != nil {
		t.Fatal(err)
	}
	var since SessionRecord
	s.looked = func() {
		var err error
		if since, err = s.CreateSession("a@example.com", time.Now(), time.Hour); err != nil {
			t.Error(err)
		}
	}
	if err := s.SetUserDisabled("a@example.com", true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LookupSession(since.ID, time.Now()); !errors.Is(err, ErrNotFound) {
		t.Errorf("the session opened after the look: %v, want %v", err, ErrNotFound)
	}
}

// Each account is rewritten in a transaction of its own: while the rewrite is at its second, the
// first is already as it will be.
func TestScopeRewrite_AnAccountIsDoneBeforeTheNextIsTaken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestScopeRewrite_AnAccountIsDoneBeforeTheNextIsTaken")()
	s := openTestStore(t)
	for _, email := range []string{"a@example.com", "b@example.com"} {
		if err := s.CreateUser(&UserRecord{Email: email, Scope: "namespace:x:r"}); err != nil {
			t.Fatal(err)
		}
	}
	calls, seen := 0, ""
	n, err := s.RewriteScopes(func(string) string {
		// Two looks, then each account's own turn: the fourth call is the second's.
		if calls++; calls == 4 {
			u, err := s.GetUser("a@example.com")
			if err != nil {
				t.Error(err)
				return "namespace:y:r"
			}
			seen = u.Scope
		}
		return "namespace:y:r"
	})
	if err != nil || n != 2 {
		t.Fatalf("rewrote %d (%v)", n, err)
	}
	if seen != "namespace:y:r" {
		t.Errorf("the first account while the second was taken: %q", seen)
	}
}

// Looking up a live session, and a touch that extends nothing, wait for no writer.
func TestLookupSession_ALiveSessionIsAnsweredWhileTheStoreIsWritten(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLookupSession_ALiveSessionIsAnsweredWhileTheStoreIsWritten")()
	s := openTestStore(t)
	now := time.Now()
	session, err := s.CreateSession("a@example.com", now, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	writer, err := s.db.Begin(true)
	if err != nil {
		t.Fatal(err)
	}
	asked := make(chan error, 1)
	go func() {
		_, err := s.LookupSession(session.ID, now)
		if err == nil {
			err = s.TouchSession(session.ID, now, time.Minute)
		}
		asked <- err
	}()
	// DERIVED: ends the look for an answer, as above.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	answered := false
	select {
	case err = <-asked:
		answered = true
	case <-ctx.Done():
	}
	if rerr := writer.Rollback(); rerr != nil {
		t.Error(rerr)
	}
	if !answered {
		err = <-asked
		t.Errorf("looking up and touching a session: no answer while the store was written (err %v, once released)", err)
	} else if err != nil {
		t.Errorf("looking up and touching a session: %v", err)
	}
}
