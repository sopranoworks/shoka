package mcpserve

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

func oauthLeg(tokens map[string]string) *auth.Authenticator {
	return auth.New(auth.Config{
		ValidateToken: func(token string) (auth.Principal, auth.RejectReason, bool) {
			if scope, ok := tokens[token]; ok {
				return auth.Principal{Name: token, Scope: scope}, "", true
			}
			return auth.Principal{}, auth.ReasonInvalidToken, false
		},
	})
}

func header(bearer string) http.Header {
	h := http.Header{}
	if bearer != "" {
		h.Set("Authorization", "Bearer "+bearer)
	}
	return h
}

// pinned is a context already carrying a principal, standing in for the session's
// connect-time context that the SDK replays on every later request.
func pinned() context.Context {
	return auth.WithPrincipal(context.Background(), auth.Principal{Name: "session-creator", Scope: "nsA:admin"})
}

func TestApplyPrincipal(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestApplyPrincipal")()
	oauth := oauthLeg(map[string]string{"tok-bob": "nsB:admin"})
	static := auth.New(auth.Config{Enabled: true, Tokens: []string{"static-tok"}})
	disabled := auth.New(auth.Config{})

	tests := []struct {
		name    string
		legs    []CredentialResolver
		bearer  string
		want    string // expected principal name; "" means "no principal"
		wantErr bool
	}{
		{
			name:   "oauth token replaces the pinned principal",
			legs:   []CredentialResolver{oauth},
			bearer: "tok-bob",
			want:   "tok-bob",
		},
		{
			name:   "static bearer masks the pinned principal",
			legs:   []CredentialResolver{static},
			bearer: "static-tok",
			want:   "",
		},
		{
			name:   "disabled leg with no credential masks the pinned principal",
			legs:   []CredentialResolver{disabled},
			bearer: "",
			want:   "",
		},
		{
			// Fail-closed. Clearing here would hand an unrecognized caller the
			// no-principal posture, which authz reads as unrestricted.
			name:    "unrecognized credential is refused, not cleared",
			legs:    []CredentialResolver{oauth},
			bearer:  "tok-unknown",
			wantErr: true,
		},
		{
			// The laundering guard: a permissive leg must not turn another leg's
			// rejected token into the no-principal posture.
			name:    "a disabled leg cannot launder a rejected oauth token",
			legs:    []CredentialResolver{disabled, oauth},
			bearer:  "tok-unknown",
			wantErr: true,
		},
		{
			name:   "a principal wins over another leg's bare acceptance",
			legs:   []CredentialResolver{disabled, static, oauth},
			bearer: "tok-bob",
			want:   "tok-bob",
		},
		{
			name:    "no legs configured refuses rather than clearing",
			legs:    nil,
			bearer:  "tok-bob",
			wantErr: true,
		},
		{
			name:   "nil legs are skipped, not treated as acceptance",
			legs:   []CredentialResolver{nil, oauth},
			bearer: "tok-bob",
			want:   "tok-bob",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, err := applyPrincipal(pinned(), header(tt.bearer), tt.legs)
			if tt.wantErr {
				if !errors.Is(err, ErrUnrecognizedCredential) {
					t.Fatalf("err = %v, want ErrUnrecognizedCredential", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			p, ok := auth.PrincipalFrom(ctx)
			switch {
			case tt.want == "" && ok:
				t.Fatalf("principal = %+v, want none — the pinned principal survived", p)
			case tt.want != "" && !ok:
				t.Fatalf("no principal, want %q", tt.want)
			case tt.want != "" && p.Name != tt.want:
				t.Fatalf("principal = %q, want %q", p.Name, tt.want)
			}
		})
	}
}

// TestWithoutPrincipalMasks is the property WithoutPrincipal exists for: an outer
// context's principal must not leak through.
func TestWithoutPrincipalMasks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestWithoutPrincipalMasks")()
	if _, ok := auth.PrincipalFrom(pinned()); !ok {
		t.Fatal("precondition: pinned context should carry a principal")
	}
	if p, ok := auth.PrincipalFrom(auth.WithoutPrincipal(pinned())); ok {
		t.Fatalf("principal = %+v, want none", p)
	}
}

// TestFixedResolver covers the leg shape mcpserve.Fixed exists for: a transport that
// admits a static credential and then binds one synthetic principal (GitCote's plain
// transport). Without it, such a leg would report bare acceptance and its principal
// would be cleared — a regression, not a fix.
func TestFixedResolver(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestFixedResolver")()
	static := auth.New(auth.Config{Enabled: true, Tokens: []string{"internal-tok"}})
	leg := Fixed(static, auth.Principal{Name: "internal", Scope: "*:r"})

	ctx, err := applyPrincipal(pinned(), header("internal-tok"), []CredentialResolver{leg})
	if err != nil {
		t.Fatalf("accepted credential: unexpected error: %v", err)
	}
	p, ok := auth.PrincipalFrom(ctx)
	if !ok || p.Name != "internal" || p.Scope != "*:r" {
		t.Fatalf("principal = %+v (present=%v), want the fixed internal/*:r principal", p, ok)
	}

	// A credential the inner leg does not admit must NOT acquire the fixed principal.
	if _, err := applyPrincipal(pinned(), header("not-the-token"), []CredentialResolver{leg}); !errors.Is(err, ErrUnrecognizedCredential) {
		t.Fatalf("rejected credential: err = %v, want ErrUnrecognizedCredential", err)
	}
}
