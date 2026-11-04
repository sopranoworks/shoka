package ui

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"testing"

	"github.com/sopranoworks/shoka/pkg/testspan"
)

// TestReadBodyIsTheBodyHeldOnce pins that the upload route reads a body into the text the
// storage takes with one copy of it: the same bytes whatever the declared length says, and,
// where the length is declared, an allocation of about the body's size and no more.
// io.ReadAll followed by string(body) allocated about two and a half times it before the
// storage had the text.
func TestReadBodyIsTheBodyHeldOnce(t *testing.T) {
	defer testspan.Open(t, testspan.Assert, "TestReadBodyIsTheBodyHeldOnce")()
	body := bytes.Repeat([]byte("0123456789abcdef\n"), 1<<18) // 4.25 MiB

	for name, mk := range map[string]func() *http.Request{
		"declared length": func() *http.Request {
			return httptest.NewRequest(http.MethodPut, "/upload/n/p/a.md", bytes.NewReader(body))
		},
		"no declared length": func() *http.Request {
			r := httptest.NewRequest(http.MethodPut, "/upload/n/p/a.md", io.NopCloser(bytes.NewReader(body)))
			r.ContentLength = -1
			return r
		},
		"a declared length that is short of the body": func() *http.Request {
			r := httptest.NewRequest(http.MethodPut, "/upload/n/p/a.md", bytes.NewReader(body))
			r.ContentLength = 10
			return r
		},
		"a declared length that is past the body": func() *http.Request {
			r := httptest.NewRequest(http.MethodPut, "/upload/n/p/a.md", bytes.NewReader(body))
			r.ContentLength = int64(len(body)) * 3
			return r
		},
	} {
		got, err := readBody(mk())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != string(body) {
			t.Errorf("%s: read %d bytes, want %d, identical", name, len(got), len(body))
		}
	}

	r := mk(body)
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	got, err := readBody(r)
	runtime.ReadMemStats(&m1)
	if err != nil || len(got) != len(body) {
		t.Fatalf("readBody: %v, %d bytes", err, len(got))
	}
	if alloc, limit := m1.TotalAlloc-m0.TotalAlloc, uint64(len(body))+(64<<10); alloc > limit {
		t.Errorf("reading a %d-byte body with its length declared allocated %d bytes, want one copy (%d)", len(body), alloc, limit)
	}
}

func mk(body []byte) *http.Request {
	return httptest.NewRequest(http.MethodPut, "/upload/n/p/a.md", bytes.NewReader(body))
}
