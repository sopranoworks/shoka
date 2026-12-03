package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// The reap announces itself: the server writes "mcp session ended" with the session id and the
// time the session had been idle (pkg/mcpserve.WatchSessionEnds). The test WAITS FOR THAT LINE,
// not for the timeout to have passed plus a margin, so a slow reaper is waited for and a fast
// one is not sat out. Waiting for it is a hang bound (awaitSessionEnded); how long the session
// was idle is read from the line and compared with the timeout from below only, so a loaded
// machine can make a reap late but cannot make a correct one fail.
//
// DERIVED - the `context.WithTimeout` around each MCP call is a HANG bound on a real HTTP
// round trip to a server in another process, whose slowest measured value on this machine is
// 35.363ms (2026-09-11, 51 trips). Ten seconds is 283 times it and thirty is 848 times it.
// Neither has fired in a recorded run.

// Live, wire-level verification of the MCP idle-session reap
// (server.mcp.session_timeout — the 2026-07-26 reap-idle-mcp-sessions directive).
//
// These drive the REAL Shoka binary (built by TestMain in live_http_interop_test.go)
// over the SDK's Streamable HTTP transport, with a deliberately SHORT session_timeout
// so the idle-reap can be observed in-test. They prove three things end to end:
//
//   - the reap is IDLE-reset, not absolute: a session that keeps making requests
//     (each < the timeout apart) survives well past the timeout (§3.1);
//   - an ABANDONED session is actually reaped — its once-valid Mcp-Session-Id later
//     404s, observed via the SERVER's own accounting, and the SDK client's next
//     call fails cleanly rather than hanging (§3.2/§3.3);
//   - concurrency is unaffected at a realistic session count (§3.4).

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// writeReapConfig writes a minimal no-auth Shoka config whose plain MCP transport
// carries an explicit server.mcp.session_timeout, and returns its path. It mirrors
// writeLiveConfig but adds the one key under test; kept separate so the shared
// helper's signature is untouched.
func writeReapConfig(t *testing.T, baseDir string, httpPort, mcpPort int, sessionTimeout string) string {
	t.Helper()
	httpListen, httpExt := listenFor(httpPort, "    ")
	mcpListen, mcpExt := listenFor(mcpPort, "      ")
	cfg := fmt.Sprintf(`server:
  http:
    listen: %q
%s  mcp:
    session_timeout: %q
    plain:
      listen: %q
%s      bearer_auth: false
  auth:
    enabled: false
    tokens: []
    allowed_origins: []
  log:
    level: "info"
    format: "text"
storage:
  base_dir: %q
`, httpListen, httpExt, sessionTimeout, mcpListen, mcpExt, baseDir)

	path := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("writeReapConfig: %v", err)
	}
	return path
}

// pickNoArgToolAndCall connects a fresh MCP session, lists tools, calls the first
// tool that takes no required arguments, and returns the live session (caller
// closes it) plus any error. Reused by every subtest below so each drives the real
// protocol path exactly like runLifecycle, without the fatal-in-goroutine hazard.
func pickNoArgToolAndCall(ctx context.Context, mcpURL string, httpClient *http.Client) (*mcp.ClientSession, error) {
	transport := &mcp.StreamableClientTransport{Endpoint: mcpURL, HTTPClient: httpClient}
	client := mcp.NewClient(&mcp.Implementation{Name: "reap-test", Version: "0.0.1"}, nil)
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		return nil, fmt.Errorf("connect: %w", err)
	}
	lt, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("list tools: %w", err)
	}
	var picked string
	for _, tool := range lt.Tools {
		if hasNoRequiredArgs(tool.InputSchema) {
			picked = tool.Name
			break
		}
	}
	if picked == "" {
		session.Close()
		return nil, fmt.Errorf("no no-argument tool advertised")
	}
	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: picked})
	if err != nil {
		session.Close()
		return nil, fmt.Errorf("call %q: %w", picked, err)
	}
	if res.IsError {
		session.Close()
		return nil, fmt.Errorf("call %q returned IsError", picked)
	}
	return session, nil
}

// callNoArgTool makes one no-arg tool call on an already-connected session.
func callNoArgTool(ctx context.Context, session *mcp.ClientSession) error {
	lt, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		return err
	}
	for _, tool := range lt.Tools {
		if hasNoRequiredArgs(tool.InputSchema) {
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: tool.Name})
			if err != nil {
				return err
			}
			if res.IsError {
				return fmt.Errorf("call %q returned IsError", tool.Name)
			}
			return nil
		}
	}
	return fmt.Errorf("no no-argument tool advertised")
}

func TestLiveMCPSessionReap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLiveMCPSessionReap")()
	// A short but load-robust idle timeout. The survive subtest keeps each idle gap
	// far below this (500ms vs 2.5s → a 2s margin), so only a >2s scheduler stall on
	// a plain time.Sleep could ever false-reap it — chosen this wide so the test
	// stays deterministic under the whole-module `-race -count=30` gate's CPU
	// saturation, where a tight margin would be a latent flake.
	const sessionTimeout = 2500 * time.Millisecond

	baseDir := t.TempDir()
	logPath := filepath.Join(t.TempDir(), "server.log")
	var mcpPort int
	cleanup := startLiveServer(t, func() liveLaunch {
		httpPort := anyPort
		mcpPort = anyPort
		cfgPath := writeReapConfig(t, baseDir, httpPort, mcpPort, sessionTimeout.String())
		return liveLaunch{cfgPath: cfgPath, logPath: logPath, binds: []liveBind{{"Web", &httpPort}, {"MCP-plain", &mcpPort}}}
	})
	defer cleanup()
	mcpURL := mcpEndpoint(mcpPort)

	// §3.1 - the reap is idle-RESET: a session kept busy is reaped a full timeout after its LAST
	// request, not a timeout after it was created. Three calls a fifth of the timeout apart, then
	// nothing: the server's own line says how long the session had been idle when it was reaped,
	// and that is at least the timeout; and the session lived longer than the timeout in total. An
	// absolute timer reaps at one timeout from creation, which is less than both.
	t.Run("idle_reset_reaps_a_timeout_after_the_last_request", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		created := time.Now()
		session, err := pickNoArgToolAndCall(ctx, mcpURL, nil)
		if err != nil {
			t.Fatalf("initial connect+call: %v", err)
		}
		defer session.Close()
		for i := 0; i < 3; i++ {
			time.Sleep(sessionTimeout / 5) // separates the two shapes; nothing waits on it
			if err := callNoArgTool(ctx, session); err != nil {
				t.Fatalf("call %d failed - an active session was reaped: %v", i+1, err)
			}
		}
		idle := awaitSessionEnded(t, logPath, session.ID())
		if idle < sessionTimeout {
			t.Fatalf("the session was reaped after %v idle, less than the %v timeout: the timeout is not reset by a request", idle, sessionTimeout)
		}
		if lived := time.Since(created); lived < sessionTimeout+3*(sessionTimeout/5) {
			t.Fatalf("the session lived %v, not longer than its timeout plus the gaps between its requests: the timer ran from creation", lived)
		}
	})

	// §3.4 — concurrency unaffected: many independent sessions connect and call at
	// once with no failures (the investigation measured this linear to 300; a
	// realistic 25 here confirms the reap wiring introduced no regression).
	t.Run("concurrency_unaffected", func(t *testing.T) {
		const K = 25
		var wg sync.WaitGroup
		errs := make(chan error, K)
		for i := 0; i < K; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				session, err := pickNoArgToolAndCall(ctx, mcpURL, nil)
				if err != nil {
					errs <- err
					return
				}
				session.Close()
			}()
		}
		wg.Wait()
		close(errs)
		n := 0
		for err := range errs {
			n++
			t.Errorf("concurrent session failed: %v", err)
		}
		if n != 0 {
			t.Fatalf("%d/%d concurrent sessions failed", n, K)
		}
	})

	// §3.2/§3.3 — an abandoned session is reaped: capture a once-valid session id,
	// go idle past the timeout, then confirm BOTH the server's own accounting (a
	// DELETE with that id now 404s — the session-map entry is gone) and that the
	// SDK client's next call fails cleanly rather than hanging.
	t.Run("abandoned_session_reaped", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		session, err := pickNoArgToolAndCall(ctx, mcpURL, nil)
		if err != nil {
			t.Fatalf("connect+call: %v", err)
		}
		sessionID := session.ID()
		if sessionID == "" {
			t.Fatalf("captured empty session id; cannot probe the server's accounting")
		}

		// Abandon: no requests. The server says when it has reaped the session.
		if idle := awaitSessionEnded(t, logPath, sessionID); idle < sessionTimeout {
			t.Fatalf("session %q ended after %v idle, less than the %v timeout", sessionID, idle, sessionTimeout)
		}

		// Server accounting: a DELETE with the once-valid id must now be 404 (unknown
		// session) — the reaper freed the map entry. DELETE skips the Accept/Content-Type
		// gates, so a 404 here is the session-lookup miss, not a header rejection.
		req, err := http.NewRequestWithContext(ctx, http.MethodDelete, mcpURL, nil)
		if err != nil {
			t.Fatalf("build DELETE probe: %v", err)
		}
		req.Header.Set("Mcp-Session-Id", sessionID)
		resp, err := testspan.Client(t, "http").Do(req)
		if err != nil {
			t.Fatalf("DELETE probe: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("reaped session id %q: DELETE probe returned %d, want 404 — the session "+
				"was NOT reaped (its map entry still exists)", sessionID, resp.StatusCode)
		}

		// Caller-visible: the SDK client's next call on the dead session fails cleanly
		// within the bounded context (no hang, no corrupt state).
		callCtx, callCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer callCancel()
		if err := callNoArgTool(callCtx, session); err == nil {
			t.Fatalf("a call on a reaped session unexpectedly succeeded; expected a clean failure")
		}
		session.Close()
	})
}

// awaitSessionEnded waits for the server's "mcp session ended" line for sessionID and returns the
// idle time it reports. The wait is a hang bound: a reap that never happens is the failure.
func awaitSessionEnded(t *testing.T, logPath, sessionID string) time.Duration {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second) // HANG bound, 60s: the line is written within the timeout of the last request
	for {
		data, _ := os.ReadFile(logPath)
		for _, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, "mcp session ended") || !strings.Contains(line, "session="+sessionID) {
				continue
			}
			i := strings.Index(line, "idle=")
			if i < 0 {
				t.Fatalf("the session-ended line carries no idle time: %q", line)
			}
			d, err := time.ParseDuration(strings.Fields(line[i+len("idle="):])[0])
			if err != nil {
				t.Fatalf("the idle time in %q does not parse: %v", line, err)
			}
			return d
		}
		if time.Now().After(deadline) {
			t.Fatalf("session %q was never reported ended: the server did not reap it\nlog: %s", sessionID, logPath)
		}
		time.Sleep(20 * time.Millisecond) // poll the log
	}
}
