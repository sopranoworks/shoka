package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — the `context.WithTimeout` around a live MCP session is a HANG bound on a real
// HTTP round trip to a server in another process. The slowest such round trip ever measured
// on this machine is 35.363ms (2026-09-11, 51 trips through pkg/testspan's Trip spans; the
// same measurement derives internal/config's defaultShutdownGrace). Every budget here is
// three to four orders of magnitude above it, so it cannot be reached by a slow server, only
// by one that stopped answering.
//
// DERIVED — the settle sleeps (20ms, 50ms, 100ms) exist where the thing being waited for
// announces nothing, and their floor is testspan.InProcessLatency (81µs, the worst goroutine
// start-to-run measured here under -race): fifty milliseconds is 617 times it.
//
// DERIVED — the sub-second net.DialTimeout is a bound on a LOOPBACK connect, not on a
// server: a connect to 127.0.0.1 completes in microseconds or is refused immediately, so
// 100–200ms is three orders of magnitude of headroom and a longer value would only make a
// port probe slower to say "nothing is there".

// Era characterisation for the go-sdk v1.7.0 upgrade (2026-07-30 directive §2).
//
// The directive asked for a proof that ONE running Shoka binary serves both a
// legacy (handshake) client and a modern (handshake-less, 2026-07-28) client.
// It also said: "If v1.7.0 turns out NOT to serve both eras as the constants
// suggest, that is the finding — report it plainly rather than working around
// it." That is what these tests establish, on the wire:
//
//   - Our STATEFUL HTTP server (the configuration Shoka ships, and the one
//     SessionTimeout reaping depends on) serves LEGACY ONLY. A modern request is
//     rejected with 400 and an explicit reason from the SDK.
//   - `server/discover` is deliberately EXEMPT from that rejection, so a modern
//     client's probe succeeds against a server that will then refuse its work.
//   - The modern protocol IS served by the same SDK version when the handler is
//     constructed with Stateless=true — proving the capability exists and
//     locating exactly what it costs.
//
// Both hand-rolled clients speak plain HTTP so the WIRE is the evidence, and a
// transcript proxy records every JSON-RPC method so "no handshake" is an
// observation rather than an assumption.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

const modernProtocolVersion = "2026-07-28"

// transcript records the JSON-RPC method of every request that crosses the wire.
type transcript struct {
	mu      sync.Mutex
	methods []string
}

func (tr *transcript) add(m string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.methods = append(tr.methods, m)
}

func (tr *transcript) list() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return append([]string(nil), tr.methods...)
}

func (tr *transcript) contains(m string) bool {
	for _, got := range tr.list() {
		if got == m {
			return true
		}
	}
	return false
}

// recordingProxy forwards every request to target verbatim, recording the
// JSON-RPC method from each body first — a transparent man-in-the-middle so the
// test observes exactly what the client sent.
func recordingProxy(t *testing.T, target string, tr *transcript) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body.Close()
		var probe struct {
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &probe)
		if probe.Method != "" {
			tr.add(probe.Method)
		}
		out, err := http.NewRequestWithContext(r.Context(), r.Method, target, bytes.NewReader(body))
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		for k, vs := range r.Header {
			for _, v := range vs {
				out.Header.Add(k, v)
			}
		}
		resp, err := testspan.Client(t, "sse").Do(out)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, vs := range resp.Header {
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

// rpcResult is the decoded JSON-RPC reply, whichever content type carried it.
type rpcResult struct {
	status    int
	sessionID string
	raw       string
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	} `json:"error"`
}

// post sends one JSON-RPC message and decodes the reply, accepting either a
// single JSON object or an SSE stream (the server chooses per request).
func post(t *testing.T, url string, body map[string]any, headers map[string]string) rpcResult {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: testspan.Transport(t, "rpc", nil)}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do: %v", err)
	}
	defer resp.Body.Close()
	payload, _ := io.ReadAll(resp.Body)

	out := rpcResult{status: resp.StatusCode, sessionID: resp.Header.Get("Mcp-Session-Id"), raw: string(payload)}
	text := string(payload)
	if strings.Contains(resp.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range strings.Split(text, "\n") {
			if after, ok := strings.CutPrefix(strings.TrimSpace(line), "data:"); ok {
				text = strings.TrimSpace(after)
				break
			}
		}
	}
	if strings.TrimSpace(text) != "" {
		_ = json.Unmarshal([]byte(text), &out)
	}
	return out
}

// modernMeta is the per-request protocol metadata the 2026-07-28 revision
// requires in place of the retired handshake.
func modernMeta() map[string]any {
	return map[string]any{
		"io.modelcontextprotocol/protocolVersion": modernProtocolVersion,
		"io.modelcontextprotocol/clientInfo": map[string]any{
			"name": "shoka-dual-era-test", "version": "0.0.1",
		},
		"io.modelcontextprotocol/clientCapabilities": map[string]any{},
	}
}

// modernHeaders mirrors the required body fields into HTTP headers, as the
// Streamable HTTP binding requires.
func modernHeaders(method, name string) map[string]string {
	h := map[string]string{"MCP-Protocol-Version": modernProtocolVersion, "Mcp-Method": method}
	if name != "" {
		h["Mcp-Name"] = name
	}
	return h
}

// startDualEraServer boots one real Shoka binary and returns its MCP endpoint.
func startDualEraServer(t *testing.T) (mcpURL string, cleanup func()) {
	t.Helper()
	baseDir := t.TempDir()
	var mcpPort int
	cleanup = startLiveServer(t, func() liveLaunch {
		httpPort := anyPort
		mcpPort = anyPort
		cfgPath := writeLiveConfig(t, baseDir, httpPort, mcpPort, "info", false, "")
		return liveLaunch{cfgPath: cfgPath, logPath: filepath.Join(t.TempDir(), "server.log"), binds: []liveBind{{"Web", &httpPort}, {"MCP-plain", &mcpPort}}}
	})
	return mcpEndpoint(mcpPort), cleanup
}

// TestEra_StatefulServerIsLegacyOnly is THE FINDING: after the v1.7.0 upgrade
// Shoka still serves only the legacy era over HTTP, because the SDK gates the
// 2026-07-28 protocol on Stateless=true — which Shoka does not (and, per the
// directive, must not) enable. Legacy works; modern is refused, with the reason.
func TestEra_StatefulServerIsLegacyOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEra_StatefulServerIsLegacyOnly")()
	realURL, cleanup := startDualEraServer(t)
	defer cleanup()

	// --- LEGACY: the classic handshake still works end to end. ---
	legacyTr := &transcript{}
	legacyProxy := recordingProxy(t, realURL, legacyTr)

	init := post(t, legacyProxy.URL, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{
			"protocolVersion": "2025-11-25",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "legacy-test", "version": "0.0.1"},
		},
	}, nil)
	if init.status != http.StatusOK || init.Error != nil {
		t.Fatalf("LEGACY initialize failed: status=%d err=%+v body=%s", init.status, init.Error, init.raw)
	}
	if init.sessionID == "" {
		t.Fatalf("LEGACY initialize returned no Mcp-Session-Id (stateful path expected)")
	}
	sessHdr := map[string]string{"Mcp-Session-Id": init.sessionID}
	post(t, legacyProxy.URL, map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}, sessHdr)

	legacyList := post(t, legacyProxy.URL, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": map[string]any{},
	}, sessHdr)
	if legacyList.status != http.StatusOK || legacyList.Error != nil {
		t.Fatalf("LEGACY tools/list failed: status=%d err=%+v body=%s", legacyList.status, legacyList.Error, legacyList.raw)
	}
	var legacyListed struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(legacyList.Result, &legacyListed); err != nil {
		t.Fatalf("LEGACY tools/list decode: %v", err)
	}
	legacyCall := post(t, legacyProxy.URL, map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "tools/call",
		"params": map[string]any{"name": "get_server_info", "arguments": map[string]any{}},
	}, sessHdr)
	if legacyCall.status != http.StatusOK || legacyCall.Error != nil {
		t.Fatalf("LEGACY tools/call failed: status=%d err=%+v", legacyCall.status, legacyCall.Error)
	}
	if !legacyTr.contains("initialize") {
		t.Fatalf("LEGACY path must perform a handshake; transcript=%v", legacyTr.list())
	}

	// --- MODERN: handshake-less, per-request _meta. REJECTED on a stateful server. ---
	modernTr := &transcript{}
	modernProxy := recordingProxy(t, realURL, modernTr)
	modernList := post(t, modernProxy.URL, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
		"params": map[string]any{"_meta": modernMeta()},
	}, modernHeaders("tools/list", ""))

	if modernTr.contains("initialize") {
		t.Fatalf("the modern probe must send no handshake; transcript=%v", modernTr.list())
	}
	if modernList.status == http.StatusOK {
		t.Fatalf("UNEXPECTED: the stateful server served a modern request. If the SDK has "+
			"changed to serve both eras statefully, this test is the thing to update. body=%s", modernList.raw)
	}
	if modernList.status != http.StatusBadRequest {
		t.Fatalf("want 400 for a modern request on a stateful server, got %d: %s", modernList.status, modernList.raw)
	}
	if !strings.Contains(modernList.raw, "only supported on stateless HTTP servers") {
		t.Fatalf("want the SDK's stateless-required reason, got: %s", modernList.raw)
	}

	t.Logf("ERA CHARACTERISATION (one real Shoka binary, stateful HTTP as shipped)\n"+
		"  LEGACY  transcript=%v  → tools=%d, tools/call OK, session=%s\n"+
		"  MODERN  transcript=%v  → HTTP %d: %s",
		legacyTr.list(), len(legacyListed.Tools), init.sessionID,
		modernTr.list(), modernList.status, strings.TrimSpace(modernList.raw))
}

// TestEra_DiscoverAdvertisesLegacyOnly is the mitigating half of the finding.
// `server/discover` is exempt from the stateful rejection, so a modern client's
// probe SUCCEEDS — but the DiscoverResult it returns advertises only the legacy
// versions, omitting 2026-07-28. A spec-conformant dual-era client therefore
// negotiates DOWN to a legacy version and performs the handshake, rather than
// being misled into sending modern requests that would be refused. That is the
// difference between "the upgrade is urgent" and "the upgrade is hygiene".
func TestEra_DiscoverAdvertisesLegacyOnly(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEra_DiscoverAdvertisesLegacyOnly")()
	realURL, cleanup := startDualEraServer(t)
	defer cleanup()

	discover := post(t, realURL, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "server/discover",
		"params": map[string]any{"_meta": modernMeta()},
	}, modernHeaders("server/discover", ""))
	if discover.status != http.StatusOK || discover.Error != nil {
		t.Fatalf("server/discover is documented as exempt; got status=%d err=%+v raw=%s",
			discover.status, discover.Error, discover.raw)
	}

	// The advertised version list is what a conformant client negotiates against.
	var d struct {
		SupportedVersions []string `json:"supportedVersions"`
	}
	if err := json.Unmarshal(discover.Result, &d); err != nil {
		t.Fatalf("decode DiscoverResult: %v (raw=%s)", err, discover.raw)
	}
	if len(d.SupportedVersions) == 0 {
		t.Fatalf("DiscoverResult advertised no versions: %s", discover.Result)
	}
	for _, v := range d.SupportedVersions {
		if v == modernProtocolVersion {
			t.Fatalf("the stateful server advertised %s but refuses modern requests — "+
				"that combination WOULD mislead a client. Advertised: %v", modernProtocolVersion, d.SupportedVersions)
		}
	}

	work := post(t, realURL, map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "tools/list",
		"params": map[string]any{"_meta": modernMeta()},
	}, modernHeaders("tools/list", ""))
	if work.status != http.StatusBadRequest {
		t.Fatalf("want the modern work request refused with 400, got %d: %s", work.status, work.raw)
	}

	t.Logf("DISCOVER IS HONEST\n  server/discover → HTTP %d advertises %v (no %s)\n  modern tools/list → HTTP %d %s",
		discover.status, d.SupportedVersions, modernProtocolVersion, work.status, strings.TrimSpace(work.raw))
}

// TestEra_StatelessHandlerServesModern proves the capability EXISTS in the same
// SDK version and locates the switch: an in-process handler built with
// Stateless=true serves a handshake-less request that the stateful handler
// refuses. This characterises the SDK; it changes nothing in Shoka (the shipped
// server keeps Stateless=false so SessionTimeout reaping stays effective).
func TestEra_StatelessHandlerServesModern(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEra_StatelessHandlerServesModern")()
	server := mcp.NewServer(&mcp.Implementation{Name: "era-probe", Version: "0.0.1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "echo", Description: "echo"},
		func(ctx context.Context, _ *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, struct{}, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, struct{}{}, nil
		})

	for _, tc := range []struct {
		name      string
		stateless bool
		wantOK    bool
	}{
		{"stateless=true serves modern", true, true},
		{"stateless=false refuses modern", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
				&mcp.StreamableHTTPOptions{Stateless: tc.stateless})
			ts := httptest.NewServer(h)
			defer ts.Close()

			tr := &transcript{}
			proxy := recordingProxy(t, ts.URL, tr)
			res := post(t, proxy.URL, map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "tools/list",
				"params": map[string]any{"_meta": modernMeta()},
			}, modernHeaders("tools/list", ""))

			if tr.contains("initialize") {
				t.Fatalf("no handshake may be sent; transcript=%v", tr.list())
			}
			gotOK := res.status == http.StatusOK && res.Error == nil
			if gotOK != tc.wantOK {
				t.Fatalf("stateless=%v: got ok=%v (status=%d raw=%s), want ok=%v",
					tc.stateless, gotOK, res.status, strings.TrimSpace(res.raw), tc.wantOK)
			}
			t.Logf("stateless=%v → HTTP %d (handshake-less request, transcript=%v)",
				tc.stateless, res.status, tr.list())
		})
	}
}

// TestEra_UnsupportedVersionRejection records how an unknown protocol version is
// actually refused. The spec asks for a typed UnsupportedProtocolVersionError
// (-32022); v1.7.0's HTTP header validation rejects earlier, with a plain-text
// 400 that still names the supported versions. Asserted as observed, not as
// wished.
func TestEra_UnsupportedVersionRejection(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEra_UnsupportedVersionRejection")()
	realURL, cleanup := startDualEraServer(t)
	defer cleanup()

	meta := modernMeta()
	meta["io.modelcontextprotocol/protocolVersion"] = "1900-01-01"
	res := post(t, realURL, map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "tools/list",
		"params": map[string]any{"_meta": meta},
	}, map[string]string{"MCP-Protocol-Version": "1900-01-01", "Mcp-Method": "tools/list"})

	if res.status != http.StatusBadRequest {
		t.Fatalf("an unsupported protocol version must be refused with 400, got %d: %s", res.status, res.raw)
	}
	if !strings.Contains(res.raw, modernProtocolVersion) {
		t.Fatalf("the rejection should name the supported versions incl. %s; got %s", modernProtocolVersion, res.raw)
	}
	t.Logf("unsupported version → HTTP %d %s", res.status, strings.TrimSpace(res.raw))
}

// TestEra_SDKClientStillWorks keeps a REAL SDK client in the picture: the
// hand-rolled cases prove the wire, this proves our actual dependency still
// drives the real server end to end after the upgrade, and records which era it
// negotiated.
func TestEra_SDKClientStillWorks(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEra_SDKClientStillWorks")()
	realURL, cleanup := startDualEraServer(t)
	defer cleanup()

	// No recording proxy here: the SDK client keeps a long-lived stream open for
	// server-initiated messages, which a synchronous man-in-the-middle would hold
	// past the test. The era signal used instead is the SESSION ID — sessions
	// exist only on the legacy/stateful path, so a non-empty id is itself the
	// evidence of which era was negotiated.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "sdk-client", Version: "0.0.1"}, nil)
	sess, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: realURL}, nil)
	if err != nil {
		t.Fatalf("SDK client connect: %v", err)
	}
	defer sess.Close()

	lt, err := sess.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("SDK ListTools: %v", err)
	}
	if len(lt.Tools) == 0 {
		t.Fatal("SDK ListTools returned no tools")
	}
	res, err := sess.CallTool(ctx, &mcp.CallToolParams{Name: "get_server_info"})
	if err != nil || res.IsError {
		t.Fatalf("SDK CallTool: err=%v isError=%v", err, res != nil && res.IsError)
	}

	era := "MODERN (sessionless)"
	if sess.ID() != "" {
		era = "LEGACY (session-based)"
	}
	t.Logf("SDK v1.7.0 client against Shoka: era=%s tools=%d sessionID=%q", era, len(lt.Tools), sess.ID())
}
