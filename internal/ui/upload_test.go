package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sopranoworks/shoka/internal/storage"
	"github.com/sopranoworks/shoka/pkg/auth"
	"github.com/sopranoworks/shoka/pkg/testspan"
)

// uploadFixture is a storage with ns/proj and the upload route served as the MCP
// listeners serve it, behind a principal carrying scope.
func uploadFixture(t *testing.T, scope string) (srv *httptest.Server, s *storage.FSGitStorage, m *Manager) {
	t.Helper()
	_, s, dir, _ := versioningFixture(t)
	m = NewManager(s, mustDrafts(t, dir), nil)
	mux := http.NewServeMux()
	mux.HandleFunc(UploadRoutePrefix, m.ServeUpload)
	var h http.Handler = mux
	if scope != "" {
		h = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p := auth.Principal{Name: "Up Loader", Email: "up@example.com", Scope: scope}
			mux.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
		})
	}
	srv = httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return srv, s, m
}

func put(t *testing.T, url string, body []byte, hdr map[string]string) (int, uploadReply) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out uploadReply
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

// TestUpload_SameHandlerAsWebUI: a file added over the upload route and the same bytes
// added by the Web UI's drag-and-drop (SAVE_FILE, base64) are the same write — the same
// stored bytes, the same commit subject and author, found by the same search.
func TestUpload_SameHandlerAsWebUI(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUpload_SameHandlerAsWebUI")()
	conn, s, dir, _ := versioningFixture(t)
	m := NewManager(s, mustDrafts(t, dir), nil)
	mux := http.NewServeMux()
	mux.HandleFunc(UploadRoutePrefix, m.ServeUpload)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	doc := []byte("# 見出し\n\nuniqueuploadword body\xff\xfe bytes\n")
	resp := roundTrip(t, conn, SaveFile,
		`{"namespace":"ns","projectName":"proj","path":"viaws.md","content":"`+b64(doc)+`","content_encoding":"base64"}`)
	if resp.Type != SaveAck {
		t.Fatalf("web add: type = %s (%s)", resp.Type, resp.Payload)
	}
	code, rep := put(t, srv.URL+"/upload/ns/proj/viahttp.md", doc, nil)
	if code != http.StatusOK || rep.ETag == "" {
		t.Fatalf("upload: %d %+v", code, rep)
	}
	if !s.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL did not drain")
	}

	for _, p := range []string{"viaws.md", "viahttp.md"} {
		got, _, err := s.ReadFileWithETag("ns", "proj", p)
		if err != nil || got != string(doc) {
			t.Fatalf("%s: stored %x err=%v, want %x", p, got, err, doc)
		}
	}
	hist := func(p string) (subject, author string) {
		h, err := s.GetHistory(context.Background(), "ns", "proj", p, 1)
		if err != nil || len(h) != 1 {
			t.Fatalf("history %s: %v %v", p, h, err)
		}
		return strings.ReplaceAll(h[0].Message, p, "<path>"), h[0].Author
	}
	wsSubj, wsAuthor := hist("viaws.md")
	htSubj, htAuthor := hist("viahttp.md")
	if wsSubj != htSubj {
		t.Fatalf("commit subject differs: web %q, upload %q", wsSubj, htSubj)
	}
	if wsAuthor != htAuthor {
		t.Fatalf("commit author differs: web %q, upload %q", wsAuthor, htAuthor)
	}
	out, err := s.SearchFiles("ns", "proj", "uniqueuploadword", "both", "", "")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, mt := range out.Matches {
		seen[mt.Path] = true
	}
	if !seen["viaws.md"] || !seen["viahttp.md"] {
		t.Fatalf("search found %v, want both viaws.md and viahttp.md", seen)
	}
}

// TestUpload_OverSizeOfMCPCap: a file over 4 MiB (the MCP SDK's request body cap) is
// stored byte-identical. Nothing on this route bounds it.
func TestUpload_OverSizeOfMCPCap(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUpload_OverSizeOfMCPCap")()
	srv, s, _ := uploadFixture(t, "")
	big := bytes.Repeat([]byte("line of a large markdown file, 日本語 \xff\n"), 5<<20/36)
	if len(big) <= 4<<20 {
		t.Fatalf("fixture is %d bytes, want over 4 MiB", len(big))
	}
	code, rep := put(t, srv.URL+"/upload/ns/proj/big.md", big, nil)
	if code != http.StatusOK {
		t.Fatalf("upload %d bytes: %d %+v", len(big), code, rep)
	}
	got, _, err := s.ReadFileWithETag("ns", "proj", "big.md")
	if err != nil || got != string(big) {
		t.Fatalf("stored %d bytes (err %v), want %d identical", len(got), err, len(big))
	}
}

// TestUpload_RefusalsAndOverwrite: a refused type writes nothing; an existing name is
// refused with its etag and replaced only when resent with it; a read-only token and a
// malformed address are refused.
func TestUpload_RefusalsAndOverwrite(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUpload_RefusalsAndOverwrite")()
	srv, s, _ := uploadFixture(t, "")
	for _, p := range []string{"image.png", "notes.txt", "Makefile"} {
		code, rep := put(t, srv.URL+"/upload/ns/proj/"+p, []byte("x"), nil)
		if code != http.StatusUnsupportedMediaType || rep.Reason != "format_rejected" {
			t.Fatalf("%s: %d %+v, want 415 format_rejected", p, code, rep)
		}
		if _, _, err := s.ReadFileWithETag("ns", "proj", p); err == nil {
			t.Fatalf("%s: a refused type must not be written", p)
		}
	}

	if code, rep := put(t, srv.URL+"/upload/ns/proj/dup.md", []byte("one\n"), nil); code != http.StatusOK {
		t.Fatalf("first: %d %+v", code, rep)
	}
	code, rep := put(t, srv.URL+"/upload/ns/proj/dup.md", []byte("two\n"), nil)
	if code != http.StatusConflict || rep.CurrentETag == "" {
		t.Fatalf("second without If-Match: %d %+v, want 409 with current_etag", code, rep)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "dup.md"); got != "one\n" {
		t.Fatalf("a refused overwrite changed the file: %q", got)
	}
	if code, rep = put(t, srv.URL+"/upload/ns/proj/dup.md", []byte("two\n"), map[string]string{"If-Match": rep.CurrentETag}); code != http.StatusOK {
		t.Fatalf("confirmed overwrite: %d %+v", code, rep)
	}
	if got, _, _ := s.ReadFileWithETag("ns", "proj", "dup.md"); got != "two\n" {
		t.Fatalf("overwrite not applied: %q", got)
	}
	if code, _ = put(t, srv.URL+"/upload/ns/proj/dup.md", []byte("three\n"), map[string]string{"If-Match": "stale"}); code != http.StatusConflict {
		t.Fatalf("stale If-Match: %d, want 409", code)
	}

	for _, bad := range []string{"/upload/ns/proj", "/upload/ns/proj/", "/upload/n s/proj/a.md"} {
		if code, _ := put(t, srv.URL+bad, []byte("x"), nil); code != http.StatusBadRequest {
			t.Fatalf("%s: %d, want 400", bad, code)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/upload/ns/proj/a.md", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d, want 405", resp.StatusCode)
	}
}

// TestUpload_Authorization: the scope gate is the /ws/ui and MCP one — write on the
// target namespace is required.
func TestUpload_Authorization(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestUpload_Authorization")()
	ro, s, _ := uploadFixture(t, "namespace:ns:ro")
	if code, _ := put(t, ro.URL+"/upload/ns/proj/a.md", []byte("x"), nil); code != http.StatusForbidden {
		t.Fatalf("read-only scope: %d, want 403", code)
	}
	if _, _, err := s.ReadFileWithETag("ns", "proj", "a.md"); err == nil {
		t.Fatal("a refused upload must not write")
	}
	other, _, _ := uploadFixture(t, "namespace:other:rw")
	if code, _ := put(t, other.URL+"/upload/ns/proj/a.md", []byte("x"), nil); code != http.StatusForbidden {
		t.Fatalf("other namespace's write scope: %d, want 403", code)
	}
	rw, rwStore, _ := uploadFixture(t, "namespace:ns:rw")
	if code, rep := put(t, rw.URL+"/upload/ns/proj/a.md", []byte("x"), nil); code != http.StatusOK {
		t.Fatalf("write scope: %d %+v", code, rep)
	}
	// The principal is the commit's author, as for a Web UI save (identity.WithUser).
	if !rwStore.WaitForWAL(storage.WALDrainCeiling) {
		t.Fatal("WAL did not drain")
	}
	if h, err := rwStore.GetHistory(context.Background(), "ns", "proj", "a.md", 1); err != nil || len(h) != 1 || h[0].Author != "Up Loader" {
		t.Fatalf("history %+v err %v, want author Up Loader", h, err)
	}
}
