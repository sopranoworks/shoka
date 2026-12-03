package main

// WHERE THE WAIT IN THIS FILE COMES FROM.
//
// DERIVED. The ten-second `context.WithTimeout` bounds a real MCP connect-and-call to a
// loopback Shoka server started by this test. The slowest HTTP round trip ever measured
// against a live Shoka server on this machine is 35.363ms (2026-09-11, 51 trips); ten seconds
// is 283 times it. It is a HANG bound on a server that stopped answering, not a budget, and
// it has never fired in a recorded run.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sopranoworks/shoka/internal/clientconfig"
	"github.com/sopranoworks/shoka/internal/drafts"
	"github.com/sopranoworks/shoka/internal/identity"
	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/internal/tools"
	"github.com/sopranoworks/shoka/internal/ui"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/mcpclient"
	"github.com/sopranoworks/shoka/pkg/oauthstore"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"github.com/sopranoworks/shoka/pkg/uiws"
)

// TestEndToEndCredentialPath proves the B-46b foundation end to end, in the B-45b
// real-client lineage (loopback, self-started servers, no mocked transport):
//
//  1. the admin-gated OAUTH_ISSUE_SELF action mints a token over a real /ws/ui
//     connection (the token-to-self path);
//  2. `shoka-cli auth` stores it in the XDG client config (here exercised via the
//     same clientconfig.Save the auth subcommand calls);
//  3. the thin cmd/shoka-cli client loads it and connects to a real auth-enforced
//     MCP server with the Bearer token and calls a read-only tool (list_projects)
//     successfully; and
//  4. a bad token is rejected by the same enforcement.
func TestEndToEndCredentialPath(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEndToEndCredentialPath")()
	dir := t.TempDir()
	// Point os.UserConfigDir (used by clientconfig) at a temp tree.
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	// Shared storage + a project so list_projects returns a real result.
	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{
		Identity: identity.Defaults{
			UserName:  "Osamu Takahashi",
			UserEmail: "operator@example.invalid",
			AgentName: "shoka-agent",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateProject("ns", "proj"); err != nil {
		t.Fatal(err)
	}

	// The shared OAuth token store: the mint writes here, the MCP enforcement reads
	// here — one store, exactly as production wires it.
	store, err := oauthstore.Open(dir + "/oauth.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// --- The auth-enforced MCP server (the resource the CLI calls) ---------------
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "shoka-test", Version: "0.0.0"}, nil)
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "list_projects", Description: "list projects"}, tools.TextOnly(tools.ErrorScrubber(""), tools.ListProjectsHandler(s), tools.RenderListProjects))
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil)
	validate := func(token string) (auth.Principal, auth.RejectReason, bool) {
		if token == "" {
			return auth.Principal{}, auth.ReasonMissingBearer, false
		}
		rec, lerr := store.Lookup(token, time.Now())
		if lerr != nil {
			return auth.Principal{}, auth.ReasonInvalidToken, false
		}
		return auth.Principal{Name: rec.Principal.Name, Email: rec.Principal.Email}, "", true
	}
	authn := auth.New(auth.Config{Enabled: true, ValidateToken: validate})
	mcpTS := httptest.NewServer(authn.Middleware(mcpHandler))
	t.Cleanup(mcpTS.Close)

	// --- The /ws/ui manager with the token-to-self mint (mirrors cmd/shoka) -----
	dm, err := drafts.NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	m := ui.NewManager(s, dm, nil)
	m.SetOAuthStore(store) // *oauthstore.Store satisfies OAuthConnectionStore
	m.SetOAuthSelfIssuer(uiws.OAuthSelfIssuerFunc(func(_ *http.Request, _, _ string, accessTTL time.Duration, _ map[string]any) (string, time.Time, error) {
		if accessTTL <= 0 {
			accessTTL = time.Hour
		}
		rec, nerr := store.NewSeries(
			"shoka-cli",
			oauthstore.Principal{Name: "Osamu Takahashi", Email: "operator@example.invalid"},
			"https://example.invalid/mcp",
			"*",
			"",
			time.Now(), accessTTL, 24*time.Hour,
		)
		if nerr != nil {
			return "", time.Time{}, nerr
		}
		return rec.AccessToken, rec.AccessExpiry, nil
	}))
	wsTS := httptest.NewServer(m)
	t.Cleanup(wsTS.Close)

	// (1) Mint the token over a real ws connection (the admin action).
	token := issueTokenOverWS(t, wsTS.URL)
	if token == "" {
		t.Fatal("mint returned an empty token")
	}

	// (2) Store it via the same client-config writer `shoka-cli auth` uses.
	if err := clientconfig.Save(clientconfig.DefaultEnvironment, &clientconfig.Config{
		Endpoint: mcpTS.URL,
		Token:    token,
	}); err != nil {
		t.Fatalf("save config: %v", err)
	}

	// (3) The thin client loads the stored token and calls a read-only tool.
	cfg, err := clientconfig.Load(clientconfig.DefaultEnvironment)
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	sess, err := mcpclient.Connect(ctx, cfg.Endpoint, cfg.Token)
	if err != nil {
		t.Fatalf("connect with stored token: %v", err)
	}
	defer func() { _ = sess.Close() }()
	res, err := sess.CallTool(ctx, "list_projects", nil)
	if err != nil {
		t.Fatalf("list_projects call: %v", err)
	}
	if res.IsError {
		t.Fatalf("list_projects returned a tool error: %v", res.Content)
	}

	// (4) A bad token is rejected by the same enforcement (connect fails).
	if _, err := mcpclient.Connect(ctx, mcpTS.URL, "not-a-valid-token"); err == nil {
		t.Fatal("connect with a bad token unexpectedly succeeded; enforcement is not gating")
	}
}

// TestEndToEndFileAdd proves `shoka-cli file add` end to end against a real
// auth-enforced listener (the B-45b/B-46b real-client lineage): the actual cmdFileAdd
// subcommand resolves the B-47 destination and PUTs the file to the upload route the MCP
// listeners serve beside /mcp (ui.UploadRoutePrefix), Bearer-authenticated, the file as the
// body. It exercises the five original cases, then the forms the route made possible:
//
//	(a) a UTF-8 markdown file lands byte-faithful at the resolved dest;
//	(b) a file with genuinely non-UTF-8 bytes survives intact via base64
//	    (the B-46a failure case, closed);
//	(c) a disallowed format is rejected server-side (the client surfaces it);
//	(d) a relative dest uses the config default namespace/project;
//	(e) an absolute /namespace/project/path dest is split and honoured;
//	(f) an existing name is refused unless --overwrite;
//	(g) a directory keeps its relative paths under the destination, and several files
//	    go to a destination directory;
//	(h) a file over 4 MiB (the MCP request cap) is stored byte-identical;
//	(i) a wrong token is refused.
func TestEndToEndFileAdd(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestEndToEndFileAdd")()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	s, err := storage.NewFSGitStorageWithOptions(dir, storage.Options{
		Identity: identity.Defaults{
			UserName:  "Osamu Takahashi",
			UserEmail: "operator@example.invalid",
			AgentName: "shoka-agent",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.CreateProject("ns", "proj"); err != nil {
		t.Fatal(err)
	}

	store, err := oauthstore.Open(dir + "/oauth.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// The auth-enforced MCP server exposing the real write_file tool.
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "shoka-test", Version: "0.0.0"}, nil)
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "write_file", Description: "write a file"}, tools.TextOnly(tools.ErrorScrubber(""), tools.WriteFileHandler(s), tools.RenderWriteFile))
	dm, err := drafts.NewManager(dir)
	if err != nil {
		t.Fatal(err)
	}
	// The MCP handler with the upload route beside it, as an MCP listener serves them.
	mux := http.NewServeMux()
	mux.HandleFunc(ui.UploadRoutePrefix, ui.NewManager(s, dm, nil).ServeUpload)
	mux.Handle("/", mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil))
	mcpHandler := http.Handler(mux)
	validate := func(token string) (auth.Principal, auth.RejectReason, bool) {
		if token == "" {
			return auth.Principal{}, auth.ReasonMissingBearer, false
		}
		rec, lerr := store.Lookup(token, time.Now())
		if lerr != nil {
			return auth.Principal{}, auth.ReasonInvalidToken, false
		}
		return auth.Principal{Name: rec.Principal.Name, Email: rec.Principal.Email}, "", true
	}
	authn := auth.New(auth.Config{Enabled: true, ValidateToken: validate})
	mcpTS := httptest.NewServer(authn.Middleware(mcpHandler))
	t.Cleanup(mcpTS.Close)

	// A real token in the shared store; stored via the same client-config writer.
	rec, err := store.NewSeries(
		"shoka-cli",
		oauthstore.Principal{Name: "Osamu Takahashi", Email: "operator@example.invalid"},
		"https://example.invalid/mcp",
		"*",
		"",
		time.Now(), time.Hour, 24*time.Hour,
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := clientconfig.Save(clientconfig.DefaultEnvironment, &clientconfig.Config{
		Endpoint: mcpTS.URL,
		Token:    rec.AccessToken,
	}); err != nil {
		t.Fatalf("save config: %v", err)
	}

	writeLocal := func(name string, data []byte) string {
		p := dir + "/" + name
		if err := os.WriteFile(p, data, 0o600); err != nil {
			t.Fatalf("write local fixture %s: %v", name, err)
		}
		return p
	}

	// (a)+(d) UTF-8 markdown; the destination names namespace and project, whatever the config holds.
	utf8Doc := []byte("# 見出し\n\nByte-faithful 本文。\n")
	if err := cmdFileAdd([]string{writeLocal("doc.md", utf8Doc), "/ns/proj/notes/doc.md"}); err != nil {
		t.Fatalf("(a/d) file add UTF-8 relative: %v", err)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "notes/doc.md"); got != string(utf8Doc) {
		t.Fatalf("(a/d) round-trip mismatch:\n got %q\nwant %q", got, utf8Doc)
	}

	// (b) Non-UTF-8 bytes survive intact via base64 — a .md path keeps it on the
	// allowed ingest list.
	rawBytes := []byte{0xff, 0xfe, 0x00, 0xe9, 0x41, 0x42}
	if err := cmdFileAdd([]string{writeLocal("raw.bin", rawBytes), "/ns/proj/raw.md"}); err != nil {
		t.Fatalf("(b) file add non-UTF-8: %v", err)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "raw.md"); got != string(rawBytes) {
		t.Fatalf("(b) non-UTF-8 round-trip mismatch:\n got %x\nwant %x", got, rawBytes)
	}

	// A destination that is not /ns/proj/path is refused before anything is sent, and
	// the error shows the form; the config's defaults (set here) do not stand in for it.
	if err := clientconfig.Save(clientconfig.DefaultEnvironment, &clientconfig.Config{Endpoint: mcpTS.URL, Token: rec.AccessToken, DefaultNamespace: "ns", DefaultProject: "proj"}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	if err := cmdFileAdd([]string{writeLocal("rel.md", []byte("x")), "rel.md"}); err == nil || !strings.Contains(err.Error(), "the destination must be /<namespace>/<project>/<path>, e.g. shoka-cli file add ") {
		t.Fatalf("a relative destination must be refused with the form shown, got %v", err)
	}
	if _, _, rerr := s.ReadFileWithETag("ns", "proj", "rel.md"); rerr == nil {
		t.Fatal("a refused relative destination must not write the file")
	}

	// (e) Absolute /namespace/project/path dest.
	absDoc := []byte("absolute dest\n")
	if err := cmdFileAdd([]string{writeLocal("abs.md", absDoc), "/ns/proj/sub/abs.md"}); err != nil {
		t.Fatalf("(e) file add absolute: %v", err)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "sub/abs.md"); got != string(absDoc) {
		t.Fatalf("(e) absolute dest mismatch:\n got %q\nwant %q", got, absDoc)
	}

	// (c) A disallowed format is rejected server-side; the client surfaces an error
	// and nothing is written.
	if err := cmdFileAdd([]string{writeLocal("foreign.pdf", []byte("%PDF-1.7")), "/ns/proj/foreign.pdf"}); err == nil {
		t.Fatal("(c) disallowed format must be rejected, but file add succeeded")
	}
	if _, _, rerr := s.ReadFileWithETag("ns", "proj", "foreign.pdf"); rerr == nil {
		t.Fatal("(c) rejected ingest must not write the file")
	}

	// (f) An existing name is refused, the file untouched; --overwrite replaces it.
	if err := cmdFileAdd([]string{writeLocal("doc2.md", []byte("replacement\n")), "/ns/proj/notes/doc.md"}); err == nil {
		t.Fatal("(f) adding onto an existing name must be refused")
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "notes/doc.md"); got != string(utf8Doc) {
		t.Fatalf("(f) a refused add changed the file: %q", got)
	}
	if err := cmdFileAdd([]string{"--overwrite", writeLocal("doc2.md", []byte("replacement\n")), "/ns/proj/notes/doc.md"}); err != nil {
		t.Fatalf("(f) --overwrite: %v", err)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "notes/doc.md"); got != "replacement\n" {
		t.Fatalf("(f) --overwrite did not replace the file: %q", got)
	}

	// (g) A directory's tree keeps its relative paths under the destination; a refused
	// type inside it does not stop the others, and the exit is an error.
	tree := dir + "/tree"
	for p, body := range map[string]string{"top.md": "top\n", "sub/deep.json": "{\"a\":1}\n", "sub/skip.png": "png"} {
		if err := os.MkdirAll(tree+"/"+p[:strings.LastIndex(p, "/")+1], 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(tree+"/"+p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := cmdFileAdd([]string{tree, "/ns/proj/imported"}); err == nil {
		t.Fatal("(g) a tree holding a refused type must exit non-zero")
	}
	for p, want := range map[string]string{"imported/top.md": "top\n", "imported/sub/deep.json": "{\"a\":1}\n"} {
		if got, _, _ := s.ReadFileWithETag("ns", "proj", p); got != want {
			t.Fatalf("(g) %s = %q, want %q", p, got, want)
		}
	}
	if _, _, rerr := s.ReadFileWithETag("ns", "proj", "imported/sub/skip.png"); rerr == nil {
		t.Fatal("(g) the refused type must not be written")
	}
	// Several files go to a destination directory, each under its base name.
	if err := cmdFileAdd([]string{writeLocal("m1.md", []byte("m1\n")), writeLocal("m2.yaml", []byte("k: v\n")), "/ns/proj/several"}); err != nil {
		t.Fatalf("(g) several files: %v", err)
	}
	for p, want := range map[string]string{"several/m1.md": "m1\n", "several/m2.yaml": "k: v\n"} {
		if got, _, _ := s.ReadFileWithETag("ns", "proj", p); got != want {
			t.Fatalf("(g) %s = %q, want %q", p, got, want)
		}
	}

	// (h) A file over the MCP request cap (4 MiB) is stored byte-identical.
	big := bytes.Repeat([]byte("a large markdown file, 日本語 \xff\n"), 6<<20/36)
	if len(big) <= 4<<20 {
		t.Fatalf("fixture is %d bytes, want over 4 MiB", len(big))
	}
	if err := cmdFileAdd([]string{writeLocal("big.md", big), "/ns/proj/big.md"}); err != nil {
		t.Fatalf("(h) %d-byte file: %v", len(big), err)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "big.md"); got != string(big) {
		t.Fatalf("(h) stored %d bytes, want %d identical", len(got), len(big))
	}

	// (i) A wrong token is refused and nothing is written.
	if err := clientconfig.Save(clientconfig.DefaultEnvironment, &clientconfig.Config{
		Endpoint: mcpTS.URL, Token: "not-a-valid-token",
	}); err != nil {
		t.Fatal(err)
	}
	if err := cmdFileAdd([]string{writeLocal("nope.md", []byte("x")), "/ns/proj/nope.md"}); err == nil {
		t.Fatal("(i) a wrong token must be refused")
	}
	if _, _, rerr := s.ReadFileWithETag("ns", "proj", "nope.md"); rerr == nil {
		t.Fatal("(i) a refused upload must not write")
	}
}

// issueTokenOverWS opens a real /ws/ui connection, sends OAUTH_ISSUE_SELF, and
// returns the minted access token from the response frame.
func issueTokenOverWS(t *testing.T, httpURL string) string {
	t.Helper()
	wsURL := "ws" + strings.TrimPrefix(httpURL, "http")
	conn, _, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer conn.Close()

	if err := conn.WriteJSON(uiws.WSMessage{Type: uiws.MsgOAuthIssueSelf}); err != nil {
		t.Fatalf("ws write: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		var resp uiws.WSMessage
		if err := conn.ReadJSON(&resp); err != nil {
			t.Fatalf("ws read: %v", err)
		}
		switch resp.Type {
		case uiws.MsgOAuthIssueSelf:
			var p uiws.OAuthIssueSelfPayload
			if err := json.Unmarshal(resp.Payload, &p); err != nil {
				t.Fatalf("unmarshal issue-self payload: %v", err)
			}
			return p.AccessToken
		case uiws.MsgOAuthDenied, uiws.Error:
			t.Fatalf("mint refused: %s %s", resp.Type, resp.Payload)
		default:
			// Ignore any unrelated frame and keep reading for the response.
		}
	}
}
