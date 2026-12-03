package httplog

import (
	"bytes"
	"github.com/sopranoworks/shoka/pkg/testspan"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func dbgLogger() (*slog.Logger, *bytes.Buffer) {
	var buf bytes.Buffer
	return slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})), &buf
}

func TestMiddleware_GETLogsOpenClose(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_GETLogsOpenClose")()
	lg, buf := dbgLogger()
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	h.ServeHTTP(httptest.NewRecorder(), req)
	out := buf.String()
	if !strings.Contains(out, "mcp stream opened") || !strings.Contains(out, "mcp stream closed") {
		t.Errorf("missing GET lifecycle: %q", out)
	}
}

func TestMiddleware_POSTLogsMethodAndSession_NotBody(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_POSTLogsMethodAndSession_NotBody")()
	lg, buf := dbgLogger()
	var seen string
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body) // downstream must still read the full body
		seen = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"write_file","arguments":{"content":"SECRET-BODY"}}}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Mcp-Session-Id", "ABC123")
	h.ServeHTTP(httptest.NewRecorder(), req)

	if seen != body {
		t.Fatalf("body not preserved for downstream:\n got: %q\nwant: %q", seen, body)
	}
	out := buf.String()
	if !strings.Contains(out, `rpc_method=tools/call`) {
		t.Errorf("method not logged: %q", out)
	}
	if !strings.Contains(out, "ABC123") {
		t.Errorf("session id not logged: %q", out)
	}
	if strings.Contains(out, "SECRET-BODY") {
		t.Errorf("request body leaked into logs: %q", out)
	}
}

func TestMiddleware_LogsAssignedSessionOnInitialize(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_LogsAssignedSessionOnInitialize")()
	lg, buf := dbgLogger()
	// The initialize POST carries no session id; the server assigns it on the
	// response header (Streamable HTTP), which the middleware surfaces.
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Mcp-Session-Id", "ASSIGNED-XYZ")
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":0,"method":"initialize"}`))
	h.ServeHTTP(httptest.NewRecorder(), req)
	out := buf.String()
	if !strings.Contains(out, "mcp session established") || !strings.Contains(out, "ASSIGNED-XYZ") {
		t.Errorf("assigned session id not logged: %q", out)
	}
}

func TestMiddleware_LogsDeleteAsTermination(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_LogsDeleteAsTermination")()
	lg, buf := dbgLogger()
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	req.Header.Set("Mcp-Session-Id", "DEL-SESSION")
	h.ServeHTTP(httptest.NewRecorder(), req)
	out := buf.String()
	if !strings.Contains(out, "mcp session terminated") || !strings.Contains(out, "DEL-SESSION") {
		t.Errorf("DELETE termination not logged: %q", out)
	}
}

// The status>=400 "request rejected" line was removed from httplog in B-53 — that
// responsibility moved to reqtrace's response-stage line (which carries the shared
// request_id plus a reason category and the routing stage, and preserves the stale
// session_id). httplog must no longer emit it; see reqtrace's
// TestMiddleware_StaleSessionRejectNamesSession for the replacement coverage.
func TestMiddleware_NoLongerEmitsRequestRejected(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_NoLongerEmitsRequestRejected")()
	lg, buf := dbgLogger()
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "session not found", http.StatusNotFound)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"method":"tools/call"}`))
	req.Header.Set("Mcp-Session-Id", "stale-session")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if out := buf.String(); strings.Contains(out, "request rejected") {
		t.Errorf("httplog should no longer emit the reject line (moved to reqtrace): %q", out)
	}
}

func TestMiddleware_NeverLogsAuthHeader(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_NeverLogsAuthHeader")()
	lg, buf := dbgLogger()
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"method":"tools/list"}`))
	req.Header.Set("Mcp-Session-Id", "ABC")
	req.Header.Set("Authorization", "Bearer SUPER-SECRET-TOKEN")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if strings.Contains(buf.String(), "SUPER-SECRET-TOKEN") {
		t.Errorf("auth token leaked into logs: %q", buf.String())
	}
}

func TestMiddleware_PreservesFlusher(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_PreservesFlusher")()
	lg, _ := dbgLogger()
	flushed := false
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
			flushed = true
		}
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if !flushed {
		t.Error("wrapped ResponseWriter lost http.Flusher; event-stream streaming would break")
	}
}

// At INFO level the protocol-logging work must not run: the body must reach the
// handler intact and no DEBUG "mcp message received" line may be emitted. This
// locks in the directive's performance contract (DEBUG-gated full-body reads).
func TestMiddleware_POST_InfoLevel_BodyNotReadAndNoDebugLine(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_POST_InfoLevel_BodyNotReadAndNoDebugLine")()
	var buf bytes.Buffer
	lg := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo}))
	var seen string
	h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Set("Mcp-Session-Id", "X")
	h.ServeHTTP(httptest.NewRecorder(), req)
	if seen != body {
		t.Fatalf("INFO-level middleware corrupted POST body: got %q", seen)
	}
	if strings.Contains(buf.String(), "mcp message received") {
		t.Errorf("DEBUG line emitted at INFO level: %q", buf.String())
	}
}

// A nil logger must be tolerated (best-effort logging must never fail a request).
func TestMiddleware_NilLoggerDoesNotPanic(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_NilLoggerDoesNotPanic")()
	served := false
	h := Middleware(nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		w.WriteHeader(http.StatusOK)
	}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{"method":"tools/list"}`)))
	if !served {
		t.Error("downstream handler was not invoked with a nil logger")
	}
}

// The whole path: a tools/call request names the tool, the handler answers with the tool's text
// form, and the log line for the response holds what the result is and none of the document.
func TestMiddleware_AResultIsRedactedByTheToolThatAskedForIt(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestMiddleware_AResultIsRedactedByTheToolThatAskedForIt")()
	const secret = "SECRET-DOC-TEXT-q7"
	for _, tc := range []struct{ tool, text string }{
		{"read_file", "etag e1\n\n# T\n" + secret},
		{"read_file_at_version", secret},
		{"search_files", "a.md:1 exact\n  " + secret},
	} {
		lg, buf := dbgLogger()
		h := Middleware(lg)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			frame := `{"jsonrpc":"2.0","id":4,"result":{"content":[{"type":"text","text":` + quote(tc.text) + `}]}}`
			io.WriteString(w, "event: message\ndata: "+frame+"\n\n")
		}))
		body := `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"` + tc.tool + `","arguments":{"path":"a.md"}}}`
		req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
		req.Header.Set("Mcp-Session-Id", "S1")
		h.ServeHTTP(httptest.NewRecorder(), req)
		out := buf.String()
		if !strings.Contains(out, "mcp response sent") {
			t.Fatalf("%s: no response line: %s", tc.tool, out)
		}
		if strings.Contains(out, secret) {
			t.Errorf("%s: the document text reached the log: %s", tc.tool, out)
		}
	}
}

func quote(s string) string {
	b, _ := marshalNoEscape(s)
	return string(b)
}
