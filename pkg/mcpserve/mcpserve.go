// Package mcpserve is the shared server side of MCP over Streamable HTTP: the
// handler construction and the per-request context plumbing that every Shoka-family
// MCP service needs. It is the server-side sibling of pkg/mcpclient.
//
// # Why this package exists
//
// The 2026-07-22 compliance check (D4) recorded that MCP handler construction
// diverged across Shoka, GitCote and Rohrpost, and ruled the divergence NOT a defect
// on the grounds that Shoka exposed no importable implementation either — every
// service called the go-sdk directly, so the constraint applied equally to all of
// them. That reasoning was sound on the evidence then available.
//
// It is superseded. Shoka and GitCote were later found to carry the SAME latent
// security defect, independently, in exactly this layer (see PrincipalMiddleware).
// Two services arriving at one defect by copying a construction idiom IS the evidence
// that the layer needed sharing. Hence the promotion: the construction and the
// per-request identity plumbing live here, once, and the fix lands for every consumer
// at the same time.
//
// Tool registration deliberately stays with each service. D4 was right about that
// part: which tools a server exposes is the service's own business, and mcp.AddTool
// is a thin SDK idiom that carries no shared policy.
//
// # Why this is not part of pkg/auth
//
// This package holds the MCP-SDK-typed half of per-request identity ON PURPOSE.
// NewHandler takes an *mcp.Server and PrincipalMiddleware returns an mcp.Middleware;
// neither can be expressed without github.com/modelcontextprotocol/go-sdk. pkg/auth
// is the family's most widely imported package and is deliberately free of external
// dependencies — GitCote's SSH daemon and git Smart-HTTP handler depend on it, and
// they have nothing to do with MCP — so the SDK stops here.
//
// The stdlib-typed half of the same work correctly lives in pkg/auth
// (ResolveHeader, CredentialOutcome, WithoutPrincipal), which is why the layering
// came out clean: SDK-free below, SDK-bound above. What stays on this side is what
// genuinely needs the SDK, plus the stdlib-typed CredentialResolver and Fixed, whose
// only caller is PrincipalMiddleware. Splitting those two out would scatter one
// decision across two packages for no dependency gain. See
// reports/2026-07-31-record-mcpserve-and-assess-boundary-complete.md §3.
package mcpserve

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/auth"
)

// Options configure NewHandler. The zero value is usable: it yields the SDK defaults
// with no idle-session reaping and a discarding logger.
type Options struct {
	// Logger is handed to the SDK handler. Nil discards.
	Logger *slog.Logger

	// SessionTimeout reaps a session that has received no client->server request for
	// this long. It is the SDK's IDLE timer — every request resets it — so an active
	// or legitimately idle-but-alive session is never cut; it bounds only ABANDONED
	// connections. Zero means never reap (the SDK default).
	SessionTimeout time.Duration
}

// NewHandler builds the Streamable-HTTP handler for server.
//
// Stateful mode (the SDK default) is deliberate and load-bearing: it is what
// SessionTimeout operates on, and what makes a stale Mcp-Session-Id fail with a 404
// the client can recover from. Statelessness is a separate decision with its own
// costs — notably that it retires per-session state entirely — and is not made here.
//
// # What a caller going away does, and does not, do
//
// Measured 2026-08-21 (disconnect_test.go): in this mode a client hanging up, or
// abandoning the connection without hanging up, does NOT close the tool handler's
// context. Nor does the idle reap — SessionTimeout fires session.Close(), and Close
// WAITS for an active request rather than cutting it. The only signal that reaches
// a running handler is MCP's own notifications/cancelled, which the SDK's canceller
// preempter turns into a context cancellation in about a millisecond.
//
// The SDK does offer StreamableHTTPOptions.PropagateRequestCancellation, which ties
// the handler's context to the HTTP request's. It is NOT available here: the option
// is honoured only on the stateless path (go-sdk mcp/streamable.go, serveStateless
// sets shouldPropagateCancellation; serveStatefulPOST never does), so taking it
// would mean giving up sessions. Any bound on work whose caller has gone therefore
// has to come from the work itself — see internal/config's
// LLMConfig.RequestTimeout, which exists for exactly this reason.
func NewHandler(server *mcp.Server, opts Options) http.Handler {
	logger := opts.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	return mcp.NewStreamableHTTPHandler(
		func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Logger: logger, SessionTimeout: opts.SessionTimeout},
	)
}

// ErrUnrecognizedCredential is returned to the caller when a request reaches tool
// dispatch carrying a credential that no configured resolver recognises.
var ErrUnrecognizedCredential = errors.New("unrecognized credential: the presented token is not valid for any configured authenticator")

// A CredentialResolver judges the credential a request carries and, if it binds one,
// returns the principal. *auth.Authenticator implements it, so a leg fronted by one
// can be passed to PrincipalMiddleware directly.
//
// The interface exists for legs whose principal is NOT derived from the credential —
// GitCote's plain transport, for instance, admits a static bearer and then injects a
// fixed read-only principal. Such a leg cannot be expressed by an Authenticator
// alone; see Fixed.
type CredentialResolver interface {
	ResolveHeader(http.Header) (auth.Principal, auth.CredentialOutcome)
}

// Fixed adapts a leg that admits a credential and then binds a CONSTANT principal,
// rather than one derived from the credential.
//
// The returned resolver yields p exactly when inner accepts the request's
// credential, and defers to inner otherwise. Use it for a transport with a single
// synthetic identity — a loopback or internal leg whose callers are all the same
// principal by construction.
func Fixed(inner CredentialResolver, p auth.Principal) CredentialResolver {
	return fixedResolver{inner: inner, principal: p}
}

type fixedResolver struct {
	inner     CredentialResolver
	principal auth.Principal
}

func (f fixedResolver) ResolveHeader(h http.Header) (auth.Principal, auth.CredentialOutcome) {
	p, outcome := f.inner.ResolveHeader(h)
	if outcome == auth.CredentialAccepted {
		return f.principal, auth.CredentialPrincipal
	}
	return p, outcome
}

// PrincipalMiddleware re-derives the authenticated principal from the CURRENT
// request, and is the fix for the stale-principal defect.
//
// # The defect
//
// The go-sdk connects a stateful Streamable-HTTP session with the FIRST request's
// context (mcp/streamable.go, serveStatefulPOST). Later POSTs on that session are fed
// through the session's existing connection, so the per-request HTTP context — and
// with it the principal that auth.Middleware injected — never reaches the handler.
// Every later call therefore observes the principal of whoever CREATED the session.
// Observed, before this middleware existed:
//
//	same session, call authenticated as alice -> scope "nsA:admin"   (correct)
//	same session, call authenticated as bob   -> scope "nsA:admin"   (alice's)
//
// In Shoka that misattributes a commit and misapplies the tools/call authz gate; in
// GitCote the same pinned principal drives authz.Authorize directly. It cuts both
// ways: a caller can be GRANTED access the session creator held and they do not, and
// DENIED access they hold and the session creator does not.
//
// # The mechanism
//
// The SDK preserves exactly one thing per request: RequestExtra.Header, the current
// request's HTTP headers. So the principal is re-derived from the credential those
// headers carry, via auth.Authenticator.ResolveHeader. Deriving identity from the
// credential is not a trust shortcut — the credential IS the authority, so a caller
// who cannot present a token cannot obtain its principal.
//
// Pass every leg of this server as a resolver (an *auth.Authenticator is one; see
// Fixed for a leg that binds a constant principal). They are combined by precedence,
// not by order:
//
//   - any leg resolves a principal -> that principal is installed, replacing whatever
//     the session was pinned to;
//   - otherwise some leg accepts the credential without binding one (loopback or
//     static bearer) -> the principal is CLEARED, so a pinned one cannot survive;
//   - otherwise -> the call fails with ErrUnrecognizedCredential.
//
// The last case is fail-closed on purpose. Clearing the principal is not a safe
// default: consumers read an absent principal as unrestricted (authz treats an empty
// scope as "*"), so silently dropping identity would turn a rejected token into
// super-user. A request can only land there if its credential stopped validating
// between the HTTP middleware admitting it and the tool dispatching — or if a leg was
// mounted without an authenticator, which is a wiring bug this refuses to paper over.
//
// Install it LAST: the SDK applies receiving middleware outermost-last, so the final
// registration runs first — before any authorization gate that reads the principal.
func PrincipalMiddleware(resolvers ...CredentialResolver) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			extra := req.GetExtra()
			if extra == nil || extra.Header == nil {
				// No HTTP request behind this call (an in-memory or stdio transport, or
				// a server-side synthesized message). There is no per-request credential
				// to derive from, so leave the context exactly as the transport built it.
				return next(ctx, method, req)
			}
			ctx, err := applyPrincipal(ctx, extra.Header, resolvers)
			if err != nil {
				return nil, err
			}
			return next(ctx, method, req)
		}
	}
}

// applyPrincipal resolves h against every authenticator and returns ctx carrying the
// resulting identity. It is separated from the middleware so the precedence rules can
// be tested directly.
func applyPrincipal(ctx context.Context, h http.Header, resolvers []CredentialResolver) (context.Context, error) {
	accepted := false
	for _, r := range resolvers {
		if r == nil {
			continue
		}
		switch p, outcome := r.ResolveHeader(h); outcome {
		case auth.CredentialPrincipal:
			return auth.WithPrincipal(ctx, p), nil
		case auth.CredentialAccepted:
			accepted = true
		}
	}
	if accepted {
		return auth.WithoutPrincipal(ctx), nil
	}
	return ctx, ErrUnrecognizedCredential
}

// LegHeader is the request header a listener stamps, with StampLeg, to say which of the
// server's listeners (legs) the request came through. It is set — not added — by the
// listener's own handler before the request reaches the MCP handler, replacing anything a
// client sent, so the value that reaches tool dispatch is the listener's, never the client's.
const LegHeader = "X-Shoka-Mcp-Leg"

// StampLeg wraps next so that every request it serves carries LegHeader = name.
func StampLeg(name string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set(LegHeader, name)
		next.ServeHTTP(w, r)
	})
}

// A LegResolver judges a request as the sole authenticator of the listener it came through.
// *auth.Authenticator implements it (ResolveLeg).
type LegResolver interface {
	ResolveLeg(http.Header) (auth.Principal, auth.CredentialOutcome)
}

// PrincipalMiddlewareByLeg is PrincipalMiddleware for a server whose listeners stamp their
// name (StampLeg): each request is judged by the leg it came through, and by that leg alone,
// so the decision at tool dispatch is the one the listener's own authenticator made at the
// HTTP layer.
//
// PrincipalMiddleware cannot do that: it does not know the leg, so it asks them all and a
// permissive (disabled) leg has to answer "unknown" to a credential, lest it launder another
// leg's rejected token into the no-principal posture. The consequence was that on a listener
// with authentication off a presented token passed the HTTP layer and the upload route and
// was then refused at tool dispatch (ErrUnrecognizedCredential). Naming the leg removes the
// need for that caution: an unstamped request, or one naming a leg that is not registered, is
// still refused (fail closed — it is a wiring bug), and a leg that does not recognise the
// credential still refuses it.
func PrincipalMiddlewareByLeg(legs map[string]LegResolver) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
			extra := req.GetExtra()
			if extra == nil || extra.Header == nil {
				return next(ctx, method, req)
			}
			ctx, err := applyPrincipalByLeg(ctx, extra.Header, legs)
			if err != nil {
				return nil, err
			}
			return next(ctx, method, req)
		}
	}
}

func applyPrincipalByLeg(ctx context.Context, h http.Header, legs map[string]LegResolver) (context.Context, error) {
	leg, ok := legs[h.Get(LegHeader)]
	if !ok || leg == nil {
		return ctx, ErrUnrecognizedCredential
	}
	switch p, outcome := leg.ResolveLeg(h); outcome {
	case auth.CredentialPrincipal:
		return auth.WithPrincipal(ctx, p), nil
	case auth.CredentialAccepted:
		return auth.WithoutPrincipal(ctx), nil
	}
	return ctx, ErrUnrecognizedCredential
}
