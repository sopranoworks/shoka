// Package mcpclient is the thin, importable MCP client the Shoka CLI is built on
// (B-46b). It was promoted from internal/mcpclient to the shared pkg module
// (2026-07-22) so the whole service family speaks one correct implementation
// across the internal/ visibility boundary: Shoka's cmd/shoka-cli dogfoods it,
// and Rohrpost's coder MCP bridge and GitCote's cmd/dovefeeder are meant to
// adopt it in place of their hand-copied bearer transports. The key property
// they share is the request-Clone hygiene in bearerTransport below — it never
// mutates a caller's shared *http.Request in place.
//
// It is deliberately minimal: connect to a Shoka MCP endpoint over Streamable HTTP
// with a Bearer access token, and call tools. It carries NO Shoka-specific
// judgement — no ingest rules, no format decisions, no catalog knowledge. All such
// logic lives in the server-side tools; this package only invokes them. That is
// the standing Shoka principle (server-side notification filtering, no base_dir
// direct-write, catalog/guard logic server-side) applied to the client.
//
// Authentication is a single Authorization: Bearer header, injected by a tiny
// RoundTripper on the SDK's StreamableClientTransport.HTTPClient. The richer
// browser+PKCE OAuth flow (StreamableClientTransport.OAuthHandler) is deferred —
// the foundation uses the token-to-self credential the operator pastes in.
//
// Its server-side sibling is pkg/mcpserve: this package CALLS an MCP server, that
// one SERVES as an MCP server (handler construction plus the per-request principal
// plumbing). A service that does both imports both; they share no code and no
// types, only the SDK underneath.
package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// bearerTransport injects "Authorization: Bearer <token>" on every request. It
// clones the request before mutating headers so it never rewrites a caller's
// shared *http.Request.
type bearerTransport struct {
	token string
	base  http.RoundTripper
}

func (t *bearerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r2 := r.Clone(r.Context())
	r2.Header.Set("Authorization", "Bearer "+t.token)
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(r2)
}

// NewBearerTransport returns an http.RoundTripper that injects
// "Authorization: Bearer <token>" onto a CLONE of every request, never mutating
// the caller's shared *http.Request. base is the underlying RoundTripper; nil
// means http.DefaultTransport.
//
// This is the minimal reusable unit for callers that build their own
// mcp.StreamableClientTransport with options Connect does not expose
// (DisableStandaloneSSE, a per-client Logger, a dial timeout, a distinct client
// name). Connect is a thin convenience wrapper for the Shoka CLI's needs; other
// members of the service family (Rohrpost's coder bridge, GitCote's dovefeeder)
// reuse the correct transport here while keeping full control of their transport
// options. It is the request-Clone hygiene — not the wrapper — that was
// hand-copied across the family, and the one Rohrpost's copy got wrong.
func NewBearerTransport(token string, base http.RoundTripper) http.RoundTripper {
	return &bearerTransport{token: token, base: base}
}

// Session is a connected MCP client session. Close it when done.
type Session struct {
	cs *mcp.ClientSession
}

// ValidateEndpoint says what is wrong with an endpoint before anything is dialled. An
// endpoint is an absolute http:// or https:// URL with a host: `192.168.1.35:8082` is not
// one, and handed to the SDK as it is, it surfaces as `connection closed: calling
// "initialize": client is closing: ...`, which names none of the above.
func ValidateEndpoint(endpoint string) error {
	if strings.TrimSpace(endpoint) == "" {
		return errors.New("the endpoint is empty; write it as http://host:port/mcp (or https://...)")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme == "" || !strings.Contains(endpoint, "://") {
		// "host:port" parses as scheme "host", or fails outright: either way the scheme is missing.
		return fmt.Errorf("the endpoint %q has no http:// or https:// in front of it; write it as http://host:port/mcp (or https://...)", endpoint)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("the endpoint %q uses %q; only http:// and https:// are spoken here", endpoint, u.Scheme)
	}
	if u.Host == "" {
		return fmt.Errorf("the endpoint %q names no host; write it as http://host:port/mcp (or https://...)", endpoint)
	}
	return nil
}

// recorder remembers the last HTTP exchange's status line, so a failed connect can say what
// the server answered; the SDK reports a refused handshake only as the status text.
type recorder struct {
	base http.RoundTripper

	// lock-scope: item
	mu     sync.Mutex
	status int
	www    string
	body   string
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	var body string
	if resp.StatusCode >= 300 && resp.Body != nil {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		body = strings.TrimSpace(string(b))
		resp.Body = io.NopCloser(io.MultiReader(strings.NewReader(string(b)), resp.Body))
	}
	r.mu.Lock()
	r.status, r.www, r.body = resp.StatusCode, resp.Header.Get("Www-Authenticate"), body
	r.mu.Unlock()
	return resp, nil
}

// explain turns a failed connect into what is wrong, in terms of what the server did and what
// the operator can change. The SDK's own error is kept at the end of the message and wrapped.
func (r *recorder) explain(endpoint string, err error) error {
	r.mu.Lock()
	status, www, body := r.status, r.www, r.body
	r.mu.Unlock()
	var why string
	switch {
	case status == http.StatusUnauthorized:
		why = "the server answered HTTP 401: it rejected the token. A plain listener accepts only a token listed in its server.auth.tokens; " +
			"an OAuth listener accepts only an access token that has not expired and has not been revoked (mint a new one in the web UI and run `shoka-cli auth`)"
		if www != "" {
			why += "; it also said: WWW-Authenticate: " + www
		}
	case status == http.StatusForbidden:
		why = "the server answered HTTP 403: the token was understood and is not allowed to do this"
	case status == http.StatusNotFound:
		why = "the server answered HTTP 404: nothing answers MCP at that path (the endpoint is normally http://host:port/mcp)"
	case status >= 300:
		why = fmt.Sprintf("the server answered HTTP %d", status)
		if body != "" {
			why += ": " + body
		}
	case status < 300 && strings.Contains(err.Error(), "EOF"):
		why = "the connection was closed before the handshake finished. Check the scheme and port of the endpoint: an HTTPS listener or a TLS-terminating proxy does not answer plain http://, and a plain listener does not answer https://"
	default:
		return fmt.Errorf("mcpclient: connect %s: %w", endpoint, err)
	}
	return fmt.Errorf("mcpclient: connect %s: %s (%w)", endpoint, why, err)
}

// Connect dials the MCP endpoint with the given Bearer token and completes the
// MCP initialize handshake. A rejected token, a wrong path, a wrong scheme and an endpoint
// that is not a URL each come back as a message that names them.
func Connect(ctx context.Context, endpoint, token string) (*Session, error) {
	if err := ValidateEndpoint(endpoint); err != nil {
		return nil, fmt.Errorf("mcpclient: %w", err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "shoka-cli", Version: "0.0.0"}, nil)
	rec := &recorder{base: &bearerTransport{token: token}}
	transport := &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: rec},
	}
	cs, err := c.Connect(ctx, transport, nil)
	if err != nil {
		return nil, rec.explain(endpoint, err)
	}
	return &Session{cs: cs}, nil
}

// Close ends the session.
func (s *Session) Close() error {
	if s == nil || s.cs == nil {
		return nil
	}
	return s.cs.Close()
}

// CallTool invokes an MCP tool by name with the given arguments and returns the
// raw result. It is the only call surface the CLI needs — every subcommand is a
// thin wrapper that builds args, calls a tool, and renders the result.
func (s *Session) CallTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	res, err := s.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return nil, fmt.Errorf("mcpclient: call %s: %w", name, err)
	}
	return res, nil
}
