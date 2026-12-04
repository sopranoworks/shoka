package uiws

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/userstore"
	bolt "go.etcd.io/bbolt"
)

const removedClient = "https://app.example.test/client"

type removalFixture struct {
	path          string
	store         *oauthstore.Store
	domain, conf  oauthstore.RegistrationEntry
	domainSeries  oauthstore.SeriesRecord
	confSeries    oauthstore.SeriesRecord
	pendingDomain string
	pendingConf   string
}

// newRemovalFixture is a store with a trusted domain and a confidential client, each with a
// connection and an authorization code not yet exchanged. With unreadable, one series cannot be
// decoded, which is a revocation that fails.
func newRemovalFixture(t *testing.T, unreadable bool) *removalFixture {
	t.Helper()
	f := &removalFixture{path: filepath.Join(t.TempDir(), "oauth.db")}
	open := func() {
		s, err := oauthstore.Open(f.path)
		if err != nil {
			t.Fatal(err)
		}
		f.store = s
	}
	open()
	t.Cleanup(func() { _ = f.store.Close() })
	now := time.Now()
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	var err error
	f.domain, err = f.store.CreateRegistration(oauthstore.RegistrationModeDomain, "example.test", now)
	must(err)
	f.conf, _, err = f.store.IssueConfidentialClient("namespace:x:r", "c", time.Hour, now)
	must(err)
	series := func(client string) oauthstore.SeriesRecord {
		r, err := f.store.NewSeries(client, oauthstore.Principal{Email: "bob@x.com"}, "https://example.com/mcp", "namespace:x:r", "", now, time.Hour, time.Hour)
		must(err)
		return r
	}
	f.domainSeries, f.confSeries = series(removedClient), series(f.conf.Identifier)
	code := func(client string) string {
		c, err := oauthstore.NewHandle()
		must(err)
		must(f.store.PutCode(c, oauthstore.CodeRecord{ClientID: client, Expiry: now.Add(time.Hour)}))
		return c
	}
	f.pendingDomain, f.pendingConf = code(removedClient), code(f.conf.Identifier)
	if unreadable {
		must(f.store.Close())
		db, err := bolt.Open(f.path, 0o600, &bolt.Options{Timeout: time.Second})
		must(err)
		must(db.Update(func(tx *bolt.Tx) error { return tx.Bucket([]byte("series")).Put([]byte("zz"), []byte("{")) }))
		must(db.Close())
		open()
	}
	return f
}

// ask sends one message to the core handlers as an administrator and returns the frame that
// answers it.
func ask(t *testing.T, core *CoreHandlers, msgType MessageType, payload any) WSMessage {
	t.Helper()
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	srv := httptest.NewServer(withScope("*", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		client := NewClient(conn, "ws-removal", r)
		for {
			var msg WSMessage
			if conn.ReadJSON(&msg) != nil {
				return
			}
			core.Dispatch(client, msg.Type, msg.Payload)
		}
	})))
	t.Cleanup(srv.Close)
	conn := dialWS(t, srv.URL)
	t.Cleanup(func() { _ = conn.Close() })
	sendWS(t, conn, msgType, payload)
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var msg WSMessage
	if err := conn.ReadJSON(&msg); err != nil {
		t.Fatalf("%s: %v", msgType, err)
	}
	return msg
}

func refusal(t *testing.T, got WSMessage, asked MessageType, says ...string) {
	t.Helper()
	if got.Type == asked {
		t.Fatalf("%s answered success though the revocation failed: %s", asked, got.Payload)
	}
	var s string
	b, _ := json.Marshal(got)
	s = string(b)
	for _, want := range says {
		if !strings.Contains(s, want) {
			t.Errorf("%s: the refusal does not say %q: %s", asked, want, s)
		}
	}
}

// A removal or a change of scope whose revocation fails is refused, saying so, and nothing of it
// is done.
func TestOAuthRemoval_AFailedRevocationRefusesAndDoesNothing(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOAuthRemoval_AFailedRevocationRefusesAndDoesNothing")()
	for _, c := range []struct {
		name    string
		msg     MessageType
		payload func(f *removalFixture) any
		id      func(f *removalFixture) string
	}{
		{"domain delete", MsgDomainDelete, func(f *removalFixture) any { return DomainDeleteRequest{ID: f.domain.ID} }, func(f *removalFixture) string { return f.domain.ID }},
		{"confidential revoke", MsgClientRevoke, func(f *removalFixture) any { return ConfidentialRevokeRequest{ID: f.conf.ID} }, func(f *removalFixture) string { return f.conf.ID }},
		{"domain scope change", MsgDomainUpdate, func(f *removalFixture) any { return DomainUpdateRequest{ID: f.domain.ID, Scope: "namespace:y:r"} }, func(f *removalFixture) string { return f.domain.ID }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRemovalFixture(t, true)
			before, err := f.store.GetRegistration(c.id(f))
			if err != nil {
				t.Fatal(err)
			}
			refusal(t, ask(t, &CoreHandlers{oauth: f.store}, c.msg, c.payload(f)), c.msg, "revok", "nothing was changed")
			after, err := f.store.GetRegistration(c.id(f))
			if err != nil {
				t.Fatalf("the registration is gone though the call was refused: %v", err)
			}
			if after.Scope != before.Scope {
				t.Errorf("the scope was changed though the call was refused: %q", after.Scope)
			}
			for _, s := range []oauthstore.SeriesRecord{f.domainSeries, f.confSeries} {
				if _, err := f.store.Lookup(s.AccessToken, time.Now()); err != nil {
					t.Errorf("a connection was cut though the call was refused: %v", err)
				}
			}
			for _, code := range []string{f.pendingDomain, f.pendingConf} {
				if _, err := f.store.TakeCode(code, time.Now()); err != nil {
					t.Errorf("a pending code was dropped though the call was refused: %v", err)
				}
			}
		})
	}
}

// A removal also ends what has been authorized and not yet exchanged: a code of a domain that is
// gone would otherwise be exchanged for a token of every namespace.
func TestOAuthRemoval_APendingCodeGoesWithItsRegistration(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOAuthRemoval_APendingCodeGoesWithItsRegistration")()
	for _, c := range []struct {
		name string
		msg  MessageType
		do   func(f *removalFixture) (payload any, gone, kept string)
	}{
		{"domain delete", MsgDomainDelete, func(f *removalFixture) (any, string, string) {
			return DomainDeleteRequest{ID: f.domain.ID}, f.pendingDomain, f.pendingConf
		}},
		{"confidential revoke", MsgClientRevoke, func(f *removalFixture) (any, string, string) {
			return ConfidentialRevokeRequest{ID: f.conf.ID}, f.pendingConf, f.pendingDomain
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRemovalFixture(t, false)
			payload, gone, kept := c.do(f)
			if got := ask(t, &CoreHandlers{oauth: f.store}, c.msg, payload); got.Type != c.msg {
				t.Fatalf("%s: %s %s", c.msg, got.Type, got.Payload)
			}
			if _, err := f.store.TakeCode(gone, time.Now()); !errors.Is(err, oauthstore.ErrNotFound) {
				t.Errorf("the pending code can still be exchanged (%v)", err)
			}
			if _, err := f.store.TakeCode(kept, time.Now()); err != nil {
				t.Errorf("another registration's code was dropped: %v", err)
			}
		})
	}
}

// Disabling, removing or resetting a user whose tokens cannot be revoked is answered as what it
// is: the account is changed, and the tokens are not revoked.
func TestUserCutoff_AFailedRevocationIsAnswered(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUserCutoff_AFailedRevocationIsAnswered")()
	for _, c := range []struct {
		name    string
		msg     MessageType
		payload any
		done    string
	}{
		{"disable", MsgAdminSetUserEnabled, AdminSetEnabledRequest{Email: "bob@x.com", Enabled: false}, "disabled"},
		{"remove", MsgAdminRemoveUser, AdminRemoveUserRequest{Email: "bob@x.com"}, "removed"},
		{"password reset", MsgAdminSetUserPassword, AdminSetPasswordRequest{Email: "bob@x.com", Password: "another-long-password"}, "password was reset"},
	} {
		t.Run(c.name, func(t *testing.T) {
			us := testUserStore(t)
			ph, err := userstore.HashPassword("hunter2hunter2")
			if err != nil {
				t.Fatal(err)
			}
			if err := us.CreateFirstAdmin(&userstore.UserRecord{Email: "u@example.com", PasswordHash: ph}); err != nil {
				t.Fatal(err)
			}
			if err := us.CreateUser(&userstore.UserRecord{Email: "bob@x.com", PasswordHash: ph, Scope: "namespace:x:r"}); err != nil {
				t.Fatal(err)
			}
			f := newRemovalFixture(t, true)
			refusal(t, ask(t, &CoreHandlers{users: us, oauth: f.store}, c.msg, c.payload), c.msg, c.done, "NOT revoked")
		})
	}
}

// plainStore is a store with the methods of OAuthConnectionStore and no others: it cannot
// change a registration and revoke its connections in one operation.
type plainStore struct{ OAuthConnectionStore }

// Such a store has the removal or change refused, and nothing of it is done.
func TestOAuthRemoval_AStoreThatCannotDoBothAtOnceIsRefused(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestOAuthRemoval_AStoreThatCannotDoBothAtOnceIsRefused")()
	for _, c := range []struct {
		name    string
		msg     MessageType
		payload func(f *removalFixture) any
		id      func(f *removalFixture) string
	}{
		{"domain delete", MsgDomainDelete, func(f *removalFixture) any { return DomainDeleteRequest{ID: f.domain.ID} }, func(f *removalFixture) string { return f.domain.ID }},
		{"confidential revoke", MsgClientRevoke, func(f *removalFixture) any { return ConfidentialRevokeRequest{ID: f.conf.ID} }, func(f *removalFixture) string { return f.conf.ID }},
		{"domain scope change", MsgDomainUpdate, func(f *removalFixture) any { return DomainUpdateRequest{ID: f.domain.ID, Scope: "namespace:y:r"} }, func(f *removalFixture) string { return f.domain.ID }},
		{"domain lifetime change", MsgDomainUpdate, func(f *removalFixture) any { return DomainUpdateRequest{ID: f.domain.ID, AccessTTLSeconds: 60} }, func(f *removalFixture) string { return f.domain.ID }},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newRemovalFixture(t, false)
			before, err := f.store.GetRegistration(c.id(f))
			if err != nil {
				t.Fatal(err)
			}
			core := &CoreHandlers{oauth: plainStore{f.store}}
			refusal(t, ask(t, core, c.msg, c.payload(f)), c.msg, "in one operation", "nothing was changed")
			after, err := f.store.GetRegistration(c.id(f))
			if err != nil {
				t.Fatalf("the registration is gone though the call was refused: %v", err)
			}
			if after.Scope != before.Scope || !reflect.DeepEqual(after.TTL, before.TTL) {
				t.Errorf("the registration was changed though the call was refused: %+v", after)
			}
			for _, s := range []oauthstore.SeriesRecord{f.domainSeries, f.confSeries} {
				if _, err := f.store.Lookup(s.AccessToken, time.Now()); err != nil {
					t.Errorf("a connection was cut though the call was refused: %v", err)
				}
			}
			for _, code := range []string{f.pendingDomain, f.pendingConf} {
				if _, err := f.store.TakeCode(code, time.Now()); err != nil {
					t.Errorf("a pending code was dropped though the call was refused: %v", err)
				}
			}
		})
	}
}
