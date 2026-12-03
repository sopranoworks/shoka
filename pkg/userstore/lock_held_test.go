package userstore

import (
	"context"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// A rewrite of scopes goes over every account in one write transaction of the store. Held at
// its second account, it does not hold up a request of another's session.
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
