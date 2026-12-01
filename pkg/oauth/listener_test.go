package oauth_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/oauth"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func mcpProbe(t *testing.T, h http.Handler, path string) int {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec.Code
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
}

// The OAuth listener handler: the discovery documents are reachable without a
// token while the MCP catch-all stays auth-enforced. (Moved verbatim from
// cmd/shoka when oauthListenerHandler was promoted to oauth.ListenerHandler.)
func TestListenerHandlerDiscoveryReachable(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListenerHandlerDiscoveryReachable")()
	a := auth.New(auth.Config{Enabled: true, Tokens: []string{"secret"}})
	h := oauth.ListenerHandler(oauth.DiscoveryConfig{ExternalURL: "https://public.example"}, nil, okHandler(), a, "mcp-dispatch")

	for _, p := range []string{
		"/.well-known/oauth-protected-resource/mcp",
		"/.well-known/oauth-protected-resource",
		"/.well-known/oauth-authorization-server",
	} {
		if code := mcpProbe(t, h, p); code != http.StatusOK {
			t.Fatalf("%s must be reachable without auth, got %d", p, code)
		}
	}
	if code := mcpProbe(t, h, "/mcp"); code != http.StatusUnauthorized {
		t.Fatalf("/mcp must require auth, got %d", code)
	}
}

// With an AuthServer wired, /authorize and /token are mounted ahead of the
// auth-enforced catch-all: they are reachable without a bearer (they are how a
// token is obtained), so they never return the 401 the catch-all would.
func TestListenerHandlerMountsAuthServer(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListenerHandlerMountsAuthServer")()
	a := auth.New(auth.Config{Enabled: true, Tokens: []string{"secret"}})
	store, err := oauthstore.Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	as := oauth.NewAuthServer(store, oauth.NewVerifier(nil), oauth.AuthServerConfig{ExternalURL: "https://public.example"})
	h := oauth.ListenerHandler(oauth.DiscoveryConfig{ExternalURL: "https://public.example"}, as, okHandler(), a, "mcp-dispatch")

	// GET /authorize with no params: the endpoint runs (on-page client error),
	// it does NOT fall through to the 401 catch-all.
	if code := mcpProbe(t, h, "/authorize"); code == http.StatusUnauthorized {
		t.Fatalf("/authorize must be mounted (reachable without a token), got 401")
	}
	// GET /token: method not allowed (it is POST-only) — again, not the 401.
	if code := mcpProbe(t, h, "/token"); code == http.StatusUnauthorized {
		t.Fatalf("/token must be mounted (reachable without a token), got 401")
	}
}

// An empty mcpRouteTag mounts the bare MCP handler (no reqtrace.Route wrap) — the
// GitCote-side call form. Behaviour on the wire is unchanged: discovery is still
// open, the catch-all still enforces auth.
func TestListenerHandlerEmptyRouteTag(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListenerHandlerEmptyRouteTag")()
	a := auth.New(auth.Config{Enabled: true, Tokens: []string{"secret"}})
	h := oauth.ListenerHandler(oauth.DiscoveryConfig{ExternalURL: "https://public.example"}, nil, okHandler(), a, "")
	if code := mcpProbe(t, h, "/.well-known/oauth-protected-resource"); code != http.StatusOK {
		t.Fatalf("discovery must be reachable without auth, got %d", code)
	}
	if code := mcpProbe(t, h, "/mcp"); code != http.StatusUnauthorized {
		t.Fatalf("/mcp must require auth, got %d", code)
	}
}

// End-to-end through the PROMOTED wiring: NewSetup builds the trio, ListenerHandler
// mounts discovery + the AS endpoints + the auth-enforced MCP catch-all from the
// setup's AuthConfig, and a token minted by the store (the same primitive /token
// uses) authenticates a real MCP call while discovery stays open and an
// unauthenticated call 401s. This exercises the promoted code path issue→enforce,
// not just the isolated validator.
func TestListenerHandlerEndToEndWithSetup(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListenerHandlerEndToEndWithSetup")()
	setup, err := oauth.NewSetup(context.Background(), oauth.SetupConfig{
		StorePath:      filepath.Join(t.TempDir(), "oauth.db"),
		ExternalURL:    "https://public.example",
		BoundPrincipal: oauthstore.Principal{Name: "op", Email: "op@example.com"},
		Cleaner:        oauthstore.CleanerConfig{Enabled: false},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setup.Store.Close() })

	var reached bool
	mcp := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached = true
		w.WriteHeader(http.StatusOK)
	})
	authenticator := auth.New(auth.Config{
		ResourceMetadataURL: setup.AuthConfig.ResourceMetadataURL,
		ValidateToken:       setup.AuthConfig.ValidateToken,
	})
	h := oauth.ListenerHandler(oauth.DiscoveryConfig{ExternalURL: "https://public.example"}, setup.AuthServer, mcp, authenticator, "mcp-dispatch")

	// Discovery is reachable without a token.
	if code := mcpProbe(t, h, "/.well-known/oauth-protected-resource"); code != http.StatusOK {
		t.Fatalf("discovery must be open, got %d", code)
	}
	// An unauthenticated MCP call is rejected before the handler.
	if code := mcpProbe(t, h, "/mcp"); code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated /mcp must be 401, got %d", code)
	}
	if reached {
		t.Fatal("MCP handler must not be reached without a valid token")
	}

	// Mint a live access token exactly as /token does, then present it: the
	// authenticated MCP call now reaches the handler.
	rec, err := setup.Store.NewSeries(
		"client-1",
		oauthstore.Principal{Name: "op", Email: "op@example.com"},
		"https://public.example/mcp",
		"", "tok", time.Now(), time.Hour, time.Hour, nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+rec.AccessToken)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("authenticated /mcp must reach the handler (200), got %d", w.Code)
	}
	if !reached {
		t.Fatal("MCP handler must be reached with a valid token")
	}
}

// newTokenStore opens a store and mints one live series for principal "op", so
// Lookup(token) resolves. Returns the store and the live access token.
func newTokenStore(t *testing.T) (*oauthstore.Store, string) {
	t.Helper()
	store, err := oauthstore.Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	rec, err := store.NewSeries(
		"client-1",
		oauthstore.Principal{Name: "op", Email: "op@example.com"},
		"https://public.example/mcp",
		"", // empty scope → validator must read it as "*"
		"tok",
		time.Now(),
		time.Hour,
		time.Hour,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	return store, rec.AccessToken
}

// NewTokenValidator preserves the exact reject-reason taxonomy and principal
// mapping the cmd-inline closure had (audit D3 — the security-sensitive core).
func TestNewTokenValidator(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewTokenValidator")()
	store, token := newTokenStore(t)
	validate := oauth.NewTokenValidator(store)

	t.Run("empty token → missing-bearer", func(t *testing.T) {
		p, reason, ok := validate("")
		if ok || reason != auth.ReasonMissingBearer || p.Name != "" {
			t.Fatalf("got (%+v, %q, %v)", p, reason, ok)
		}
	})

	t.Run("unknown token → invalid-token", func(t *testing.T) {
		p, reason, ok := validate("no-such-token")
		if ok || reason != auth.ReasonInvalidToken || p.Name != "" {
			t.Fatalf("got (%+v, %q, %v)", p, reason, ok)
		}
	})

	t.Run("valid token → principal, empty scope read as *", func(t *testing.T) {
		p, reason, ok := validate(token)
		if !ok {
			t.Fatalf("valid token rejected: reason=%q", reason)
		}
		if reason != "" {
			t.Fatalf("valid token must carry no reject reason, got %q", reason)
		}
		if p.Name != "op" || p.Email != "op@example.com" {
			t.Fatalf("principal mismatch: %+v", p)
		}
		if p.ClientID != "client-1" {
			t.Fatalf("ClientID not carried through: %q", p.ClientID)
		}
		if p.Scope != "*" {
			t.Fatalf("empty stored scope must be read as \"*\", got %q", p.Scope)
		}
	})
}

// An expired access token is reported with ReasonExpired (distinct from
// invalid-token), preserving the store's ErrExpired branch.
func TestNewTokenValidatorExpired(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewTokenValidatorExpired")()
	store, err := oauthstore.Open(filepath.Join(t.TempDir(), "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	// Mint a series that is already expired (issued in the past, TTL smaller than
	// the elapsed offset) so Lookup(now) returns ErrExpired.
	rec, err := store.NewSeries(
		"client-1",
		oauthstore.Principal{Name: "op", Email: "op@example.com"},
		"https://public.example/mcp",
		"namespace:ns:r",
		"tok",
		time.Now().Add(-2*time.Hour),
		time.Hour, // expired an hour ago
		time.Hour,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	validate := oauth.NewTokenValidator(store)
	p, reason, ok := validate(rec.AccessToken)
	if ok {
		t.Fatal("expired token must not validate")
	}
	if reason != auth.ReasonExpired {
		t.Fatalf("expired token must report ReasonExpired, got %q", reason)
	}
	if p.Name != "" {
		t.Fatalf("expired token must yield no principal, got %+v", p)
	}
}

// NewSetup builds a usable trio: the AuthConfig's ValidateToken accepts a live
// token from the returned store, the PostValidate hook fires exactly on the
// success path (GitCote's agent-activity divergence), and the AuthServer +
// ResourceMetadataURL composer are wired.
func TestNewSetup(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestNewSetup")()
	dir := t.TempDir()
	var hookToken string
	var hookName string
	setup, err := oauth.NewSetup(context.Background(), oauth.SetupConfig{
		StorePath:      filepath.Join(dir, "oauth.db"),
		ExternalURL:    "https://public.example",
		BoundPrincipal: oauthstore.Principal{Name: "op", Email: "op@example.com"},
		Cleaner:        oauthstore.CleanerConfig{Enabled: false},
		PostValidate: func(token string, p auth.Principal) {
			hookToken = token
			hookName = p.Name
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = setup.Store.Close() })

	if setup.AuthServer == nil {
		t.Fatal("AuthServer must be constructed")
	}
	if setup.AuthConfig.ValidateToken == nil {
		t.Fatal("AuthConfig.ValidateToken must be set")
	}
	if setup.AuthConfig.ResourceMetadataURL == nil {
		t.Fatal("AuthConfig.ResourceMetadataURL must be set")
	}

	// A rejected token must NOT fire the PostValidate hook.
	if _, _, ok := setup.AuthConfig.ValidateToken("bogus"); ok {
		t.Fatal("bogus token must not validate")
	}
	if hookToken != "" || hookName != "" {
		t.Fatalf("PostValidate must not fire on rejection, got token=%q name=%q", hookToken, hookName)
	}

	// A live token validates AND fires the hook exactly once with the resolved
	// principal.
	rec, err := setup.Store.NewSeries(
		"client-1",
		oauthstore.Principal{Name: "op", Email: "op@example.com"},
		"https://public.example/mcp",
		"namespace:ns:r",
		"tok",
		time.Now(),
		time.Hour,
		time.Hour,
		nil,
	)
	if err != nil {
		t.Fatal(err)
	}
	p, reason, ok := setup.AuthConfig.ValidateToken(rec.AccessToken)
	if !ok {
		t.Fatalf("live token rejected: reason=%q", reason)
	}
	if p.Name != "op" {
		t.Fatalf("principal mismatch: %+v", p)
	}
	if hookToken != rec.AccessToken || hookName != "op" {
		t.Fatalf("PostValidate hook not fired with resolved principal: token=%q name=%q", hookToken, hookName)
	}

	// The RFC 9728 composer resolves a Protected-Resource-Metadata URL under the
	// configured external URL.
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if got := setup.AuthConfig.ResourceMetadataURL(req); got == "" {
		t.Fatal("ResourceMetadataURL must resolve under a configured external_url")
	}
}
