package main

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED. Nothing here waits for time: every command runs in-process against a loopback
// httptest server started by the test, and the one git call (building the skills fixture) is
// bounded by a context below.

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sopranoworks/shoka/internal/drafts"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/internal/ui"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// The usage text is a contract: every example in it - `  $ shoka-cli …` and the lines under it -
// is run, in the order commandOrder lists the commands, against a Shoka server this test starts,
// and must print what the text says (stdout lines, then stderr lines, the error as
// `shoka-cli: MESSAGE`). Two values differ per machine and are substituted both ways: the
// server's address (the text says http://localhost:8081/mcp) and the user's config directory
// (the text says /home/me/.config).

const (
	textEndpoint  = "http://localhost:8081/mcp"
	textConfigDir = "/home/me/.config"
)

var exampleCommand = regexp.MustCompile(`^  \$ (.*)$`)

type example struct {
	cmd    string   // the command line after "$ "
	expect []string // the lines under it, de-indented
}

// examplesOf reads one command's examples out of its usage text.
func examplesOf(text string) []example {
	var out []example
	var cur *example
	for _, line := range strings.Split(text, "\n") {
		if m := exampleCommand.FindStringSubmatch(line); m != nil {
			out = append(out, example{cmd: m[1]})
			cur = &out[len(out)-1]
			continue
		}
		if cur != nil && strings.HasPrefix(line, "  ") {
			cur.expect = append(cur.expect, strings.TrimPrefix(line, "  "))
			continue
		}
		cur = nil
	}
	return out
}

func TestTheUsageExamplesDoWhatTheTextSays(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestTheUsageExamplesDoWhatTheTextSays")()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary not available; the skill examples need a skills repository")
	}
	cfgHome := t.TempDir()
	home := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfgHome)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	work := t.TempDir()
	t.Chdir(work)

	url, token := startUsageServer(t)

	// The files the examples name.
	write := func(rel string, data []byte) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(work, rel)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(work, rel), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("token.txt", []byte(token+"\n"))
	write("notes.md", append([]byte("# notes\n"), bytes.Repeat([]byte("x"), 1204-len("# notes\n"))...))
	write("drafts/a.md", []byte("# a"))
	write("drafts/sub/b.md", []byte("# b\n"))
	write("skills-repo/skills/demo-skill/SKILL.md", []byte("# Demo Skill\nv1\n"))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // DERIVED: a hang bound on three local git calls, which take milliseconds
	defer cancel()
	for _, args := range [][]string{{"init", "-q"}, {"-c", "user.name=t", "-c", "user.email=t@t", "add", "-A"}, {"-c", "user.name=t", "-c", "user.email=t@t", "commit", "-q", "-m", "v1"}} {
		c := exec.CommandContext(ctx, "git", args...)
		c.Dir = filepath.Join(work, "skills-repo")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	ran := 0
	for _, name := range commandOrder {
		text, ok := usageFor(name)
		if !ok {
			t.Fatalf("commandOrder lists %q and usageTexts has no text for it", name)
		}
		exs := examplesOf(text)
		if len(exs) == 0 {
			t.Errorf("%s: the usage text has no example", name)
		}
		for _, ex := range exs {
			fields := strings.Fields(ex.cmd)
			if len(fields) == 0 || fields[0] != "shoka-cli" {
				t.Fatalf("%s: example %q does not start with shoka-cli", name, ex.cmd)
			}
			args := make([]string, 0, len(fields)-1)
			for _, f := range fields[1:] {
				args = append(args, strings.ReplaceAll(f, textEndpoint, url))
			}
			var so, se bytes.Buffer
			stdout, stderr = &so, &se
			err := run(args)
			stdout, stderr = os.Stdout, os.Stderr
			ran++

			got := nonEmptyLines(so.String())
			got = append(got, nonEmptyLines(se.String())...)
			if err != nil {
				got = append(got, "shoka-cli: "+err.Error())
			}
			for i, l := range got {
				l = strings.ReplaceAll(l, cfgHome, textConfigDir)
				got[i] = strings.ReplaceAll(l, url, textEndpoint)
			}
			if strings.Join(got, "\n") != strings.Join(ex.expect, "\n") {
				t.Errorf("%s: `%s`\n--- the text says it prints:\n%s\n--- it printed:\n%s", name, ex.cmd, strings.Join(ex.expect, "\n"), strings.Join(got, "\n"))
			}
		}
	}
	if ran < 20 {
		t.Fatalf("only %d examples ran; the parser is not finding them", ran)
	}
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}

// startUsageServer starts a loopback Shoka MCP + upload server over real storage holding
// acme/handbook, acme/runbooks and labs/notes, auth-enforced, and returns its endpoint and a
// token.
func startUsageServer(t *testing.T) (endpoint, token string) {
	t.Helper()
	dir := t.TempDir()
	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{
		Identity: identity.Defaults{UserName: "Test Operator", UserEmail: "operator@shoka.test", AgentName: "shoka-agent"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	for _, p := range [][2]string{{"acme", "handbook"}, {"acme", "runbooks"}, {"labs", "notes"}} {
		if err := s.CreateProject(p[0], p[1]); err != nil {
			t.Fatal(err)
		}
	}
	store, err := oauthstore.Open(dir + "/oauth.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "shoka-test", Version: "0.0.0"}, nil)
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "list_projects", Description: "list projects"}, tools.TextOnly(tools.ErrorScrubber(""), tools.ListProjectsHandler(s), tools.RenderListProjects))
	dm, err := drafts.NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc(ui.UploadRoutePrefix, ui.NewManager(s, dm, nil).ServeUpload)
	mux.Handle("/", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil))
	validate := func(tok string) (auth.Principal, auth.RejectReason, bool) {
		if tok == "" {
			return auth.Principal{}, auth.ReasonMissingBearer, false
		}
		rec, lerr := store.Lookup(tok, time.Now())
		if lerr != nil {
			return auth.Principal{}, auth.ReasonInvalidToken, false
		}
		return auth.Principal{Name: rec.Principal.Name, Email: rec.Principal.Email}, "", true
	}
	ts := httptest.NewServer(auth.New(auth.Config{Enabled: true, ValidateToken: validate}).Middleware(mux))
	t.Cleanup(ts.Close)

	rec, err := store.NewSeries("shoka-cli", oauthstore.Principal{Name: "Test Operator", Email: "operator@shoka.test"},
		"https://example.invalid/mcp", "*", "", time.Now(), time.Hour, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return ts.URL + "/mcp", rec.AccessToken
}
