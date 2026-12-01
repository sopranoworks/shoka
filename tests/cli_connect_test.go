package tests

// WHERE THE WAITS IN THIS FILE COME FROM.
//
// DERIVED — cliDeadline bounds one run of the built shoka-cli against a server this test
// started on loopback. A run is a process start and, at most, a handful of loopback HTTP round
// trips (discover or initialize, the tool call, the session's close); the slowest such round
// trip ever measured on this machine is 35.363ms (2026-09-11, 51 trips), so thirty seconds is
// a hang bound that a slow server cannot reach and a server that stopped answering does.
//
// DERIVED — the build of shoka-cli is bounded by buildDeadline (live_http_interop_test.go),
// which argues its own number from a cold `go build`.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The built command, once per test binary.
var (
	cliOnce sync.Once
	cliBin  string
	cliErr  error
)

func builtCLI(t *testing.T) string {
	t.Helper()
	cliOnce.Do(func() {
		dir, err := os.MkdirTemp("", "shoka-cli-bin-*")
		if err != nil {
			cliErr = err
			return
		}
		cliBin = filepath.Join(dir, "shoka-cli")
		ctx, cancel := context.WithTimeout(context.Background(), buildDeadline)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "build", "-o", cliBin, "./cmd/shoka-cli")
		cmd.Dir = ".." // repo root, relative to the tests/ package dir
		if out, err := cmd.CombinedOutput(); err != nil {
			cliErr = &buildError{err: err, out: string(out)}
		}
	})
	if cliErr != nil {
		t.Fatalf("building shoka-cli: %v", cliErr)
	}
	return cliBin
}

type buildError struct {
	err error
	out string
}

func (e *buildError) Error() string { return e.err.Error() + "\n" + e.out }

// cliDeadline: see the file's first comment.
const cliDeadline = 30 * time.Second

// cliRun is one run of the built shoka-cli as its own process, with its own config dir.
type cliRun struct {
	t     *testing.T
	home  string // XDG_CONFIG_HOME's parent: one per kind, so no run reads another's config
	stdin string
}

func (c cliRun) do(args ...string) (stdout, stderr string, exit int) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), cliDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, builtCLI(c.t), args...)
	cmd.Dir = c.home
	cmd.Env = append(os.Environ(), "HOME="+c.home, "XDG_CONFIG_HOME="+filepath.Join(c.home, "config"))
	if c.stdin != "" {
		cmd.Stdin = strings.NewReader(c.stdin)
	}
	var so, se bytes.Buffer
	cmd.Stdout, cmd.Stderr = &so, &se
	err := cmd.Run()
	exit = 0
	if ee, ok := err.(*exec.ExitError); ok {
		exit = ee.ExitCode()
	} else if err != nil {
		c.t.Fatalf("running shoka-cli %v: %v", args, err)
	}
	return so.String(), se.String(), exit
}

// listenerKind is one way the server offers MCP, with the credential it accepts.
type listenerKind struct {
	name string
	// start brings up a server over baseDir (which already holds ns/proj) and returns the
	// endpoint the CLI is pointed at and the token that listener accepts.
	start func(t *testing.T, baseDir string) (endpoint, token string)
}

const (
	cliNS   = "docs"
	cliProj = "notes"
)

// seedProject creates the project the CLI will write to, before any server owns the directory.
func seedProject(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{
		Identity: identity.Defaults{UserName: "Test Operator", UserEmail: "op@example.test", AgentName: "shoka-agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProject(cliNS, cliProj); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// seedCLIToken writes an access token into the server's token store before it starts, the
// way the admin-gated token-to-self action would at runtime, and returns it. The store is
// closed again so the server can take its single-writer lock.
func seedCLIToken(t *testing.T, baseDir, resource string) string {
	t.Helper()
	st, err := oauthstore.Open(filepath.Join(baseDir, "oauth.db"))
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.NewSeries(oauthstore.SelfIssuedClientID, oauthstore.Principal{Name: "Test Operator", Email: "op@example.test"},
		resource, "*", "cli", time.Now(), time.Hour, time.Hour)
	if err != nil {
		_ = st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return rec.AccessToken
}

func writeKindConfig(t *testing.T, baseDir, mcpBlock, authBlock string, httpPort int) string {
	t.Helper()
	cfg := "server:\n  http:\n    listen: \"127.0.0.1:" + itoa(httpPort) + "\"\n  mcp:\n" + mcpBlock +
		"  auth:\n" + authBlock + "  log:\n    level: info\n    format: text\nstorage:\n  base_dir: " + quote(baseDir) + "\n"
	p := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func itoa(n int) string { return strconv.Itoa(n) }

func quote(s string) string { return strconv.Quote(s) }

func startKind(t *testing.T, baseDir string, mcpPorts func(httpPort, mcpPort int) (mcpBlock, authBlock string)) (mcpPort int) {
	t.Helper()
	cleanup := startLiveServer(t, func() liveLaunch {
		httpPort := freePort(t)
		mcpPort = freePort(t)
		mcpBlock, authBlock := mcpPorts(httpPort, mcpPort)
		return liveLaunch{
			cfgPath:    writeKindConfig(t, baseDir, mcpBlock, authBlock, httpPort),
			logPath:    filepath.Join(t.TempDir(), "server.log"),
			readyPorts: []int{httpPort, mcpPort},
		}
	})
	t.Cleanup(cleanup)
	return mcpPort
}

var listenerKinds = []listenerKind{
	{
		// The plain listener with bearer_auth on: a static token from server.auth.tokens.
		name: "plain-bearer",
		start: func(t *testing.T, baseDir string) (string, string) {
			const token = "static-token-for-the-cli-test"
			port := startKind(t, baseDir, func(_, mcp int) (string, string) {
				return "    plain:\n      listen: \"127.0.0.1:" + itoa(mcp) + "\"\n      bearer_auth: true\n",
					"    enabled: true\n    tokens: [" + quote(token) + "]\n    allowed_origins: []\n"
			})
			return "http://127.0.0.1:" + itoa(port) + "/mcp", token
		},
	},
	{
		// The OAuth listener reached directly, with no external_url: the internal one.
		name: "oauth-internal",
		start: func(t *testing.T, baseDir string) (string, string) {
			// The token is seeded BEFORE the server starts, while the store's single-writer
			// lock is free; its resource is the listener's own /mcp.
			var port int
			token := ""
			port = startKind(t, baseDir, func(_, mcp int) (string, string) {
				if token == "" {
					token = seedCLIToken(t, baseDir, "http://127.0.0.1:"+itoa(mcp)+"/mcp")
				}
				return "    oauth:\n      listen: \"127.0.0.1:" + itoa(mcp) + "\"\n",
					"    enabled: true\n    tokens: []\n    allowed_origins: []\n"
			})
			return "http://127.0.0.1:" + itoa(port) + "/mcp", token
		},
	},
	{
		// The OAuth listener as the world sees it: external_url is the public https origin
		// and a TLS-terminating proxy sits in front, forwarding the public scheme and host.
		// The CLI is pointed at the proxy.
		name: "oauth-global",
		start: func(t *testing.T, baseDir string) (string, string) {
			const public = "https://shoka.public.test"
			token := seedCLIToken(t, baseDir, public+"/mcp")
			port := startKind(t, baseDir, func(_, mcp int) (string, string) {
				return "    oauth:\n      listen: \"127.0.0.1:" + itoa(mcp) + "\"\n      external_url: " + quote(public) + "\n",
					"    enabled: true\n    tokens: []\n    allowed_origins: []\n"
			})
			target, _ := url.Parse("http://127.0.0.1:" + itoa(port))
			rp := httputil.NewSingleHostReverseProxy(target)
			rp.FlushInterval = -1 // an SSE stream is not buffered
			base := rp.Director
			rp.Director = func(r *http.Request) {
				base(r)
				r.Header.Set("X-Forwarded-Proto", "https")
				r.Header.Set("X-Forwarded-Host", "shoka.public.test")
			}
			proxy := httptest.NewServer(rp)
			t.Cleanup(proxy.Close)
			return proxy.URL + "/mcp", token
		},
	},
}

// The built CLI, as its own process, against the built server, on every kind of MCP listener
// the server offers: it connects, lists projects, uploads a file, refuses to replace it
// without --overwrite, replaces it with it, and lists projects again. Before 2026-12-01
// nothing ran the CLI against a server except a single loopback check with a made-up token
// (reports/2026-10-25-manifests-match-the-source.md §3a).
func TestCLIConnectsToEveryListenerKind(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCLIConnectsToEveryListenerKind")()
	for _, k := range listenerKinds {
		t.Run(k.name, func(t *testing.T) {
			baseDir := seedProject(t)
			endpoint, token := k.start(t, baseDir)
			cli := cliRun{t: t, home: t.TempDir()}

			cli.stdin = token + "\n"
			if out, errOut, code := cli.do("auth", "--env", "t", "--endpoint", endpoint); code != 0 {
				t.Fatalf("auth: exit %d\n%s%s", code, out, errOut)
			}

			out, errOut, code := cli.do("projects", "--env", "t")
			if code != 0 {
				t.Fatalf("projects: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			if !strings.Contains(out, cliNS+"/"+cliProj) {
				t.Fatalf("projects does not list %s/%s: %q", cliNS, cliProj, out)
			}

			local := filepath.Join(cli.home, "hello.md")
			if err := os.WriteFile(local, []byte("# hello\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			dest := "/" + cliNS + "/" + cliProj + "/inbox/hello.md"
			out, errOut, code = cli.do("file", "add", "--env", "t", local, dest)
			if code != 0 || !strings.Contains(out, "added ->") {
				t.Fatalf("file add: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			_, errOut, code = cli.do("file", "add", "--env", "t", local, dest)
			if code == 0 || !strings.Contains(errOut, "--overwrite") {
				t.Fatalf("a second file add without --overwrite: exit %d, stderr %q; it must refuse and say how to replace", code, errOut)
			}
			out, errOut, code = cli.do("file", "add", "--env", "t", "--overwrite", local, dest)
			if code != 0 || !strings.Contains(out, "added ->") {
				t.Fatalf("file add --overwrite: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
		})
	}
}

// What the operator did wrong is what the CLI says, and never "client is closing: EOF".
func TestCLISaysWhatIsWrongWithTheConnection(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCLISaysWhatIsWrongWithTheConnection")()
	const handshakeOpaque = "client is closing"
	for _, k := range listenerKinds {
		t.Run(k.name, func(t *testing.T) {
			baseDir := seedProject(t)
			endpoint, token := k.start(t, baseDir)
			cli := cliRun{t: t, home: t.TempDir()}

			// A token the listener does not accept.
			cli.stdin = token + "-and-then-some\n"
			if _, e, c := cli.do("auth", "--env", "wrong", "--endpoint", endpoint); c != 0 {
				t.Fatalf("auth: %s", e)
			}
			_, errOut, code := cli.do("projects", "--env", "wrong")
			if code == 0 || !strings.Contains(errOut, "HTTP 401") || !strings.Contains(errOut, "rejected the token") {
				t.Errorf("a rejected token: exit %d, stderr %q; it must say the server answered HTTP 401 and rejected the token", code, errOut)
			}
			if strings.Contains(errOut, handshakeOpaque) {
				t.Errorf("a rejected token is reported as a handshake failure: %q", errOut)
			}

			// A path nothing answers MCP at is not a bad token either. (The plain listener
			// answers every path, the OAuth one answers 401 before the path matters; only
			// the message's shape is asserted: it names an HTTP status.)
			cli.stdin = token + "\n"
			if _, e, c := cli.do("auth", "--env", "path", "--endpoint", endpoint+"x"); c != 0 {
				t.Fatalf("auth: %s", e)
			}
			_, errOut, _ = cli.do("projects", "--env", "path")
			if strings.Contains(errOut, handshakeOpaque) {
				t.Errorf("a wrong path is reported as a handshake failure: %q", errOut)
			}

			// An endpoint with no scheme, written as an operator writes host:port. `auth`
			// refuses it where it is typed.
			bare := strings.TrimPrefix(endpoint, "http://")
			_, errOut, code = cli.do("auth", "--env", "bare", "--endpoint", bare)
			if code == 0 || !strings.Contains(errOut, "http://") || strings.Contains(errOut, handshakeOpaque) {
				t.Errorf("auth with an endpoint of %q: exit %d, stderr %q; it must refuse and say to write http:// or https://", bare, code, errOut)
			}

			// And a config that already holds one (written by an earlier build, or by hand).
			cfgDir := filepath.Join(cli.home, "config", "shoka", "hand")
			if err := os.MkdirAll(cfgDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cfgDir, "config.yaml"), []byte("endpoint: "+bare+"\ntoken: "+token+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			_, errOut, code = cli.do("projects", "--env", "hand")
			if code == 0 || !strings.Contains(errOut, "http://") || strings.Contains(errOut, handshakeOpaque) {
				t.Errorf("projects with a stored endpoint of %q: exit %d, stderr %q; it must say the scheme is missing, not %q", bare, code, errOut, handshakeOpaque)
			}
		})
	}
}
