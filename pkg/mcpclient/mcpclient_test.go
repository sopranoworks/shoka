package mcpclient

import (
	"github.com/sopranoworks/shoka/pkg/testspan"
	"net/http"
	"net/http/httptest"
	"testing"
)

// captureRT records the request it is handed without performing any I/O.
type captureRT struct{ got *http.Request }

func (c *captureRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.got = r
	return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
}

// TestBearerTransportInjectsHeader asserts the token lands on the outbound
// request as an Authorization: Bearer header.
func TestBearerTransportInjectsHeader(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBearerTransportInjectsHeader")()
	cap := &captureRT{}
	rt := NewBearerTransport("tok-123", cap)

	req, err := http.NewRequest(http.MethodGet, "http://example.test/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if got := cap.got.Header.Get("Authorization"); got != "Bearer tok-123" {
		t.Fatalf("outbound Authorization = %q, want %q", got, "Bearer tok-123")
	}
}

// TestBearerTransportDoesNotMutateCaller is the regression guard for the exact
// bug the reference implementation fixes and Rohrpost's copy has: the transport
// must Clone the request, never write the Authorization header back onto the
// caller's shared *http.Request. A transport that mutates in place would leak the
// header onto the original — this asserts it does not.
func TestBearerTransportDoesNotMutateCaller(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBearerTransportDoesNotMutateCaller")()
	cap := &captureRT{}
	rt := NewBearerTransport("secret", cap)

	req, err := http.NewRequest(http.MethodGet, "http://example.test/mcp", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.RoundTrip(req); err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	if got := req.Header.Get("Authorization"); got != "" {
		t.Fatalf("caller's request was mutated: Authorization = %q, want empty (transport must Clone)", got)
	}
	// And the clone actually differs from the original.
	if cap.got == req {
		t.Fatal("transport passed the caller's own *http.Request downstream; it must send a clone")
	}
}

// TestBearerTransportNilBaseDefaults verifies a nil base falls back to
// http.DefaultTransport and performs a real round trip.
func TestBearerTransportNilBaseDefaults(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestBearerTransportNilBaseDefaults")()
	var seen string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	rt := NewBearerTransport("live-token", nil)
	req, err := http.NewRequest(http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		t.Fatalf("RoundTrip with nil base: %v", err)
	}
	resp.Body.Close()
	if seen != "Bearer live-token" {
		t.Fatalf("server saw Authorization = %q, want %q", seen, "Bearer live-token")
	}
}
