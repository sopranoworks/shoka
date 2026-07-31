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
	"fmt"
	"net/http"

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

// Connect dials the MCP endpoint with the given Bearer token and completes the
// MCP initialize handshake. A nil/expired/rejected token surfaces as a connect
// error (the server answers the handshake POST with 401).
func Connect(ctx context.Context, endpoint, token string) (*Session, error) {
	if endpoint == "" {
		return nil, fmt.Errorf("mcpclient: empty endpoint")
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "shoka-cli", Version: "0.0.0"}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: &http.Client{Transport: &bearerTransport{token: token}},
	}
	cs, err := c.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("mcpclient: connect %s: %w", endpoint, err)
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
