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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/storage"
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
	// oauth is true for the listeners whose tokens are minted by the server's own form action.
	oauth bool
	// start brings up a server over baseDir (which already holds the seeded projects) and returns
	// the endpoint the CLI is pointed at and how to obtain a token that listener accepts.
	start func(t *testing.T, baseDir string) (endpoint string, mint mintFunc)
}

// mintFunc obtains a token for a scope: for the OAuth listeners the way the Web UI's form does
// (the admin-gated OAUTH_ISSUE_SELF action over /ws/ui); denied is the server's refusal, if any.
type mintFunc func(t *testing.T, scope string) (token, denied string)

const (
	cliNS    = "docs"
	cliProj  = "notes"
	otherNS  = "other"
	otherPrj = "vault"
)

// seedProject creates the projects the CLI will work in, before any server owns the directory.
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
	if err := s.CreateProject(otherNS, otherPrj); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

// mintThroughTheForm is what the Settings page's "Generate token" does: one OAUTH_ISSUE_SELF
// message on /ws/ui. There is no other way an OAuth token reaches these tests; a token written
// into the store by the test would be a token the form could not have produced.
func mintThroughTheForm(t *testing.T, httpPort int, scope string) (token, denied string) {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(fmt.Sprintf("ws://127.0.0.1:%d/ws/ui", httpPort), nil)
	if err != nil {
		t.Fatalf("dial /ws/ui: %v", err)
	}
	defer conn.Close()
	msg, _ := json.Marshal(map[string]any{"type": "OAUTH_ISSUE_SELF", "payload": map[string]any{"validity_seconds": 3600, "scope": scope}})
	if err := conn.WriteMessage(websocket.TextMessage, msg); err != nil {
		t.Fatal(err)
	}
	// DERIVED: the same hang bound as every other round trip in this file (see the top).
	_ = conn.SetReadDeadline(time.Now().Add(cliDeadline))
	for {
		_, raw, err := conn.ReadMessage()
		if err != nil {
			t.Fatalf("reading the reply to OAUTH_ISSUE_SELF for %q: %v", scope, err)
		}
		var f struct {
			Type    string `json:"type"`
			Payload struct {
				AccessToken string `json:"access_token"`
				Message     string `json:"message"`
			} `json:"payload"`
		}
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		switch f.Type {
		case "OAUTH_ISSUE_SELF":
			return f.Payload.AccessToken, ""
		case "OAUTH_DENIED":
			return "", f.Payload.Message
		case "ERROR":
			return "", f.Payload.Message
		}
	}
}

func writeKindConfig(t *testing.T, baseDir, mcpBlock, authBlock string, httpPort int) string {
	t.Helper()
	httpListen, _ := listenFor(httpPort, "")
	cfg := "server:\n  http:\n    listen: " + quote(httpListen) + "\n  mcp:\n" + mcpBlock +
		"  auth:\n" + authBlock + "  log:\n    level: info\n    format: text\nstorage:\n  base_dir: " + quote(baseDir) + "\n"
	p := filepath.Join(t.TempDir(), "shoka.yaml")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func itoa(n int) string { return strconv.Itoa(n) }

func quote(s string) string { return strconv.Quote(s) }

func startKind(t *testing.T, baseDir string, mcpName string, mcpPorts func(httpPort, mcpPort int) (mcpBlock, authBlock string)) (httpPort, mcpPort int) {
	t.Helper()
	cleanup := startLiveServer(t, func() liveLaunch {
		httpPort = anyPort
		mcpPort = anyPort
		mcpBlock, authBlock := mcpPorts(httpPort, mcpPort)
		return liveLaunch{
			cfgPath: writeKindConfig(t, baseDir, mcpBlock, authBlock, httpPort),
			logPath: filepath.Join(t.TempDir(), "server.log"),
			binds:   []liveBind{{"Web", &httpPort}, {mcpName, &mcpPort}},
		}
	})
	t.Cleanup(cleanup)
	return httpPort, mcpPort
}

// The Web listener is left open on the OAuth kinds so the test can reach /ws/ui, which is how
// a person's browser mints a token; the MCP listener still enforces tokens.
const openWeb = "    enabled: false\n    tokens: []\n    allowed_origins: []\n"

var listenerKinds = []listenerKind{
	{
		// The plain listener with bearer_auth on: a static token from server.auth.tokens.
		name: "plain-bearer",
		start: func(t *testing.T, baseDir string) (string, mintFunc) {
			const token = "static-token-for-the-cli-test"
			_, port := startKind(t, baseDir, "MCP-plain", func(_, mcp int) (string, string) {
				return "    plain:\n      listen: \"127.0.0.1:" + itoa(listenPort(mcp)) + "\"\n      bearer_auth: true\n",
					"    enabled: true\n    tokens: [" + quote(token) + "]\n    allowed_origins: []\n"
			})
			return "http://127.0.0.1:" + itoa(port) + "/mcp", func(*testing.T, string) (string, string) { return token, "" }
		},
	},
	{
		// The OAuth listener reached directly, with no external_url: the internal one.
		name:  "oauth-internal",
		oauth: true,
		start: func(t *testing.T, baseDir string) (string, mintFunc) {
			httpPort, port := startKind(t, baseDir, "MCP-oauth", func(_, mcp int) (string, string) {
				return "    oauth:\n      listen: \"127.0.0.1:" + itoa(listenPort(mcp)) + "\"\n", openWeb
			})
			return "http://127.0.0.1:" + itoa(port) + "/mcp", func(t *testing.T, scope string) (string, string) {
				return mintThroughTheForm(t, httpPort, scope)
			}
		},
	},
	{
		// The OAuth listener as the world sees it: external_url is the public https origin
		// and a TLS-terminating proxy sits in front, forwarding the public scheme and host.
		// The CLI is pointed at the proxy.
		name:  "oauth-global",
		oauth: true,
		start: func(t *testing.T, baseDir string) (string, mintFunc) {
			const public = "https://shoka.public.test"
			httpPort, port := startKind(t, baseDir, "MCP-oauth", func(_, mcp int) (string, string) {
				return "    oauth:\n      listen: \"127.0.0.1:" + itoa(listenPort(mcp)) + "\"\n      external_url: " + quote(public) + "\n", openWeb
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
			return proxy.URL + "/mcp", func(t *testing.T, scope string) (string, string) {
				return mintThroughTheForm(t, httpPort, scope)
			}
		},
	},
}

// The built CLI, as its own process, against the built server, on every kind of MCP listener
// the server offers: it connects, lists projects, uploads a file, refuses to replace it
// without --overwrite, replaces it with it, and lists projects again. The token of an OAuth
// listener is minted by the form's own action, for the scope the operator entered on
// 2026-12-01: "*:rw", all projects read-write.
func TestCLIConnectsToEveryListenerKind(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCLIConnectsToEveryListenerKind")()
	for _, k := range listenerKinds {
		t.Run(k.name, func(t *testing.T) {
			baseDir := seedProject(t)
			endpoint, mint := k.start(t, baseDir)
			token, denied := mint(t, "*:rw")
			if token == "" {
				t.Fatalf("the form refused *:rw: %s", denied)
			}
			cli := cliRun{t: t, home: t.TempDir()}

			cli.stdin = token + "\n"
			if out, errOut, code := cli.do("auth", "--env", "t", "--endpoint", endpoint); code != 0 {
				t.Fatalf("auth: exit %d\n%s%s", code, out, errOut)
			}

			out, errOut, code := cli.do("projects", "--env", "t")
			if code != 0 {
				t.Fatalf("projects: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			// Plain text, one namespace/project per line, nothing around them (no JSON).
			if got, want := sortedLines(out), []string{cliNS + "/" + cliProj, otherNS + "/" + otherPrj}; !equalLines(got, want) {
				t.Fatalf("projects printed %q; it must print exactly %v, one per line", out, want)
			}

			local := filepath.Join(cli.home, "hello.md")
			if err := os.WriteFile(local, []byte("# hello\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			dest := "/" + cliNS + "/" + cliProj + "/inbox/hello.md"
			out, errOut, code = cli.do("file", "add", "--env", "t", local, dest)
			if want := "added " + cliNS + "/" + cliProj + "/inbox/hello.md (8 bytes)\n"; code != 0 || out != want {
				t.Fatalf("file add: exit %d\nstdout: %q, want %q\nstderr: %s", code, out, want, errOut)
			}
			_, errOut, code = cli.do("file", "add", "--env", "t", local, dest)
			if code == 0 || !strings.Contains(errOut, "--overwrite") {
				t.Fatalf("a second file add without --overwrite: exit %d, stderr %q; it must refuse and say how to replace", code, errOut)
			}
			out, errOut, code = cli.do("file", "add", "--env", "t", "--overwrite", local, dest)
			if want := "replaced " + cliNS + "/" + cliProj + "/inbox/hello.md (8 bytes)\n"; code != 0 || out != want {
				t.Fatalf("file add --overwrite: exit %d\nstdout: %q, want %q\nstderr: %s", code, out, want, errOut)
			}
			// The same project elsewhere in the server, reached by the same token.
			out, errOut, code = cli.do("file", "add", "--env", "t", local, "/"+otherNS+"/"+otherPrj+"/hello.md")
			if want := "added " + otherNS + "/" + otherPrj + "/hello.md (8 bytes)\n"; code != 0 || out != want {
				t.Fatalf("file add into another namespace with *:rw: exit %d\nstdout: %q, want %q\nstderr: %s", code, out, want, errOut)
			}
		})
	}
}

// What the scope the form was given lets the CLI do, on the OAuth listeners, where the token is
// the server's own: "*:r" lists and is refused a write; a namespace's scope works inside it and
// is refused outside it, and each refusal names the token's scope and what the call needed.
func TestCLIHonoursTheScopeOfItsToken(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCLIHonoursTheScopeOfItsToken")()
	for _, k := range listenerKinds {
		if !k.oauth {
			continue
		}
		t.Run(k.name, func(t *testing.T) {
			baseDir := seedProject(t)
			endpoint, mint := k.start(t, baseDir)
			local := filepath.Join(t.TempDir(), "x.md")
			if err := os.WriteFile(local, []byte("# x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			login := func(scope string) cliRun {
				token, denied := mint(t, scope)
				if token == "" {
					t.Fatalf("the form refused %q: %s", scope, denied)
				}
				cli := cliRun{t: t, home: t.TempDir(), stdin: token + "\n"}
				if _, e, c := cli.do("auth", "--env", "t", "--endpoint", endpoint); c != 0 {
					t.Fatalf("auth: %s", e)
				}
				return cli
			}
			inside := "/" + cliNS + "/" + cliProj + "/x.md"
			outside := "/" + otherNS + "/" + otherPrj + "/x.md"

			ro := login("*:r")
			out, errOut, code := ro.do("projects", "--env", "t")
			if code != 0 || !strings.Contains(out, cliNS+"/"+cliProj) {
				t.Fatalf("*:r projects: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			_, errOut, code = ro.do("file", "add", "--env", "t", local, inside)
			if code == 0 || !strings.Contains(errOut, `"*:r"`) || !strings.Contains(errOut, "write") {
				t.Fatalf("*:r file add: exit %d, stderr %q; it must be refused, naming the scope \"*:r\" and the write it needed", code, errOut)
			}

			ns := login("namespace:" + cliNS + ":rw")
			out, errOut, code = ns.do("projects", "--env", "t")
			if code != 0 || !strings.Contains(out, cliNS+"/"+cliProj) || strings.Contains(out, otherNS+"/"+otherPrj) {
				t.Fatalf("a namespace scope lists its own projects only: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			out, errOut, code = ns.do("file", "add", "--env", "t", local, inside)
			if !strings.HasPrefix(out, "added "+cliNS+"/"+cliProj+"/") || code != 0 {
				t.Fatalf("a namespace scope writes inside it: exit %d\nstdout: %s\nstderr: %s", code, out, errOut)
			}
			_, errOut, code = ns.do("file", "add", "--env", "t", local, outside)
			if code == 0 || !strings.Contains(errOut, "namespace:"+cliNS+":rw") || !strings.Contains(errOut, otherNS) {
				t.Fatalf("a namespace scope outside it: exit %d, stderr %q; it must be refused, naming the scope and %s", code, errOut, otherNS)
			}
		})
	}
}

// The form does not issue a token for a scope that is not in the grammar, and says why in the
// grammar's own words. ":rw" is what the operator's token list showed on 2026-12-01.
func TestTheFormRefusesAScopeOutsideTheGrammar(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheFormRefusesAScopeOutsideTheGrammar")()
	baseDir := seedProject(t)
	var mint mintFunc
	for _, k := range listenerKinds {
		if k.name == "oauth-internal" {
			_, mint = k.start(t, baseDir)
		}
	}
	for _, bad := range []string{":rw", ":admin", "ns:proj", "namespace:", "*:x"} {
		token, denied := mint(t, bad)
		if token != "" || !strings.Contains(denied, "is not valid") || !strings.Contains(denied, bad) {
			t.Errorf("scope %q: token %q, refusal %q; it must be refused with the parse error naming the scope", bad, token, denied)
		}
	}
	for _, good := range []string{"*:rw", "*:r", "*:admin", "git/*:rw", "namespace:docs/notes:r", "docs:notes:rw"} {
		if token, denied := mint(t, good); token == "" {
			t.Errorf("scope %q refused: %s", good, denied)
		}
	}
}

// What the operator did wrong is what the CLI says, and never "client is closing: EOF".
func TestCLISaysWhatIsWrongWithTheConnection(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestCLISaysWhatIsWrongWithTheConnection")()
	const handshakeOpaque = "client is closing"
	for _, k := range listenerKinds {
		t.Run(k.name, func(t *testing.T) {
			baseDir := seedProject(t)
			endpoint, mint := k.start(t, baseDir)
			token, denied := mint(t, "*:rw")
			if token == "" {
				t.Fatalf("the form refused *:rw: %s", denied)
			}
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

// sortedLines is the non-empty lines of out, sorted: what a one-item-per-line list says, whatever order
// the server listed it in.
func sortedLines(out string) []string {
	var ls []string
	for _, l := range strings.Split(out, "\n") {
		if strings.TrimSpace(l) != "" {
			ls = append(ls, l)
		}
	}
	sort.Strings(ls)
	return ls
}

func equalLines(a, b []string) bool {
	sort.Strings(b)
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
