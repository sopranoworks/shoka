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

// Live, wire-level interoperability tests for Shoka's MCP transport.
//
// These tests run the REAL Shoka binary as a separate process bound to an
// ephemeral TCP port, then drive it with the SDK's own MCP client over the
// Streamable HTTP transport — exactly the protocol path a third-party client
// (e.g. Claude Code, via `claude mcp add --transport http`) follows. They
// deliberately encode NO prior knowledge of Shoka's tool catalog: tools are
// discovered via tools/list and a no-argument tool is selected at runtime.
// Assertions are limited to "the protocol round-trip worked" (IsError==false,
// content non-empty), never specific field names or values.
//
// See meta/directives/2026-05-29-shoka-http-transport.md §2.

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sopranoworks/shoka/internal/config"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// mcpPath is the documented Streamable HTTP endpoint path (see
// docs/contracts/mcp-v1.md § Transport). The SDK handler is path-agnostic on the
// dedicated MCP listener, but every test drives this canonical path.
const mcpPath = "/mcp"

// builtServerBin is the path to the Shoka binary built once for all live tests.
var builtServerBin string

// buildDeadline bounds the `go build` below. It is a HANG bound and not a performance
// budget: a build that is merely slow still finishes inside it.
//
// DERIVED. `go build -o … ./cmd/shoka` was measured on this machine on 2026-09-11 at 1.37 s
// with a warm build cache and 16.38 s against an empty GOCACHE. The cold figure is the one a
// bound has to survive, and four times it is 65.5 s — the same factor tools/shoka-test's
// -deadline-factor argues, that four times what a thing took is not slow but stuck. The
// constant is the next whole minute above that, because a bound written in seconds invites
// being nudged by one.
const buildDeadline = 2 * time.Minute

func TestMain(m *testing.M) {
	// Build the real binary once; every live test execs this same artifact so we
	// exercise the actual startup, config loading, and listener wiring.
	dir, err := os.MkdirTemp("", "shoka-live-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "live interop: mkdtemp: %v\n", err)
		os.Exit(1)
	}
	bin := filepath.Join(dir, "shoka-server")
	// BOUNDED. Before this, a `go build` that never returned hung TestMain, and the only
	// thing that would have ended the run was `go test -timeout` — thirty minutes later,
	// with no test having started. buildDeadline says where its number came from.
	buildCtx, cancelBuild := context.WithTimeout(context.Background(), buildDeadline)
	defer cancelBuild()
	build := exec.CommandContext(buildCtx, "go", "build", "-o", bin, "./cmd/shoka")
	build.Dir = ".." // repo root, relative to the tests/ package dir
	if out, err := build.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "live interop: build failed: %v\n%s\n", err, out)
		os.RemoveAll(dir)
		os.Exit(1)
	}
	builtServerBin = bin

	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// anyPort, handed to a config writer in place of a port number, means "listen on :0 and leave
// the port to the process". The test then learns the port from what the server reports (see
// startLiveServer), so no number is chosen by the test and handed to a process that binds it
// later: the process that binds the port is the one that reports it, and there is no gap.
const anyPort = -1

// listenPort is the port number to write into a config that is built by hand: 0 (the kernel's
// choice) for anyPort, the number itself otherwise.
func listenPort(p int) int {
	if p == anyPort {
		return 0
	}
	return p
}

// listenFor returns the listen address and the external_url line (with its indentation and
// trailing newline) a config writer puts in for port. For anyPort the address is ":0" on the
// loopback and there is no external_url: the server composes it from the port it bound.
func listenFor(port int, indent string) (listen, externalURL string) {
	if port == anyPort {
		return "127.0.0.1:0", ""
	}
	return fmt.Sprintf("127.0.0.1:%d", port), fmt.Sprintf("%sexternal_url: \"http://127.0.0.1:%d\"\n", indent, port)
}

// mcpEndpoint builds the canonical Streamable HTTP endpoint URL for a port.
func mcpEndpoint(port int) string {
	return fmt.Sprintf("http://127.0.0.1:%d%s", port, mcpPath)
}

// writeLiveConfig writes a minimal but complete Shoka config and returns its path.
// authEnabled drives BOTH the plain MCP port's static-bearer enforcement
// (server.mcp.plain.bearer_auth, the B-50 per-port auth source) and the Web/non-MCP
// token policy (server.auth.enabled), so a single flag keeps the long-standing
// "auth on → MCP requires the token" intent of the live suite after the two-transport
// split. The single plain transport carries the documented /mcp endpoint.
func writeLiveConfig(t *testing.T, baseDir string, httpPort, mcpPort int, level string, authEnabled bool, token string) string {
	t.Helper()
	tokensYAML := "[]"
	if authEnabled && token != "" {
		tokensYAML = fmt.Sprintf("[%q]", token)
	}
	httpListen, httpExt := listenFor(httpPort, "    ")
	mcpListen, mcpExt := listenFor(mcpPort, "      ")
	cfg := fmt.Sprintf(`server:
  http:
    listen: %q
%s  mcp:
    plain:
      listen: %q
%s      bearer_auth: %t
  auth:
    enabled: %t
    tokens: %s
    allowed_origins: []
  log:
    level: %q
    format: "text"
storage:
  base_dir: %q
`, httpListen, httpExt, mcpListen, mcpExt, authEnabled, authEnabled, tokensYAML, level, baseDir)

	path := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("writeLiveConfig: %v", err)
	}
	return path
}

// liveReadyTimeout bounds how long the harness waits for a launched server to report its
// ports. It caps a genuine hang: readiness is decided by the real post-condition (the server
// has bound and reported every listener, and each accepts), and a process that dies is
// surfaced immediately, so this is not a tuned timing knob.
const liveReadyTimeout = 60 * time.Second

// liveProc is a launched Shoka server process whose cmd.Wait is owned by a single
// background goroutine. That single owner lets readiness polling observe liveness
// (alive) without racing the reaper that stop() depends on.
type liveProc struct {
	cmd     *exec.Cmd
	logFile *os.File
	logPath string
	waited  chan struct{} // closed when the background cmd.Wait() returns
	// portsFile is where the server reports the ports it bound (SHOKA_E2E_PORTS_FILE).
	portsFile string
}

// launchProc starts the built binary with cfgPath, tees stdout+stderr to logPath,
// and starts the sole cmd.Wait() reaper. It does NOT wait for readiness.
func launchProc(t *testing.T, cfgPath, logPath string) *liveProc {
	t.Helper()
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("launchProc: create log: %v", err)
	}
	// NO CONTEXT, and the reason is that this one is ALREADY bounded: stop() below signals
	// the process and gives it liveStopGrace before it kills it, and every caller runs
	// stop() through the cleanup startLiveServer returns. liveStopGrace is DERIVED from
	// the server's own shutdown grace (4x it, config.DefaultShutdownGrace) rather than a
	// second, independent five seconds — the two ceilings meeting at the same number (open
	// item FH) was the defect a prior commit (30ddf9b3) fixed, so this comment no longer
	// names an open question.
	cmd := exec.Command(builtServerBin, "-config", cfgPath)
	portsFile := logPath + ".ports.json"
	cmd.Env = append(os.Environ(), "SHOKA_E2E_PORTS_FILE="+portsFile)
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		logFile.Close()
		t.Fatalf("launchProc: start: %v", err)
	}
	p := &liveProc{cmd: cmd, logFile: logFile, logPath: logPath, waited: make(chan struct{}), portsFile: portsFile}
	go func() { _ = cmd.Wait(); close(p.waited) }()
	return p
}

// alive reports whether the process has not yet exited.
func (p *liveProc) alive() bool {
	select {
	case <-p.waited:
		return false
	default:
		return true
	}
}

// liveStopGrace is how long stop() waits for the signalled server to be gone before it
// kills it.
//
// DERIVED from the server's own bound, and single-sourced from it. A Shoka listener
// promises to stop within `server.shutdown_grace`, which these configs do not set, so it
// is config.DefaultShutdownGrace — whose own derivation is written where the constant is.
// The harness must never be the one that decides when the server has had enough: it kills
// only once the server has FAILED its own promise, so the factor is four, the same factor
// this tree uses elsewhere for "not slow but stuck", and it leaves the exit itself (the
// errgroup unwinding and the process returning from main) inside the margin rather than
// racing it.
//
// The number this replaces was five seconds against the server's five seconds, and the
// equality was the defect: the two were not a promise and a check on it but the same
// number written twice, so a server legitimately spending its whole budget would have been
// killed mid-shutdown by the harness that was supposed to be waiting for it.
const liveStopGrace = 4 * config.DefaultShutdownGrace

// stop signals the server to exit, waits for the reaper up to a grace period, then
// force-kills if needed, and closes the log file. Safe to call exactly once.
func (p *liveProc) stop() {
	_ = p.cmd.Process.Signal(os.Interrupt)
	select {
	case <-p.waited:
	case <-time.After(liveStopGrace):
		_ = p.cmd.Process.Kill()
		<-p.waited
	}
	p.logFile.Close()
}

// allAccept reports whether every loopback port accepts a connection right now.
func allAccept(ports []int) bool {
	for _, port := range ports {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err != nil {
			return false
		}
		conn.Close()
	}
	return true
}

// liveBind names a listener the server opens ("Web", "MCP-plain", "MCP-oauth") and the variable
// that receives the port the server bound for it.
type liveBind struct {
	name string
	port *int
}

// liveLaunch is one launch's specification: the config to run, where its log goes, and the
// listeners whose bound ports are read back from the server.
type liveLaunch struct {
	cfgPath string
	logPath string
	binds   []liveBind
}

// awaitBound waits until the server has reported every listener in binds, stores each bound
// port through its pointer, and then confirms each accepts a connection. It returns early with
// died=true if the process exits first. Both results false with ok=false means the bound
// elapsed with the process alive: a genuine hang.
func awaitBound(p *liveProc, binds []liveBind) (ok, died bool) {
	deadline := time.Now().Add(liveReadyTimeout)
	for time.Now().Before(deadline) {
		var content struct {
			Ports map[string]int `json:"ports"`
		}
		if data, err := os.ReadFile(p.portsFile); err == nil && json.Unmarshal(data, &content) == nil {
			all := true
			for _, b := range binds {
				if _, has := content.Ports[b.name]; !has {
					all = false
				}
			}
			if all {
				var ports []int
				for _, b := range binds {
					*b.port = content.Ports[b.name]
					ports = append(ports, *b.port)
				}
				if allAccept(ports) {
					return true, false
				}
			}
		}
		if !p.alive() {
			return false, true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false, false
}

// startProc launches the built binary and returns once every listener in binds has been
// reported bound by the server itself and accepts a connection. There is no retry: a server that
// exits or hangs fails the test with its log.
func startProc(t *testing.T, cfgPath, logPath string, binds ...liveBind) *liveProc {
	t.Helper()
	p := launchProc(t, cfgPath, logPath)
	ok, died := awaitBound(p, binds)
	if ok {
		return p
	}
	p.stop()
	if died {
		t.Fatalf("startProc: the server exited during startup; see %s", logPath)
	}
	t.Fatalf("startProc: no bound ports reported within %s while the server stayed alive; see %s", liveReadyTimeout, logPath)
	return nil
}

// startLiveServer launches the built binary, waits until it is serving, and returns a cleanup
// func that terminates it. build is invoked once, writes the config (with anyPort for every
// listener) and returns the launch spec; the harness fills the ports in through the spec's
// pointers from what the server reports.
func startLiveServer(t *testing.T, build func() liveLaunch) func() {
	t.Helper()
	launchStart := time.Now()
	spec := build()
	p := startProc(t, spec.cfgPath, spec.logPath, spec.binds...)
	testspan.Record(t, testspan.Launch, "live server start", time.Since(launchStart), "")
	return func() {
		done := testspan.Open(t, testspan.Teardown, "live server stop")
		p.stop()
		done()
	}
}

// serverStartedListener reports whether the launched server's captured startup
// log shows it began serving the named transport. runServer logs
// `msg="starting server" name=<name> addr=…` exactly once per listener it opens
// (MCP-plain / MCP-oauth / Web), and never for a transport whose listen address
// is absent from the config.
//
// This is the RACE-FREE replacement for asserting a NEGATIVE via portBound on a
// port the test does not own. A "must NOT bind" check that picks a free port,
// releases it, and probes that nothing is listening is unsound under the
// whole-module `go test -race -count=30 ./...` gate: between freePort releasing
// the port and the probe, another package's harness can grab and hold that exact
// ephemeral port, flipping the probe true. (c6d0e97 hardened only the must-BIND
// direction — relaunching when OUR server loses a chosen port — and deliberately
// left waitMCPPort as the bare must/must-not probe; the must-not direction is the
// residual race this closes.) The server's own log is authoritative about which
// listeners it opened and owns no contended port, so the signal is deterministic.
//
// Ordering is safe: each listener's line is logged in runServer's goroutine
// immediately before its ListenAndServe, and slog writes straight to the log
// file (no userspace buffering), so by the time startLiveServer has returned
// (every configured port accepts) every opened listener's line is on disk, and
// an un-opened listener's line is permanently absent.
func serverStartedListener(t *testing.T, logPath, name string) bool {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("serverStartedListener: read log %s: %v", logPath, err)
	}
	return strings.Contains(string(data), `msg="starting server" name=`+name+" ")
}

// awaitServerStartedListener polls the captured startup log until the named
// listener's "starting server" line appears, or the timeout elapses. That line is
// logged from a goroutine AFTER the listener's port is already bound (see
// bindListener/serveListener in cmd/shoka/main.go: net.Listen binds, then a
// goroutine logs and serves), so a POSITIVE check that runs right after an
// awaitReady port-dial can read the log before the line is flushed — a one-shot
// serverStartedListener then flakes "must be started". Polling closes that window
// deterministically. The NEGATIVE direction keeps the one-shot read: an
// unconfigured listener's line is never written, so its absence cannot race.
func awaitServerStartedListener(t *testing.T, logPath, name string, timeout time.Duration) bool {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if serverStartedListener(t, logPath, name) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// waitMCPPort polls a loopback TCP port until it accepts a connection or the
// timeout elapses. It is a bare port-presence probe used by the two-transport tests
// to assert that a configured port DOES bind (portBound) — a POSITIVE check on a
// port THIS test owns (the server holds it for the test's lifetime), so it is
// race-free. The NEGATIVE "must not bind" direction is NOT done this way — see
// serverStartedListener — because a port the test does not own can be transiently
// bound by another package under the whole-module gate. It is deliberately NOT the
// server-readiness path — that is awaitReady, which also watches the child process
// so a crashed start is detected immediately instead of waited out.
func waitMCPPort(mcpPort int, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	addr := fmt.Sprintf("127.0.0.1:%d", mcpPort)
	for time.Now().Before(deadline) {
		conn, err := net.DialTimeout("tcp", addr, 200*time.Millisecond)
		if err == nil {
			conn.Close()
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// hasNoRequiredArgs reports whether a tool's input schema declares no required
// fields, i.e. the tool is callable with empty arguments. InputSchema is decoded
// JSON (SDK v1.6.0 types it as `any`), so we inspect the raw object rather than a
// typed schema. A missing/non-object schema or absent "required" array means
// "no required args".
func hasNoRequiredArgs(schema any) bool {
	m, ok := schema.(map[string]any)
	if !ok {
		return true
	}
	req, ok := m["required"]
	if !ok {
		return true
	}
	arr, ok := req.([]any)
	if !ok {
		return true
	}
	return len(arr) == 0
}

// runLifecycle performs one full MCP lifecycle over the wire: connect (which
// performs the initialize handshake), discover tools, pick a no-argument tool,
// and call it. It asserts only that the round-trip succeeded.
func runLifecycle(t *testing.T, mcpURL string, httpClient *http.Client, phase string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	transport := &mcp.StreamableClientTransport{Endpoint: mcpURL, HTTPClient: httpClient}
	client := mcp.NewClient(&mcp.Implementation{Name: "interop-test", Version: "0.0.1"}, nil)

	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatalf("[%s] Connect (initialize handshake) failed: %v", phase, err)
	}
	defer session.Close()

	lt, err := session.ListTools(ctx, &mcp.ListToolsParams{})
	if err != nil {
		t.Fatalf("[%s] ListTools failed: %v", phase, err)
	}
	if len(lt.Tools) == 0 {
		t.Fatalf("[%s] ListTools returned no tools", phase)
	}

	// B-31 phase 3 registration guard: the real server must advertise the History
	// tools get_history and its diff sibling get_diff, so agents can list and diff
	// versions over MCP. Asserted on the existing ListTools result (no extra
	// round-trip).
	advertised := make(map[string]bool, len(lt.Tools))
	for _, tool := range lt.Tools {
		advertised[tool.Name] = true
	}
	for _, must := range []string{"get_history", "get_diff"} {
		if !advertised[must] {
			t.Fatalf("[%s] advertised tool set is missing %q (have %d tools)", phase, must, len(lt.Tools))
		}
	}

	// Select the first tool callable with empty arguments (no required fields).
	var picked string
	for _, tool := range lt.Tools {
		if hasNoRequiredArgs(tool.InputSchema) {
			picked = tool.Name
			break
		}
	}
	if picked == "" {
		t.Fatalf("[%s] no no-argument tool available among %d tools; "+
			"wire smoke test needs at least one (this is itself a finding)", phase, len(lt.Tools))
	}

	res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: picked})
	if err != nil {
		t.Fatalf("[%s] CallTool(%q) failed: %v", phase, picked, err)
	}
	if res.IsError {
		t.Fatalf("[%s] CallTool(%q) returned IsError=true", phase, picked)
	}
	if len(res.Content) == 0 {
		t.Fatalf("[%s] CallTool(%q) returned empty content", phase, picked)
	}
}

func TestLiveHTTPInterop_NoAuth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLiveHTTPInterop_NoAuth")()
	for _, level := range []string{"info", "debug"} {
		level := level
		t.Run(level, func(t *testing.T) {
			baseDir := t.TempDir()
			var mcpPort int
			cleanup := startLiveServer(t, func() liveLaunch {
				httpPort := anyPort
				mcpPort = anyPort
				cfgPath := writeLiveConfig(t, baseDir, httpPort, mcpPort, level, false, "")
				logPath := filepath.Join(t.TempDir(), "server.log")
				return liveLaunch{cfgPath: cfgPath, logPath: logPath, binds: []liveBind{{"Web", &httpPort}, {"MCP-plain", &mcpPort}}}
			})
			defer cleanup()

			mcpURL := mcpEndpoint(mcpPort)

			// First lifecycle.
			runLifecycle(t, mcpURL, nil, "first")
			// Reconnect against the same process and repeat (fresh session id).
			runLifecycle(t, mcpURL, nil, "reconnect")
		})
	}
}

func TestLiveHTTPInterop_Auth(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestLiveHTTPInterop_Auth")()
	const token = "live-interop-secret-token"
	baseDir := t.TempDir()
	var mcpPort int
	cleanup := startLiveServer(t, func() liveLaunch {
		httpPort := anyPort
		mcpPort = anyPort
		cfgPath := writeLiveConfig(t, baseDir, httpPort, mcpPort, "debug", true, token)
		logPath := filepath.Join(t.TempDir(), "server.log")
		return liveLaunch{cfgPath: cfgPath, logPath: logPath, binds: []liveBind{{"Web", &httpPort}, {"MCP-plain", &mcpPort}}}
	})
	defer cleanup()

	mcpURL := mcpEndpoint(mcpPort)
	// Reuse bearerRT (defined in logging_secret_test.go) to carry the token, since
	// StreamableClientTransport exposes no header field — only a custom http.Client.
	httpClient := &http.Client{Transport: testspan.Transport(t, "mcp", bearerRT{base: http.DefaultTransport, token: token})}

	runLifecycle(t, mcpURL, httpClient, "auth-first")
	runLifecycle(t, mcpURL, httpClient, "auth-reconnect")
}
