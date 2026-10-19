package llm

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A package-level guard against a real vendor request escaping this test binary.
//
// # What happened
//
// `endpointOr` falls back to each ranking wire's documented VENDOR ENDPOINT when no
// address is configured — correct for the library, since a Go caller with no BaseURL
// means the vendor — but it means any test, or any BREAK of a test, that reaches
// Rerank with an empty BaseURL issues a real request to api.voyageai.com, api.cohere.com
// or discoveryengine.googleapis.com, carrying whatever query, passages and key the
// test holds, unless something stops it.
//
// # Why the per-test stand-ins do not cover it
//
// They set BaseURL to an httptest stand-in, so the fallback arm is never taken.
// One test (TestHosted_TheVendorsCredentialIsRequiredAtTheVendorsOwnEndpoint)
// holds the vendor arm deliberately, with its own transport that fails the test if a
// request is issued — safe on its own, but local to that test.
//
// # What this does
//
// http.Client{} — which every provider in this package builds (rankTransport,
// newRankTransport) — uses http.DefaultTransport when its own Transport field is nil.
// TestMain replaces the package-level http.DefaultTransport, for the whole binary, with
// one that allows a request to a loopback address (127.0.0.1 or ::1 — where every
// httptest.Server in this suite listens) and refuses everything else outright, naming
// the host it refused. A test that (by design or by a future break) reaches a real
// vendor host now fails with that message instead of returning a vendor's own 401.
func TestMain(m *testing.M) {
	real := http.DefaultTransport
	http.DefaultTransport = &packageGuardTransport{real: real}
	os.Exit(m.Run())
}

// packageGuardTransport refuses any request whose host is not loopback — where every
// stand-in in this test binary listens — instead of letting it reach a real network
// address.
type packageGuardTransport struct {
	real http.RoundTripper
}

func (g *packageGuardTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	host := req.URL.Hostname()
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return g.real.RoundTrip(req)
	}
	if host == "localhost" {
		return g.real.RoundTrip(req)
	}
	return nil, fmt.Errorf("pkg/librarian/llm test guard: refused a request to %q — "+
		"no stand-in in this process is listening there, so this would have left the "+
		"test binary for a real host", req.URL.Host)
}

// TestPackageGuard_ARequestToTheVendorsOwnEndpointIsRefused is the guard's own proof: a
// ranker built the ORDINARY way (no per-test transport swapped in, unlike
// atItsOwnEndpoint's refusingTransport) with a credential present and no BaseURL — the
// exact shape a broken endpointOr produces — is refused by the package-level guard
// rather than reaching api.voyageai.com.
func TestPackageGuard_ARequestToTheVendorsOwnEndpointIsRefused(t *testing.T) {
	t.Setenv(VoyageKeyEnv, "a-key-that-must-never-leave-this-process")
	l, err := newVoyageRanker(LLMConfig{Provider: RankProviderVoyage, Model: "m"})
	require.NoError(t, err)

	// DERIVED: a hang bound only: the guard refuses the request before any network use, so nothing is waited for
	// and a request that escaped the guard would fail the test rather than wait.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = l.rank(ctx, "q", hostedPassages)
	require.Error(t, err, "a request with no BaseURL and a credential present must have "+
		"tried to reach the vendor's own endpoint")
	assert.Contains(t, err.Error(), "test guard: refused a request to",
		"the request was not caught by the package guard: %v", err)
	assert.Contains(t, err.Error(), "api.voyageai.com")
}
