package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/authz"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/reqtrace"
	"github.com/sopranoworks/shoka/pkg/serverurl"
)

// ListenerHandler assembles the OAuth MCP listener's HTTP handler. The RFC 9728 /
// RFC 8414 discovery documents and the /authorize + /token endpoints are mounted
// WITHOUT auth (they must be reachable before a token exists); the OAuth-enforcing
// MCP handler is the "/" catch-all. The MCP handler is path-agnostic, so the
// catch-all serves it on /mcp and elsewhere. This handler is built ONLY for the
// OAuth port — a plain MCP port wraps the bare MCP handler with its own
// static-bearer-or-none authenticator and has no discovery/AS surface.
//
// mcpRouteTag, when non-empty, wraps the MCP catch-all in reqtrace.Route(tag, …)
// INSIDE the authenticator: a token-bearing request that 401s at the auth stage
// then shows route="unrouted" (blocked before routing) while a valid request shows
// route=<tag> — the disambiguation Shoka's B-53 tracing relies on ("mcp-dispatch").
// Pass "" to mount the bare MCP handler with no route tag.
func ListenerHandler(discoveryCfg DiscoveryConfig, authServer *AuthServer, mcpHandler http.Handler, authenticator *auth.Authenticator, mcpRouteTag string) http.Handler {
	mux := http.NewServeMux()
	RegisterDiscovery(mux, discoveryCfg) // RFC 9728 / RFC 8414, no auth
	if authServer != nil {
		authServer.RegisterEndpoints(mux) // /authorize + /token, no bearer (they mint one)
	}
	inner := mcpHandler
	if mcpRouteTag != "" {
		inner = reqtrace.Route(mcpRouteTag, mcpHandler)
	}
	mux.Handle("/", authenticator.Middleware(inner))
	return mux
}

// NewTokenValidator returns the OAuth access-token enforcement closure for the MCP
// path: it requires a valid OAuth access token and attaches its bound principal to
// the request (→ the write path's commit Committer). The RejectReason is
// logging-only — it names WHY a token was rejected; the allow/deny decision is the
// bool alone, so the wire behaviour is exactly the store's accept/reject.
//
// The exact, security-sensitive semantics (do not "improve" while sharing):
//   - empty token            → ReasonMissingBearer
//   - Lookup error           → ReasonInvalidToken, upgraded to ReasonExpired when
//     the store reports oauthstore.ErrExpired
//   - resolved but Name==""  → ReasonPrincipalUnresolved (defensive)
//   - empty Scope            → read AS "*" (all-access) for tokens minted before the
//     scope field existed
//
// ClientID is carried for diagnostic logging only; the commit identity uses
// Name/Email.
func NewTokenValidator(store *oauthstore.Store) func(token string) (auth.Principal, auth.RejectReason, bool) {
	return func(token string) (auth.Principal, auth.RejectReason, bool) {
		if token == "" {
			return auth.Principal{}, auth.ReasonMissingBearer, false
		}
		rec, lerr := store.Lookup(token, time.Now())
		if lerr != nil {
			reason := auth.ReasonInvalidToken
			if errors.Is(lerr, oauthstore.ErrExpired) {
				reason = auth.ReasonExpired
			}
			return auth.Principal{}, reason, false
		}
		if rec.Principal.Name == "" {
			return auth.Principal{}, auth.ReasonPrincipalUnresolved, false
		}
		scope := authz.WithDefault(rec.Scope)
		return auth.Principal{Name: rec.Principal.Name, Email: rec.Principal.Email, ClientID: rec.ClientID, Scope: scope, ExtraPermissions: rec.ExtraPermissions}, "", true
	}
}

// SetupConfig carries the per-service inputs for constructing the OAuth
// authorization-server trio (token store + AuthServer + enforcing auth.Config).
type SetupConfig struct {
	// StorePath is the oauth.db path passed to oauthstore.Open.
	StorePath string
	// ExternalURL is server.mcp.oauth.external_url; empty falls back to
	// per-request X-Forwarded-* headers for both the RFC 9728 challenge composer
	// and the AuthServer's issued-token resource.
	ExternalURL string
	// BoundPrincipal is the operator principal stamped on an issued token once a
	// domain's per-domain consent verifies the /authorize submission. It carries
	// no credential.
	BoundPrincipal oauthstore.Principal
	// AccessTTL / RefreshTTL / CodeTTL are passed to NewAuthServer, which clamps a
	// zero/negative value to its finite default — so leaving one zero requests the
	// default (never "forever").
	AccessTTL  time.Duration
	RefreshTTL time.Duration
	CodeTTL    time.Duration
	// Cleaner configures the dead-series GC (the only GC the OAuth store has),
	// started under ctx.
	Cleaner oauthstore.CleanerConfig
	Logger  *slog.Logger
	// PostValidate, when non-nil, runs after a token successfully resolves to a
	// principal, before ValidateToken returns ok. It is a side-effect hook only
	// (e.g. agent-activity accounting); it cannot change the allow/deny decision
	// or the resolved principal.
	PostValidate func(token string, p auth.Principal)
}

// Setup is the constructed OAuth authorization-server trio: the token store (the
// caller owns Close and any service-specific store steps — seeding, self-issuer,
// admin wiring), the AuthServer serving /authorize + /token, and the enforcing
// auth.Config (RFC 9728 challenge composer + token-enforcement closure) for the
// MCP path.
type Setup struct {
	Store      *oauthstore.Store
	AuthServer *AuthServer
	AuthConfig auth.Config
}

// NewSetup opens the OAuth token store, starts its dead-series cleaner, builds the
// CIMD verifier (trust sourced from the store's dynamic domain registry),
// constructs the AuthServer, and assembles the enforcing auth.Config. It performs
// the store-open / cleaner / verifier / AuthServer / ValidateToken assembly that
// was independently hand-copied in Shoka's and GitCote's cmd main packages; each
// service still runs its own service-specific steps on the returned Store before
// starting the listener (no request is served until the listener starts, so the
// relative order of those boot-time store mutations is immaterial).
func NewSetup(ctx context.Context, cfg SetupConfig) (*Setup, error) {
	store, err := oauthstore.Open(cfg.StorePath)
	if err != nil {
		return nil, fmt.Errorf("open oauth token store: %w", err)
	}

	// Dead-series cleaner: a periodic sweep deleting fully-dead token series
	// (refresh expired + grace). The store has no other GC, so dead series
	// otherwise accumulate forever.
	store.StartCleaner(ctx, cfg.Cleaner)

	// Trust source is the dynamic domain store (managed via the web UI); the static
	// allowlist is retired, so construct with no static domains and switch trust
	// onto the store.
	verifier := NewVerifier(nil)
	verifier.SetTrustedSource(store.TrustedDomain)
	authServer := NewAuthServer(store, verifier, AuthServerConfig{
		ExternalURL:    cfg.ExternalURL,
		BoundPrincipal: cfg.BoundPrincipal,
		AccessTTL:      cfg.AccessTTL,
		RefreshTTL:     cfg.RefreshTTL,
		CodeTTL:        cfg.CodeTTL,
		Logger:         cfg.Logger,
	})

	validate := NewTokenValidator(store)
	authConfig := auth.Config{
		// The 401 challenge advertises where to find the Protected Resource
		// Metadata (RFC 9728 §5.1), composed per-request so a proxy's
		// X-Forwarded-* headers can drive it when no external_url is configured.
		ResourceMetadataURL: func(r *http.Request) string {
			base, berr := serverurl.Base(cfg.ExternalURL, r)
			if berr != nil {
				return ""
			}
			return serverurl.ProtectedResourceMetadataURL(base)
		},
		ValidateToken: func(token string) (auth.Principal, auth.RejectReason, bool) {
			p, reason, ok := validate(token)
			if ok && cfg.PostValidate != nil {
				cfg.PostValidate(token, p)
			}
			return p, reason, ok
		},
	}

	return &Setup{Store: store, AuthServer: authServer, AuthConfig: authConfig}, nil
}
