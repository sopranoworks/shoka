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

// Live proof of the two ADDED REQUIREMENTS of the 2026-07-30 enablement directive,
// against the REAL Shoka binary (built by TestMain in live_http_interop_test.go):
//
//  1. NO SERVICE PORT IS BOUND while a declared capability is being probed or
//     retried, and the process exits non-zero WITHOUT ever having served.
//  2. THE WAIT IS NOT SILENT — the startup output names what is being verified,
//     that ports are not open, and reports each retry attempt with its budget.
//
// These are proven, not asserted: the test polls both configured ports
// continuously for the whole probe window and fails if either ever accepts.

import (
	"context"
	"fmt"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// writeFailFastConfig writes a config whose embedding is DECLARED enabled against an embedding
// endpoint that cannot answer, with a short retry budget so the bounded wait completes inside a
// test. (The embedding role is the one declared capability with a backend: ask_the_librarian is
// semantic search and probes nothing of its own. `declared` is whether the librarian block says
// `enabled: true`; the embedding role is declared by its own `enabled`.)
func writeFailFastConfig(t *testing.T, baseDir string, httpPort, mcpPort int, declared bool, probeTimeout string) string {
	t.Helper()
	enabled := "false"
	if declared {
		enabled = "true"
	}
	// 127.0.0.1:1 refuses connections immediately ⇒ classified "unreachable".
	cfg := fmt.Sprintf(`server:
  http:
    listen: "127.0.0.1:%d"
  mcp:
    plain:
      listen: "127.0.0.1:%d"
  auth:
    enabled: false
  log:
    level: "info"
    format: "text"
storage:
  base_dir: %q
librarian:
  enabled: %s
  provider: "openai"
  startup_probe_timeout: %q
  embedding:
    enabled: true
    embedding_model: "embed-failfast-test"
    embedding_base_url: "http://127.0.0.1:1/v1"
`, httpPort, mcpPort, baseDir, enabled, probeTimeout)
	path := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatalf("writeFailFastConfig: %v", err)
	}
	return path
}

// watchPorts polls the server process's OWN listening sockets until stop is closed, recording
// whether it EVER held one and which port. This is the actual proof for requirement 1: a
// single post-hoc check could miss a socket that was briefly open.
//
// It asks the kernel which sockets the process under test owns (listeningPorts) instead of
// dialling ports the test chose. The server is configured to listen on ":0", so the test
// picks no port at all and no stranger can hold one of its ports: until 2026-12-03 the pins
// dialled two numbers freePort had learnt by binding and closing, a stranger that took one
// in the gap made the pin skip ("the no-bind proof cannot be made on this run"), and a
// skipped pin proves nothing. Ownership, not timing, decides whose socket it is.
func watchPorts(pid int, stop <-chan struct{}, everBound *atomic.Bool, boundPort *atomic.Int64) {
	for {
		select {
		case <-stop:
			return
		default:
		}
		if ports := listeningPorts(pid); len(ports) > 0 {
			boundPort.Store(int64(ports[0]))
			everBound.Store(true)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// listeningPorts returns the TCP ports (v4 and v6) that process pid holds in LISTEN state, read
// from /proc: the socket inodes in /proc/<pid>/fd matched against /proc/net/tcp{,6}.
func listeningPorts(pid int) []int {
	inodes := map[string]bool{}
	fds, err := os.ReadDir(fmt.Sprintf("/proc/%d/fd", pid))
	if err != nil {
		return nil
	}
	for _, fd := range fds {
		link, err := os.Readlink(fmt.Sprintf("/proc/%d/fd/%s", pid, fd.Name()))
		if err == nil && strings.HasPrefix(link, "socket:[") {
			inodes[strings.TrimSuffix(strings.TrimPrefix(link, "socket:["), "]")] = true
		}
	}
	var ports []int
	for _, table := range []string{"/proc/net/tcp", "/proc/net/tcp6"} {
		data, err := os.ReadFile(table)
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(data), "\n")[1:] {
			f := strings.Fields(line)
			if len(f) < 10 || f[3] != "0A" || !inodes[f[9]] { // 0A is TCP_LISTEN
				continue
			}
			if i := strings.LastIndex(f[1], ":"); i >= 0 {
				if port, err := strconv.ParseInt(f[1][i+1:], 16, 32); err == nil {
					ports = append(ports, int(port))
				}
			}
		}
	}
	return ports
}

// TestStartup_DeclaredUnreachable_NeverBindsAndExitsNonZero is the core proof, for the embedding role.
func TestStartup_DeclaredUnreachable_NeverBindsAndExitsNonZero(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStartup_DeclaredUnreachable_NeverBindsAndExitsNonZero")()
	baseDir := t.TempDir()
	cfgPath := writeFailFastConfig(t, baseDir, 0, 0, true, "6s")

	// BOUNDED. This test's whole subject is that the server EXITS, and until now it waited
	// for that exit with a bare cmd.Wait(): a server that instead hung was caught half an
	// hour later by `go test -timeout`, as a timeout of the package rather than as this
	// test's own failure. DERIVED: the retry budget written into the config on the line
	// above is 6s, so the longest this start may legitimately take is that budget plus the
	// process's own start; four times the budget is 24s, and that is the bound.
	ctx, cancel := context.WithTimeout(context.Background(), 4*6*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, builtServerBin, "-config", cfgPath)
	// A present (dummy) key forces the probe past the no-key shortcut so this test
	// exercises the UNREACHABLE path — the one kind that is retried. The missing-key
	// case is auth_failed and aborts immediately; that is covered separately.
	cmd.Env = append(os.Environ(), "OPENAI_API_KEY=failfast-test-key")
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Watch both service ports for the entire probe/retry window.
	var everBound atomic.Bool
	var boundPort atomic.Int64
	stop := make(chan struct{})
	go watchPorts(cmd.Process.Pid, stop, &everBound, &boundPort)

	waitErr := cmd.Wait()
	close(stop)
	elapsed := time.Since(start)

	// (1) Non-zero exit.
	if waitErr == nil {
		t.Fatalf("a declared-but-unusable capability must abort startup; the server exited 0.\noutput:\n%s", out.String())
	}
	exitErr, ok := waitErr.(*exec.ExitError)
	if !ok || exitErr.ExitCode() == 0 {
		t.Fatalf("want a non-zero exit, got %v\noutput:\n%s", waitErr, out.String())
	}

	// (2) THE PROOF: the server never held a listening socket.
	if everBound.Load() {
		t.Fatalf("the server held a listening socket during the probe window — "+
			"a half-started server that later aborts is exactly what must not happen (port %d).\noutput:\n%s", boundPort.Load(), out.String())
	}

	// (3) The bounded retry actually waited (it did not abort instantly).
	if elapsed < 5*time.Second {
		t.Fatalf("an unreachable backend must be RETRIED for the budget before aborting; exited after %s", elapsed)
	}

	// (4) Requirement 2: the wait was not silent, and the abort names the cause.
	o := out.String()
	for _, want := range []string{
		"verifying declared capabilities before opening any port",
		"ports_open=false",
		"retrying (no ports are open)",
		"attempt=",
		"remaining_budget=",
		"fatal:",
		"embedding declared enabled but not usable",
		"unreachable",
		"embed-failfast-test",
		"http://127.0.0.1:1/v1",
	} {
		if !strings.Contains(o, want) {
			t.Fatalf("startup output missing %q.\noutput:\n%s", want, o)
		}
	}
	t.Logf("=== VERBATIM failed-start output (exit %d after %s) ===\n%s",
		exitErr.ExitCode(), elapsed.Round(time.Millisecond), o)
}

// TestStartup_DeclaredAuthFailed_AbortsImmediately is the other half of the abort
// table, live: a permanent kind (here a missing API key ⇒ auth_failed) must fail
// the start at once rather than burning the retry budget, and still bind nothing.
func TestStartup_DeclaredAuthFailed_AbortsImmediately(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStartup_DeclaredAuthFailed_AbortsImmediately")()
	baseDir := t.TempDir()
	// A long budget: if the permanent kind were (wrongly) retried, this would take
	// 60s instead of returning at once — so the elapsed check below is meaningful.
	cfgPath := writeFailFastConfig(t, baseDir, 0, 0, true, "60s")
	// A missing key is auth_failed for HOSTED openai only: at an operator's base_url the key is
	// optional (2026-10-22), so the same config with the address would be "unreachable" and would
	// burn the budget this test shows a permanent kind does not. No address, no request is made.
	cfgBytes, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	hosted := regexp.MustCompile(`(?m)^    embedding_base_url: .*\n`).ReplaceAllString(string(cfgBytes), "")
	if hosted == string(cfgBytes) {
		t.Fatalf("the failfast config no longer names a base_url to remove:\n%s", cfgBytes)
	}
	if err := os.WriteFile(cfgPath, []byte(hosted), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}

	// BOUNDED, and deliberately LOOSER than the assertion below. DERIVED: the config's retry
	// budget is 60s, and the whole point of this test is that a permanent kind must NOT burn
	// it — so the bound must sit above 60s or it would kill the very run that demonstrates
	// the failure, and the `elapsed > 20*time.Second` check further down would never get to
	// fail. Four times the budget is 4 minutes. The context bounds a hang; the assertion
	// bounds the behaviour, and they are not the same instrument.
	ctx, cancel := context.WithTimeout(context.Background(), 4*60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, builtServerBin, "-config", cfgPath)
	// Explicitly EMPTY the key so the classification is auth_failed.
	cmd.Env = append(os.Environ(), "OPENAI_API_KEY=")
	var out strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &out
	start := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	var everBound atomic.Bool
	var boundPort atomic.Int64
	stop := make(chan struct{})
	go watchPorts(cmd.Process.Pid, stop, &everBound, &boundPort)
	waitErr := cmd.Wait()
	close(stop)
	elapsed := time.Since(start)

	if waitErr == nil {
		t.Fatalf("auth_failed must abort startup.\noutput:\n%s", out.String())
	}
	if everBound.Load() {
		t.Fatalf("no port may bind before the probe passes (port %d).\noutput:\n%s", boundPort.Load(), out.String())
	}
	if elapsed > 20*time.Second {
		t.Fatalf("a permanent kind must NOT be retried; took %s of a 60s budget", elapsed)
	}
	o := out.String()
	for _, want := range []string{"fatal:", "embedding declared enabled but not usable", "auth_failed", "OPENAI_API_KEY"} {
		if !strings.Contains(o, want) {
			t.Fatalf("abort output missing %q.\noutput:\n%s", want, o)
		}
	}
	t.Logf("=== VERBATIM immediate-abort output (after %s of a 60s budget) ===\n%s",
		elapsed.Round(time.Millisecond), o)
}

// TestStartup_UndeclaredLibrarian_StartsAnywayWithDeprecationWarn is the migration
// guarantee: an existing config (no `librarian.enabled`) still starts even with an
// unreachable backend, warns actionably, and does NOT fail-fast or delay serving.
func TestStartup_UndeclaredLibrarian_StartsAnywayWithDeprecationWarn(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestStartup_UndeclaredLibrarian_StartsAnywayWithDeprecationWarn")()
	baseDir := t.TempDir()
	var httpPort, mcpPort int
	var logPath string
	cleanup := startLiveServer(t, func() liveLaunch {
		httpPort, mcpPort = anyPort, anyPort
		// Same unreachable backend, but the `enabled:` line omitted entirely.
		cfg := fmt.Sprintf(`server:
  http:
    listen: "127.0.0.1:%d"
  mcp:
    plain:
      listen: "127.0.0.1:%d"
  auth:
    enabled: false
  log:
    level: "info"
    format: "text"
storage:
  base_dir: %q
librarian:
  provider: "openai"
  model: "gpt-legacy-test"
  base_url: "http://127.0.0.1:1/v1"
`, listenPort(httpPort), listenPort(mcpPort), baseDir)
		cfgPath := filepath.Join(t.TempDir(), "shoka.yaml")
		if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
			t.Fatalf("write config: %v", err)
		}
		logPath = filepath.Join(t.TempDir(), "server.log")
		return liveLaunch{cfgPath: cfgPath, logPath: logPath, binds: []liveBind{{"Web", &httpPort}, {"MCP-plain", &mcpPort}}}
	})
	defer cleanup()

	// It served: startLiveServer only returns once every port accepts.
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	log := string(data)
	for _, want := range []string{
		"`librarian.enabled` is not set",
		"DEPRECATED",
		"A future release will refuse to start without it",
	} {
		if !strings.Contains(log, want) {
			t.Fatalf("the migration WARN must be present and actionable, missing %q.\nlog:\n%s", want, log)
		}
	}
	if strings.Contains(log, "verifying declared capabilities") {
		t.Fatalf("an inferred librarian must NOT be probed synchronously (it must not delay startup).\nlog:\n%s", log)
	}
	t.Logf("=== VERBATIM migration WARN ===\n%s", firstMatchingLine(log, "librarian.enabled"))
}

func firstMatchingLine(s, needle string) string {
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

// listeningPorts is what the no-bind pins stand on, so it is pinned: it sees the sockets the
// process asked about holds, and only those. A stranger's listener on a port - here this
// test process's, asked about from another pid - is not the child's, which is what makes a
// foreign listener unable to fail or skip a no-bind pin.
func TestListeningPorts_AreTheProcessesOwnAndNoOnesElse(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestListeningPorts_AreTheProcessesOwnAndNoOnesElse")()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	port := l.Addr().(*net.TCPAddr).Port

	found := false
	for _, p := range listeningPorts(os.Getpid()) {
		found = found || p == port
	}
	if !found {
		t.Fatalf("this process listens on %d and listeningPorts(own pid) = %v", port, listeningPorts(os.Getpid()))
	}

	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = child.Process.Kill(); _ = child.Wait() }()
	if got := listeningPorts(child.Process.Pid); len(got) != 0 {
		t.Fatalf("a child that listens on nothing was reported to listen on %v (a stranger's %d)", got, port)
	}
}
